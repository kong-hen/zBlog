package notify

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"zblog/internal/domain"
	"zblog/internal/netutil"
)

const (
	defaultQueueSize       = 128
	defaultSendTimeout     = 10 * time.Second
	defaultTelegramBaseURL = "https://api.telegram.org"
	defaultSMTPPort        = 465
	maxChannelNameRunes    = 64
	maxResponseReadBytes   = 16 * 1024
)

var telegramBotTokenRegexp = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]{8,}$`)

// Store 抽象通知服务所需的最小持久化接口（由 domain.Store 满足）。
type Store interface {
	CreateNotificationChannel(ctx context.Context, ch *domain.NotificationChannel) error
	UpdateNotificationChannel(ctx context.Context, ch *domain.NotificationChannel) error
	DeleteNotificationChannel(ctx context.Context, id int64) error
	GetNotificationChannelByID(ctx context.Context, id int64) (*domain.NotificationChannel, error)
	ListNotificationChannels(ctx context.Context, enabledOnly bool) ([]domain.NotificationChannel, error)
}

// Options 配置多渠道异步通知服务。
type Options struct {
	Store                Store
	Cipher               domain.SecretCipher
	HTTPClient           *http.Client
	TLSConfig            *tls.Config
	AllowInsecureWeCom   bool
	AllowPrivateOutbound bool
	QueueSize            int
	SendTimeout          time.Duration
	SiteTitle            string
	Logger               *slog.Logger
}

// Service 实现 domain.NotificationService，支持 Telegram Bot、企业微信与 SMTP 三种零外部 SDK 通知渠道。
type Service struct {
	store                Store
	cipher               domain.SecretCipher
	httpClient           *http.Client
	tlsConfig            *tls.Config
	allowInsecureWeCom   bool
	allowPrivateOutbound bool
	sendTimeout          time.Duration
	siteTitle            string
	logger               *slog.Logger

	mu        sync.RWMutex
	closed    bool
	queue     chan domain.NotifyEventPayload
	doneCh    chan struct{}
	stopOnce  sync.Once
	runCtx    context.Context
	runCancel context.CancelFunc
}

// 编译期接口契约检查。
var (
	_ domain.NotificationService = (*Service)(nil)
	_ domain.EmailSender         = (*Service)(nil)
)

// New 创建通知服务实例并启动后台异步派发协程。
func New(opts Options) *Service {
	queueSize := opts.QueueSize
	if queueSize <= 0 {
		queueSize = defaultQueueSize
	}
	timeout := opts.SendTimeout
	if timeout <= 0 {
		timeout = defaultSendTimeout
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = netutil.NewSafeHTTPClient(timeout, opts.AllowPrivateOutbound, "禁止通知请求自动重定向")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	s := &Service{
		store:                opts.Store,
		cipher:               opts.Cipher,
		httpClient:           hc,
		tlsConfig:            opts.TLSConfig,
		allowInsecureWeCom:   opts.AllowInsecureWeCom,
		allowPrivateOutbound: opts.AllowPrivateOutbound,
		sendTimeout:          timeout,
		siteTitle:            strings.TrimSpace(opts.SiteTitle),
		logger:               logger,
		queue:                make(chan domain.NotifyEventPayload, queueSize),
		doneCh:               make(chan struct{}),
		runCtx:               runCtx,
		runCancel:            runCancel,
	}

	go s.worker()
	return s
}

// ListViews 返回所有通知渠道的脱敏视图（严禁回显明文凭据）。
func (s *Service) ListViews(ctx context.Context) ([]domain.NotificationChannelView, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, errors.New("通知服务未配置 Store")
	}

	channels, err := s.store.ListNotificationChannels(ctx, false)
	if err != nil {
		return nil, err
	}

	views := make([]domain.NotificationChannelView, 0, len(channels))
	for _, ch := range channels {
		views = append(views, s.buildChannelView(ch))
	}
	return views, nil
}

// Create 校验、AES-256-GCM 加密并创建新的通知渠道，返回脱敏视图。
func (s *Service) Create(ctx context.Context, input domain.NotificationChannelInput) (*domain.NotificationChannelView, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.ensureReady(); err != nil {
		return nil, err
	}

	name, events, err := validateCommonChannelInput(input.Name, input.Type, input.Events)
	if err != nil {
		return nil, err
	}

	cfgJSON, err := s.prepareEncryptedPayload(input, nil)
	if err != nil {
		return nil, err
	}

	enc, err := s.cipher.Encrypt(cfgJSON)
	if err != nil {
		return nil, fmt.Errorf("加密通知渠道配置失败: %w", err)
	}

	ch := &domain.NotificationChannel{
		Name:            name,
		Type:            input.Type,
		Enabled:         input.Enabled,
		Events:          events,
		ConfigEncrypted: enc,
	}
	if err := s.store.CreateNotificationChannel(ctx, ch); err != nil {
		return nil, err
	}

	view := s.buildChannelView(*ch)
	return &view, nil
}

// Update 更新通知渠道配置；敏感字段（BotToken/WebhookURL/SMTP Password）留空时自动保留数据库中原有密文凭据。
func (s *Service) Update(ctx context.Context, id int64, input domain.NotificationChannelInput) (*domain.NotificationChannelView, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.ensureReady(); err != nil {
		return nil, err
	}
	if id <= 0 {
		return nil, domain.NewValidationError("id", "无效的通知渠道 ID")
	}

	existing, err := s.store.GetNotificationChannelByID(ctx, id)
	if err != nil {
		return nil, err
	}

	if input.Type == "" {
		input.Type = existing.Type
	}
	name, events, err := validateCommonChannelInput(input.Name, input.Type, input.Events)
	if err != nil {
		return nil, err
	}

	// 同类型渠道更新时先解密旧配置，以便敏感字段留空时自动保留原凭据。
	var oldPlain string
	if existing.Type == input.Type && strings.TrimSpace(existing.ConfigEncrypted) != "" {
		if plain, decErr := s.cipher.Decrypt(existing.ConfigEncrypted); decErr == nil {
			oldPlain = plain
		} else {
			s.logger.Warn("更新渠道时无法解密旧配置，须重新提供完整凭据", "channel_id", id, "err", decErr)
		}
	}

	var oldPtr *string
	if oldPlain != "" {
		oldPtr = &oldPlain
	}
	cfgJSON, err := s.prepareEncryptedPayload(input, oldPtr)
	if err != nil {
		return nil, err
	}

	enc, err := s.cipher.Encrypt(cfgJSON)
	if err != nil {
		return nil, fmt.Errorf("加密通知渠道配置失败: %w", err)
	}

	updated := &domain.NotificationChannel{
		ID:              existing.ID,
		Name:            name,
		Type:            input.Type,
		Enabled:         input.Enabled,
		Events:          events,
		ConfigEncrypted: enc,
		CreatedAt:       existing.CreatedAt,
	}
	if err := s.store.UpdateNotificationChannel(ctx, updated); err != nil {
		return nil, err
	}

	view := s.buildChannelView(*updated)
	return &view, nil
}

// Delete 删除指定通知渠道。
func (s *Service) Delete(ctx context.Context, id int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return errors.New("通知服务未配置 Store")
	}
	if id <= 0 {
		return domain.NewValidationError("id", "无效的通知渠道 ID")
	}
	return s.store.DeleteNotificationChannel(ctx, id)
}

// HasActiveSMTP 检查当前是否存在至少一个已启用且凭据可用的 SMTP 邮件渠道。
func (s *Service) HasActiveSMTP(ctx context.Context) (bool, error) {
	_, err := s.findActiveSMTP(ctx)
	if err != nil {
		if errors.Is(err, domain.ErrSMTPNotConfigured) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// SendEmail 使用首个已启用的 SMTP 渠道向指定单个收件人发送 UTF-8 Base64 纯文本邮件。
func (s *Service) SendEmail(ctx context.Context, to, subject, textBody string) error {
	if ctx == nil {
		ctx = context.Background()
	}

	toAddr, cleanSubject, cleanBody, err := validateSingleEmailInput(to, subject, textBody)
	if err != nil {
		return err
	}

	cfg, err := s.findActiveSMTP(ctx)
	if err != nil {
		return err
	}

	sendCtx, cancel := context.WithTimeout(ctx, s.sendTimeout)
	defer cancel()
	return s.sendPlainEmail(sendCtx, *cfg, toAddr, cleanSubject, cleanBody)
}

func (s *Service) findActiveSMTP(ctx context.Context) (*domain.SMTPConfig, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.ensureReady(); err != nil {
		return nil, err
	}

	channels, err := s.store.ListNotificationChannels(ctx, true)
	if err != nil {
		return nil, err
	}
	for _, ch := range channels {
		if !ch.Enabled || ch.Type != domain.NotifyChannelSMTP {
			continue
		}
		plain, decErr := s.cipher.Decrypt(ch.ConfigEncrypted)
		if decErr != nil {
			s.logger.Warn("解密已启用 SMTP 渠道配置失败，已跳过", "channel_id", ch.ID, "err", decErr)
			continue
		}
		var cfg domain.SMTPConfig
		if uErr := json.Unmarshal([]byte(plain), &cfg); uErr != nil {
			s.logger.Warn("解析已启用 SMTP 渠道配置失败，已跳过", "channel_id", ch.ID, "err", uErr)
			continue
		}
		if err := validateSMTPCoreConfig(cfg); err != nil {
			s.logger.Warn("已启用 SMTP 渠道配置无效，已跳过", "channel_id", ch.ID, "err", err)
			continue
		}
		return &cfg, nil
	}
	return nil, domain.ErrSMTPNotConfigured
}

func validateSingleEmailInput(to, subject, textBody string) (*mail.Address, string, string, error) {
	rawTo := strings.TrimSpace(to)
	if rawTo == "" || containsCRLF(rawTo) || strings.ContainsRune(rawTo, 0) {
		return nil, "", "", domain.NewValidationError("to", "收件人邮箱不能为空且禁止包含换行符")
	}
	toAddr, err := mail.ParseAddress(rawTo)
	if err != nil || strings.TrimSpace(toAddr.Address) == "" {
		return nil, "", "", domain.NewValidationError("to", "收件人邮箱格式不合法")
	}
	at := strings.LastIndexByte(toAddr.Address, '@')
	if at <= 0 || !strings.Contains(toAddr.Address[at+1:], ".") {
		return nil, "", "", domain.NewValidationError("to", "收件人邮箱格式不合法")
	}

	cleanSubject := sanitizeHeaderValue(subject)
	if cleanSubject == "" {
		return nil, "", "", domain.NewValidationError("subject", "邮件主题不能为空")
	}

	if strings.TrimSpace(textBody) == "" {
		return nil, "", "", domain.NewValidationError("body", "邮件正文不能为空")
	}
	cleanBody := strings.ReplaceAll(textBody, "\x00", "")
	cleanBody = strings.ReplaceAll(cleanBody, "\r\n", "\n")
	cleanBody = strings.ReplaceAll(cleanBody, "\r", "\n")
	cleanBody = strings.ReplaceAll(cleanBody, "\n", "\r\n")
	return toAddr, cleanSubject, cleanBody, nil
}

// TestChannel 同步向指定渠道发送一条中文测试消息，成功返回 nil，失败返回清晰中文错误原因。
func (s *Service) TestChannel(ctx context.Context, id int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.ensureReady(); err != nil {
		return err
	}
	if id <= 0 {
		return domain.NewValidationError("id", "无效的通知渠道 ID")
	}

	ch, err := s.store.GetNotificationChannelByID(ctx, id)
	if err != nil {
		return err
	}

	title := "zBlog 通知渠道测试"
	if siteTitle := s.resolveSiteTitle(ctx); siteTitle != "" {
		title = siteTitle + " 通知渠道测试"
	}
	payload := domain.NotifyEventPayload{
		Event:      domain.NotifyEventPostPublished,
		Title:      title,
		Summary:    fmt.Sprintf("这是一条来自「%s」的测试通知，收到本消息说明渠道配置已生效。", ch.Name),
		Author:     "系统测试",
		OccurredAt: time.Now().UTC(),
		Meta: map[string]string{
			"渠道名称": ch.Name,
			"渠道类型": channelTypeLabel(ch.Type),
		},
	}

	sendCtx, cancel := context.WithTimeout(ctx, s.sendTimeout)
	defer cancel()
	return s.deliverToChannel(sendCtx, *ch, payload)
}

// NotifyAsync 非阻塞将事件投入有界异步队列，由后台协程派发给匹配订阅的启用渠道。
func (s *Service) NotifyAsync(payload domain.NotifyEventPayload) {
	if !payload.Event.IsValid() {
		return
	}
	if payload.OccurredAt.IsZero() {
		payload.OccurredAt = time.Now().UTC()
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return
	}

	select {
	case s.queue <- payload:
	default:
		s.logger.Warn("通知异步队列已满，已丢弃本次事件", "event", payload.Event, "title", payload.Title)
	}
}

// Shutdown 关闭异步队列并等待在途通知派发完成（受 ctx 超时约束）。
func (s *Service) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	defer func() {
		if s.runCancel != nil {
			s.runCancel()
		}
	}()

	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		close(s.queue)
		s.mu.Unlock()
	})

	select {
	case <-s.doneCh:
		return nil
	case <-ctx.Done():
		if s.runCancel != nil {
			s.runCancel()
		}
		return ctx.Err()
	}
}

func (s *Service) worker() {
	defer close(s.doneCh)
	for payload := range s.queue {
		s.dispatchEvent(payload)
	}
}

func (s *Service) dispatchEvent(payload domain.NotifyEventPayload) {
	if s.store == nil || s.cipher == nil {
		return
	}

	baseCtx := s.runCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	listCtx, listCancel := context.WithTimeout(baseCtx, 5*time.Second)
	channels, err := s.store.ListNotificationChannels(listCtx, true)
	listCancel()
	if err != nil {
		s.logger.Warn("加载已启用通知渠道失败", "event", payload.Event, "err", err)
		return
	}

	var matched []domain.NotificationChannel
	for _, ch := range channels {
		if ch.Enabled && channelSubscribesEvent(ch.Events, payload.Event) {
			matched = append(matched, ch)
		}
	}
	if len(matched) == 0 {
		return
	}

	var wg sync.WaitGroup
	for _, ch := range matched {
		ch := ch
		wg.Add(1)
		go func() {
			defer wg.Done()
			sendCtx, cancel := context.WithTimeout(baseCtx, s.sendTimeout)
			defer cancel()
			if err := s.deliverToChannel(sendCtx, ch, payload); err != nil {
				s.logger.Warn("异步通知投递失败",
					"channel_id", ch.ID,
					"channel_name", ch.Name,
					"channel_type", ch.Type,
					"event", payload.Event,
					"err", err,
				)
			}
		}()
	}
	wg.Wait()
}

func (s *Service) deliverToChannel(ctx context.Context, ch domain.NotificationChannel, payload domain.NotifyEventPayload) error {
	plain, err := s.cipher.Decrypt(ch.ConfigEncrypted)
	if err != nil {
		return fmt.Errorf("解密通知渠道凭据失败（请重新保存凭据）: %w", err)
	}

	switch ch.Type {
	case domain.NotifyChannelTelegram:
		var cfg domain.TelegramConfig
		if err := json.Unmarshal([]byte(plain), &cfg); err != nil {
			return fmt.Errorf("解析 Telegram 配置失败: %w", err)
		}
		if strings.TrimSpace(cfg.APIBaseURL) == "" {
			cfg.APIBaseURL = defaultTelegramBaseURL
		}
		if err := validateTelegramConfig(cfg); err != nil {
			return err
		}
		return s.sendTelegram(ctx, cfg, payload)

	case domain.NotifyChannelWeCom:
		var cfg domain.WeComConfig
		if err := json.Unmarshal([]byte(plain), &cfg); err != nil {
			return fmt.Errorf("解析企业微信配置失败: %w", err)
		}
		if err := s.validateWeComConfig(cfg); err != nil {
			return err
		}
		return s.sendWeCom(ctx, cfg, payload)

	case domain.NotifyChannelSMTP:
		var cfg domain.SMTPConfig
		if err := json.Unmarshal([]byte(plain), &cfg); err != nil {
			return fmt.Errorf("解析 SMTP 配置失败: %w", err)
		}
		if err := validateSMTPCoreConfig(cfg); err != nil {
			return err
		}
		return s.sendSMTP(ctx, cfg, payload)

	default:
		return domain.NewValidationError("type", "不支持的通知渠道类型")
	}
}

func (s *Service) ensureReady() error {
	if s.store == nil {
		return errors.New("通知服务未配置 Store")
	}
	if s.cipher == nil {
		return errors.New("通知服务未配置加密器 SecretCipher")
	}
	return nil
}

func (s *Service) prepareEncryptedPayload(input domain.NotificationChannelInput, oldPlain *string) (string, error) {
	switch input.Type {
	case domain.NotifyChannelTelegram:
		if input.Telegram == nil {
			return "", domain.NewValidationError("telegram", "缺少 Telegram 渠道配置")
		}
		cfg := *input.Telegram
		cfg.BotToken = strings.TrimSpace(cfg.BotToken)
		cfg.ChatID = strings.TrimSpace(cfg.ChatID)
		cfg.APIBaseURL = strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")

		if cfg.BotToken == "" && oldPlain != nil {
			var oldCfg domain.TelegramConfig
			if json.Unmarshal([]byte(*oldPlain), &oldCfg) == nil {
				cfg.BotToken = strings.TrimSpace(oldCfg.BotToken)
			}
		}
		if cfg.APIBaseURL == "" {
			cfg.APIBaseURL = defaultTelegramBaseURL
		}
		if err := validateTelegramConfig(cfg); err != nil {
			return "", err
		}
		b, err := json.Marshal(cfg)
		return string(b), err

	case domain.NotifyChannelWeCom:
		if input.WeCom == nil {
			return "", domain.NewValidationError("wecom", "缺少企业微信渠道配置")
		}
		cfg := *input.WeCom
		cfg.WebhookURL = strings.TrimSpace(cfg.WebhookURL)
		if cfg.WebhookURL == "" && oldPlain != nil {
			var oldCfg domain.WeComConfig
			if json.Unmarshal([]byte(*oldPlain), &oldCfg) == nil {
				cfg.WebhookURL = strings.TrimSpace(oldCfg.WebhookURL)
			}
		}
		if err := s.validateWeComConfig(cfg); err != nil {
			return "", err
		}
		if u, pErr := url.Parse(cfg.WebhookURL); pErr == nil {
			u.Scheme = strings.ToLower(u.Scheme)
			u.Host = strings.ToLower(u.Host)
			u.Fragment = ""
			cfg.WebhookURL = u.String()
		}
		b, err := json.Marshal(cfg)
		return string(b), err

	case domain.NotifyChannelSMTP:
		if input.SMTP == nil {
			return "", domain.NewValidationError("smtp", "缺少 SMTP 渠道配置")
		}
		cfg := *input.SMTP
		cfg.Host = strings.TrimSpace(cfg.Host)
		cfg.Username = strings.TrimSpace(cfg.Username)
		cfg.From = strings.TrimSpace(cfg.From)
		cfg.To = strings.TrimSpace(cfg.To)
		if cfg.Port <= 0 {
			cfg.Port = defaultSMTPPort
		}
		if cfg.Password == "" && oldPlain != nil {
			var oldCfg domain.SMTPConfig
			if json.Unmarshal([]byte(*oldPlain), &oldCfg) == nil {
				cfg.Password = oldCfg.Password
			}
		}
		if err := validateSMTPConfig(cfg); err != nil {
			return "", err
		}
		if parsed, pErr := mail.ParseAddress(cfg.From); pErr == nil && parsed != nil {
			cleanName := domain.DecodeMailDisplayName(parsed.Name)
			if cleanName != "" {
				cfg.From = (&mail.Address{Name: cleanName, Address: parsed.Address}).String()
			} else {
				cfg.From = parsed.Address
			}
		}
		b, err := json.Marshal(cfg)
		return string(b), err

	default:
		return "", domain.NewValidationError("type", "不支持的通知渠道类型")
	}
}

func (s *Service) buildChannelView(ch domain.NotificationChannel) domain.NotificationChannelView {
	events := ch.Events
	if events == nil {
		events = []domain.NotifyEventType{}
	}
	view := domain.NotificationChannelView{
		ID:            ch.ID,
		Name:          ch.Name,
		Type:          ch.Type,
		Enabled:       ch.Enabled,
		Events:        events,
		ConfigSummary: map[string]any{},
		CreatedAt:     ch.CreatedAt,
		UpdatedAt:     ch.UpdatedAt,
	}

	if s.cipher == nil || strings.TrimSpace(ch.ConfigEncrypted) == "" {
		return view
	}

	plain, err := s.cipher.Decrypt(ch.ConfigEncrypted)
	if err != nil {
		s.logger.Warn("构建通知渠道脱敏视图时解密失败", "channel_id", ch.ID, "err", err)
		view.ConfigSummary["decrypt_error"] = true
		return view
	}

	switch ch.Type {
	case domain.NotifyChannelTelegram:
		var cfg domain.TelegramConfig
		if json.Unmarshal([]byte(plain), &cfg) == nil {
			apiBase := strings.TrimSpace(cfg.APIBaseURL)
			if apiBase == "" {
				apiBase = defaultTelegramBaseURL
			}
			view.ConfigSummary = map[string]any{
				"chat_id":      cfg.ChatID,
				"api_base_url": apiBase,
			}
			view.SecretConfigured = strings.TrimSpace(cfg.BotToken) != ""
			view.SecretMasked = domain.MaskSecret(cfg.BotToken)
		}

	case domain.NotifyChannelWeCom:
		var cfg domain.WeComConfig
		if json.Unmarshal([]byte(plain), &cfg) == nil {
			host := ""
			masked := ""
			if u, parseErr := url.Parse(cfg.WebhookURL); parseErr == nil {
				host = u.Host
				if key := strings.TrimSpace(u.Query().Get("key")); key != "" {
					masked = domain.MaskSecret(key)
				}
			}
			if masked == "" && strings.TrimSpace(cfg.WebhookURL) != "" {
				masked = domain.MaskSecret(cfg.WebhookURL)
			}
			view.ConfigSummary = map[string]any{
				"webhook_host": host,
			}
			view.SecretConfigured = strings.TrimSpace(cfg.WebhookURL) != ""
			view.SecretMasked = masked
		}

	case domain.NotifyChannelSMTP:
		var cfg domain.SMTPConfig
		if json.Unmarshal([]byte(plain), &cfg) == nil {
			fromName := ""
			fromEmail := strings.TrimSpace(cfg.From)
			fromReadable := fromEmail
			if parsed, pErr := mail.ParseAddress(cfg.From); pErr == nil && parsed != nil {
				fromName = domain.DecodeMailDisplayName(parsed.Name)
				fromEmail = strings.TrimSpace(parsed.Address)
				if fromName != "" {
					fromReadable = fmt.Sprintf("%s <%s>", fromName, fromEmail)
				} else {
					fromReadable = fromEmail
				}
			}
			view.ConfigSummary = map[string]any{
				"host":       cfg.Host,
				"port":       cfg.Port,
				"username":   cfg.Username,
				"from":       fromReadable,
				"from_email": fromEmail,
				"from_name":  fromName,
				"to":         cfg.To,
				"use_tls":    cfg.UseTLS,
				"tls_mode":   effectiveSMTPTLSMode(cfg),
			}
			view.SecretConfigured = cfg.Password != ""
			view.SecretMasked = domain.MaskSecret(cfg.Password)
		}
	}

	return view
}

type settingsReader interface {
	GetSettings(ctx context.Context) (map[string]string, error)
}

func (s *Service) resolveSiteTitle(ctx context.Context) string {
	if sr, ok := s.store.(settingsReader); ok && sr != nil {
		if m, err := sr.GetSettings(ctx); err == nil {
			if t := strings.TrimSpace(m[domain.SettingSiteTitle]); t != "" {
				return t
			}
		}
	}
	return s.siteTitle
}

func effectiveSMTPTLSMode(cfg domain.SMTPConfig) string {
	switch strings.ToLower(strings.TrimSpace(cfg.TLSMode)) {
	case "ssl", "starttls", "none", "auto":
		return strings.ToLower(strings.TrimSpace(cfg.TLSMode))
	default:
		if !cfg.UseTLS {
			return "none"
		}
		return "auto"
	}
}

func validateCommonChannelInput(name string, typ domain.NotifyChannelType, events []domain.NotifyEventType) (string, []domain.NotifyEventType, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil, domain.NewValidationError("name", "通知渠道名称不能为空")
	}
	if len([]rune(name)) > maxChannelNameRunes {
		return "", nil, domain.NewValidationError("name", fmt.Sprintf("通知渠道名称不能超过 %d 个字符", maxChannelNameRunes))
	}
	if err := domain.ValidateNotifyChannelType(typ); err != nil {
		return "", nil, err
	}
	if err := domain.ValidateNotifyEvents(events); err != nil {
		return "", nil, err
	}
	if events == nil {
		events = []domain.NotifyEventType{}
	}
	return name, events, nil
}

func validateTelegramConfig(cfg domain.TelegramConfig) error {
	if cfg.BotToken == "" {
		return domain.NewValidationError("bot_token", "Telegram Bot Token 不能为空")
	}
	if !telegramBotTokenRegexp.MatchString(cfg.BotToken) {
		return domain.NewValidationError("bot_token", "Telegram Bot Token 格式非法或包含不允许的特殊字符")
	}
	if cfg.ChatID == "" {
		return domain.NewValidationError("chat_id", "Telegram Chat ID 不能为空")
	}
	if containsCRLF(cfg.ChatID) {
		return domain.NewValidationError("chat_id", "Telegram Chat ID 包含非法换行符")
	}
	if containsCRLF(cfg.APIBaseURL) {
		return domain.NewValidationError("api_base_url", "Telegram API 地址包含非法换行符")
	}
	u, err := url.Parse(cfg.APIBaseURL)
	if err != nil || u.Host == "" {
		return domain.NewValidationError("api_base_url", "Telegram API 地址格式非法")
	}
	if u.User != nil {
		return domain.NewValidationError("api_base_url", "Telegram API 地址禁止携带认证凭据")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return domain.NewValidationError("api_base_url", "Telegram API 地址仅允许 http:// 或 https:// 协议")
	}
	if domain.IsUnsafeMetadataHost(u.Hostname()) {
		return domain.NewValidationError("api_base_url", "Telegram API 地址禁止指向链路本地或云元数据地址")
	}
	return nil
}

func (s *Service) validateWeComConfig(cfg domain.WeComConfig) error {
	if cfg.WebhookURL == "" {
		return domain.NewValidationError("webhook_url", "企业微信 Webhook 地址不能为空")
	}
	if containsCRLF(cfg.WebhookURL) {
		return domain.NewValidationError("webhook_url", "企业微信 Webhook 地址包含非法换行符")
	}
	u, err := url.Parse(cfg.WebhookURL)
	if err != nil || u.Host == "" {
		return domain.NewValidationError("webhook_url", "企业微信 Webhook 地址格式非法")
	}
	host := u.Hostname()
	if domain.IsUnsafeMetadataHost(host) {
		return domain.NewValidationError("webhook_url", "企业微信 Webhook 地址禁止指向链路本地或云元数据地址")
	}
	scheme := strings.ToLower(u.Scheme)
	if !s.allowInsecureWeCom && !s.allowPrivateOutbound {
		if scheme != "https" {
			return domain.NewValidationError("webhook_url", "企业微信 Webhook 地址仅允许 https:// 协议")
		}
		if !isOfficialWeComHost(host) {
			return domain.NewValidationError("webhook_url", "企业微信 Webhook 地址仅允许指向 qyapi.weixin.qq.com 官方域名")
		}
		return nil
	}
	if scheme == "https" {
		return nil
	}
	if scheme == "http" && (s.allowInsecureWeCom || isLoopbackHost(host)) {
		return nil
	}
	return domain.NewValidationError("webhook_url", "企业微信 Webhook 地址仅允许 https:// 协议")
}

func isOfficialWeComHost(hostname string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	return h == "qyapi.weixin.qq.com" || strings.HasSuffix(h, ".qyapi.weixin.qq.com")
}

func validateSMTPCoreConfig(cfg domain.SMTPConfig) error {
	if cfg.Host == "" {
		return domain.NewValidationError("host", "SMTP 服务器主机不能为空")
	}
	if containsCRLF(cfg.Host) || strings.ContainsAny(cfg.Host, " \t") {
		return domain.NewValidationError("host", "SMTP 服务器主机包含非法字符")
	}
	if domain.IsUnsafeMetadataHost(cfg.Host) {
		return domain.NewValidationError("host", "SMTP 主机禁止指向链路本地或云元数据地址")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return domain.NewValidationError("port", "SMTP 端口须在 1–65535 之间")
	}
	if containsCRLF(cfg.Username) || containsCRLF(cfg.Password) {
		return domain.NewValidationError("username", "SMTP 认证凭据禁止包含换行符")
	}
	if cfg.From == "" || containsCRLF(cfg.From) {
		return domain.NewValidationError("from", "发件人邮箱不能为空且禁止包含换行符")
	}
	if _, err := mail.ParseAddress(cfg.From); err != nil {
		return domain.NewValidationError("from", "发件人邮箱格式不合法")
	}
	return nil
}

func validateSMTPConfig(cfg domain.SMTPConfig) error {
	if err := validateSMTPCoreConfig(cfg); err != nil {
		return err
	}
	if cfg.To == "" || containsCRLF(cfg.To) {
		return domain.NewValidationError("to", "收件人邮箱不能为空且禁止包含换行符")
	}
	addrs, err := mail.ParseAddressList(cfg.To)
	if err != nil || len(addrs) == 0 {
		return domain.NewValidationError("to", "收件人邮箱格式不合法")
	}
	return nil
}

func channelSubscribesEvent(events []domain.NotifyEventType, ev domain.NotifyEventType) bool {
	for _, item := range events {
		if item == ev {
			return true
		}
	}
	return false
}

func containsCRLF(s string) bool {
	return strings.ContainsAny(s, "\r\n")
}

func isLoopbackHost(hostname string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	if h == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return false
}

func eventLabel(ev domain.NotifyEventType) string {
	switch ev {
	case domain.NotifyEventCommentCreated:
		return "新评论提醒"
	case domain.NotifyEventCommentReplied:
		return "评论回复提醒"
	case domain.NotifyEventPostPublished:
		return "文章发布提醒"
	default:
		return "站点通知"
	}
}

func channelTypeLabel(t domain.NotifyChannelType) string {
	switch t {
	case domain.NotifyChannelTelegram:
		return "Telegram Bot"
	case domain.NotifyChannelWeCom:
		return "企业微信机器人"
	case domain.NotifyChannelSMTP:
		return "SMTP 邮箱"
	default:
		return string(t)
	}
}
