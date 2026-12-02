package admin_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zblog/internal/admin"
	"zblog/internal/auth"
	"zblog/internal/config"
	"zblog/internal/domain"
	"zblog/internal/media"
	"zblog/internal/storage/sqlite"
	"zblog/internal/user"
)

/* ==================== 测试替身实现（严格对齐 domain/ports.go） ==================== */

type fakeAuthManager struct {
	store     domain.Store
	mu        sync.Mutex
	failures  map[string]int
	rateLimit bool
	realArgon bool
	nowFn     func() time.Time
}

func newFakeAuth(store domain.Store, nowFn func() time.Time) *fakeAuthManager {
	return &fakeAuthManager{
		store:    store,
		failures: make(map[string]int),
		nowFn:    nowFn,
	}
}

func (a *fakeAuthManager) HashPassword(password string) (string, error) {
	if a.realArgon {
		return auth.HashPassword(password)
	}
	return "hash:" + password, nil
}

func (a *fakeAuthManager) VerifyPassword(password, encodedHash string) (bool, error) {
	if a.realArgon {
		return auth.VerifyPassword(password, encodedHash)
	}
	return encodedHash == "hash:"+password, nil
}

func (a *fakeAuthManager) Login(ctx context.Context, username, password, userAgent, clientIP string) (string, time.Time, error) {
	if err := a.CheckLoginRateLimit(clientIP); err != nil {
		return "", time.Time{}, err
	}
	user, err := a.store.GetAdminByUsername(ctx, username)
	if err != nil {
		a.RecordLoginFailure(clientIP)
		return "", time.Time{}, domain.ErrUnauthorized
	}
	ok, _ := a.VerifyPassword(password, user.PasswordHash)
	if !ok {
		a.RecordLoginFailure(clientIP)
		return "", time.Time{}, domain.ErrUnauthorized
	}
	a.ClearLoginFailures(clientIP)
	rawToken := fmt.Sprintf("tok-%d-%d", user.ID, a.nowFn().UnixNano())
	sum := sha256.Sum256([]byte(rawToken))
	exp := a.nowFn().UTC().Add(24 * time.Hour)
	err = a.store.CreateSession(ctx, &domain.Session{
		TokenHash: hex.EncodeToString(sum[:]),
		UserID:    user.ID,
		UserAgent: userAgent,
		IPAddr:    clientIP,
		ExpiresAt: exp,
		CreatedAt: a.nowFn().UTC(),
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return rawToken, exp, nil
}

func (a *fakeAuthManager) Logout(ctx context.Context, rawToken string) error {
	sum := sha256.Sum256([]byte(rawToken))
	return a.store.DeleteSession(ctx, hex.EncodeToString(sum[:]))
}

func (a *fakeAuthManager) Authenticate(ctx context.Context, rawToken string) (*domain.AdminUser, error) {
	sum := sha256.Sum256([]byte(rawToken))
	sess, err := a.store.GetSessionByTokenHash(ctx, hex.EncodeToString(sum[:]))
	if err != nil {
		return nil, domain.ErrUnauthorized
	}
	if !sess.ExpiresAt.After(a.nowFn().UTC()) {
		return nil, domain.ErrUnauthorized
	}
	return a.store.GetAdminByID(ctx, sess.UserID)
}

func (a *fakeAuthManager) CheckLoginRateLimit(clientIP string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.rateLimit || a.failures[clientIP] >= 5 {
		return domain.ErrRateLimited
	}
	return nil
}

func (a *fakeAuthManager) RecordLoginFailure(clientIP string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failures[clientIP]++
}

func (a *fakeAuthManager) ClearLoginFailures(clientIP string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.failures, clientIP)
}

type fakeMarkdown struct{}

func (m *fakeMarkdown) Render(_ context.Context, md string) (*domain.RenderedMarkdown, error) {
	trimmed := strings.TrimSpace(md)
	html := "<p>" + trimmed + "</p>"
	var toc []domain.TOCItem
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "## ") {
			title := strings.TrimSpace(strings.TrimPrefix(line, "## "))
			toc = append(toc, domain.TOCItem{ID: "h-" + title, Text: title, Level: 2})
		}
	}
	wc := len([]rune(trimmed))
	rt := wc/300 + 1
	return &domain.RenderedMarkdown{
		HTML:        html,
		TOC:         toc,
		WordCount:   wc,
		ReadingTime: rt,
		AutoSummary: domain.TruncateRunesSmart(trimmed, 140),
	}, nil
}

type fakeMediaManager struct {
	store     domain.Store
	uploadErr error
	deleted   []int64
}

func (m *fakeMediaManager) Upload(ctx context.Context, input domain.MediaUploadInput) (*domain.Media, error) {
	if m.uploadErr != nil {
		return nil, m.uploadErr
	}
	data, err := io.ReadAll(input.Reader)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	hashHex := hex.EncodeToString(sum[:])
	if existing, err := m.store.GetMediaByHash(ctx, hashHex); err == nil {
		return existing, nil
	}
	item := &domain.Media{
		Hash:        hashHex,
		Filename:    input.Filename,
		StoragePath: "2026/11/" + hashHex[:16] + ".webp",
		MimeType:    "image/webp",
		SizeBytes:   int64(len(data)),
		Width:       1200,
		Height:      800,
		AltText:     input.AltText,
	}
	if err := m.store.CreateMedia(ctx, item); err != nil {
		return nil, err
	}
	return item, nil
}

func (m *fakeMediaManager) Delete(ctx context.Context, id int64) error {
	rec, err := m.store.GetMediaByID(ctx, id)
	if err != nil {
		return err
	}
	refs, err := m.store.CountMediaReferences(ctx, rec.ID, rec.URL)
	if err != nil {
		return err
	}
	if refs > 0 {
		return &media.MediaInUseError{References: refs}
	}
	if _, err := m.store.DeleteMedia(ctx, id); err != nil {
		return err
	}
	m.deleted = append(m.deleted, id)
	return nil
}

type fakeSSG struct {
	mu          sync.Mutex
	events      []domain.BuildEvent
	reloadCount int
	triggerErr  error
	status      domain.BuildStatus
}

func (s *fakeSSG) EnsureInitialBuild(context.Context) error { return nil }

func (s *fakeSSG) Trigger(_ context.Context, ev domain.BuildEvent, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	now := time.Now().UTC()
	s.status.LastKind = ev.Kind
	s.status.LastBuiltAt = &now
	s.status.LastDurationMS = 12
	s.status.TotalBuilds++
	s.status.PageCount = 42
	return s.triggerErr
}

func (s *fakeSSG) Status() domain.BuildStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *fakeSSG) ActiveReleaseRoot() string                     { return "" }
func (s *fakeSSG) LookupRedirectRule(string) (string, int, bool) { return "", 0, false }
func (s *fakeSSG) ReloadRedirects(context.Context) error {
	s.mu.Lock()
	s.reloadCount++
	s.mu.Unlock()
	return nil
}
func (s *fakeSSG) Shutdown(context.Context) error { return nil }

func (s *fakeSSG) lastEvent() (domain.BuildEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) == 0 {
		return domain.BuildEvent{}, false
	}
	return s.events[len(s.events)-1], true
}

func (s *fakeSSG) eventCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events)
}

type fakeRenderer struct {
	lastPostData  *domain.PostPageData
	lastPageData  *domain.StaticPageData
	lastLinksData *domain.LinksPageData
	spriteContent []byte
}

func (r *fakeRenderer) AssetManifest() domain.AssetManifest {
	m := domain.AssetManifest{
		StyleCSS:  "/assets/style.12345678.css",
		SpriteSVG: "/assets/sprite.12345678.svg",
	}
	if len(r.spriteContent) > 0 {
		m.Files = []domain.AssetFile{
			{
				Name:       "sprite.svg",
				HashedName: "sprite.12345678.svg",
				URLPath:    "/assets/sprite.12345678.svg",
				Content:    r.spriteContent,
			},
		}
	}
	return m
}
func (r *fakeRenderer) TemplateVersion() string                                 { return "v1" }
func (r *fakeRenderer) RenderHome(io.Writer, domain.HomePageData) error         { return nil }
func (r *fakeRenderer) RenderList(io.Writer, domain.ListPageData) error         { return nil }
func (r *fakeRenderer) RenderArchives(io.Writer, domain.ArchivesPageData) error { return nil }
func (r *fakeRenderer) RenderSearch(io.Writer, domain.SearchPageData) error     { return nil }
func (r *fakeRenderer) RenderAccount(io.Writer, domain.AccountPageData) error   { return nil }
func (r *fakeRenderer) RenderNotFound(io.Writer, domain.NotFoundPageData) error { return nil }

func (r *fakeRenderer) RenderPost(w io.Writer, data domain.PostPageData) error {
	cp := data
	r.lastPostData = &cp
	_, err := fmt.Fprintf(w, "<html><body>preview-post:%s draft=%v</body></html>", data.Post.Title, data.DraftPreview)
	return err
}

func (r *fakeRenderer) RenderPage(w io.Writer, data domain.StaticPageData) error {
	cp := data
	r.lastPageData = &cp
	_, err := fmt.Fprintf(w, "<html><body>preview-page:%s draft=%v</body></html>", data.Page.Title, data.DraftPreview)
	return err
}

func (r *fakeRenderer) RenderLinks(w io.Writer, data domain.LinksPageData) error {
	cp := data
	r.lastLinksData = &cp
	_, err := fmt.Fprintf(w, "<html><body>preview-links:%s count=%d draft=%v</body></html>", data.Page.Title, len(data.Links), data.DraftPreview)
	return err
}

type fakeCipher struct {
	decryptErr error
}

func (c *fakeCipher) Encrypt(plaintext string) (string, error) {
	return "enc:" + base64.StdEncoding.EncodeToString([]byte(plaintext)), nil
}

func (c *fakeCipher) Decrypt(ciphertext string) (string, error) {
	if c.decryptErr != nil {
		return "", c.decryptErr
	}
	if !strings.HasPrefix(ciphertext, "enc:") {
		return "", errors.New("invalid ciphertext")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, "enc:"))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

type fakeAI struct {
	mu        sync.Mutex
	lastCfg   domain.AISuggestionConfig
	lastInput domain.SEOInput
	resp      *domain.SEOSuggestion
	err       error
	calls     int
}

func (a *fakeAI) SuggestSEO(ctx context.Context, cfg domain.AISuggestionConfig, input domain.SEOInput) (*domain.SEOSuggestion, error) {
	a.mu.Lock()
	a.lastCfg = cfg
	a.lastInput = input
	a.calls++
	resp := a.resp
	err := a.err
	a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return &domain.SEOSuggestion{
			Slug:           "go-static-blog",
			SEOTitle:       "Go 静态博客架构实战",
			SEODescription: "深入解析 Go 静态博客 SSG 与 SQLite WAL 架构。",
			Tags:           []string{"Go", "SQLite"},
		}, nil
	}
	cp := *resp
	return &cp, nil
}

type fakeCommentService struct {
	store domain.Store
	nowFn func() time.Time
}

func (s *fakeCommentService) ListPublic(ctx context.Context, targetType domain.CommentTargetType, targetID int64, page, pageSize int) (*domain.CommentListResult, error) {
	return &domain.CommentListResult{Items: []domain.PublicComment{}, Page: page, PageSize: pageSize}, nil
}

func (s *fakeCommentService) SubmitPublic(ctx context.Context, input domain.CommentCreateInput) (*domain.PublicComment, domain.CommentStatus, error) {
	return &domain.PublicComment{}, domain.CommentStatusApproved, nil
}

func (s *fakeCommentService) ListAdmin(ctx context.Context, filter domain.CommentFilter) (*domain.PagedResult[domain.Comment], error) {
	return s.store.ListComments(ctx, filter)
}

func (s *fakeCommentService) UpdateStatus(ctx context.Context, id int64, status domain.CommentStatus) (*domain.Comment, error) {
	return s.store.UpdateCommentStatus(ctx, id, status)
}

func (s *fakeCommentService) AdminReply(ctx context.Context, parentID int64, input domain.AdminReplyInput) (*domain.Comment, error) {
	parent, err := s.store.GetCommentByID(ctx, parentID)
	if err != nil {
		return nil, err
	}
	rootID := parent.RootID
	if rootID == 0 {
		rootID = parent.ID
	}
	kv, _ := s.store.GetSettings(ctx)
	cfg := domain.ParseSiteConfig(kv, "")
	reply := &domain.Comment{
		TargetType:  parent.TargetType,
		TargetID:    parent.TargetID,
		ParentID:    &parentID,
		RootID:      rootID,
		AuthorName:  cfg.AuthorName,
		IsAdmin:     true,
		ContentRaw:  input.Content,
		ContentHTML: "<p>" + input.Content + "</p>",
		Status:      domain.CommentStatusApproved,
		CreatedAt:   s.nowFn().UTC(),
	}
	if err := s.store.CreateComment(ctx, reply); err != nil {
		return nil, err
	}
	return s.store.GetCommentByID(ctx, reply.ID)
}

func (s *fakeCommentService) Delete(ctx context.Context, id int64) (int64, error) {
	return s.store.DeleteComment(ctx, id)
}

func (s *fakeCommentService) Stats(ctx context.Context) (domain.CommentStats, error) {
	return s.store.CountCommentsByStatus(ctx)
}

type storedChannelSecret struct {
	Telegram *domain.TelegramConfig `json:"telegram,omitempty"`
	WeCom    *domain.WeComConfig    `json:"wecom,omitempty"`
	SMTP     *domain.SMTPConfig     `json:"smtp,omitempty"`
}

type fakeNotificationService struct {
	store     domain.Store
	cipher    domain.SecretCipher
	mu        sync.Mutex
	events    []domain.NotifyEventPayload
	testErr   error
	lastInput *domain.NotificationChannelInput
}

func (n *fakeNotificationService) toView(ch domain.NotificationChannel) domain.NotificationChannelView {
	var sec storedChannelSecret
	if plain, err := n.cipher.Decrypt(ch.ConfigEncrypted); err == nil {
		_ = json.Unmarshal([]byte(plain), &sec)
	}
	summary := map[string]any{}
	secretConfigured := false
	secretMasked := ""
	switch ch.Type {
	case domain.NotifyChannelTelegram:
		if sec.Telegram != nil {
			summary["chat_id"] = sec.Telegram.ChatID
			summary["api_base_url"] = sec.Telegram.APIBaseURL
			if sec.Telegram.BotToken != "" {
				secretConfigured = true
				secretMasked = domain.MaskSecret(sec.Telegram.BotToken)
			}
		}
	case domain.NotifyChannelWeCom:
		if sec.WeCom != nil && sec.WeCom.WebhookURL != "" {
			summary["webhook_host"] = "qyapi.weixin.qq.com"
			secretConfigured = true
			secretMasked = domain.MaskSecret(sec.WeCom.WebhookURL)
		}
	case domain.NotifyChannelSMTP:
		if sec.SMTP != nil {
			summary["host"] = sec.SMTP.Host
			summary["port"] = sec.SMTP.Port
			summary["username"] = sec.SMTP.Username
			summary["from"] = sec.SMTP.From
			summary["to"] = sec.SMTP.To
			summary["use_tls"] = sec.SMTP.UseTLS
			if sec.SMTP.Password != "" {
				secretConfigured = true
				secretMasked = domain.MaskSecret(sec.SMTP.Password)
			}
		}
	}
	return domain.NotificationChannelView{
		ID:               ch.ID,
		Name:             ch.Name,
		Type:             ch.Type,
		Enabled:          ch.Enabled,
		Events:           ch.Events,
		ConfigSummary:    summary,
		SecretConfigured: secretConfigured,
		SecretMasked:     secretMasked,
		CreatedAt:        ch.CreatedAt,
		UpdatedAt:        ch.UpdatedAt,
	}
}

func (n *fakeNotificationService) ListViews(ctx context.Context) ([]domain.NotificationChannelView, error) {
	list, err := n.store.ListNotificationChannels(ctx, false)
	if err != nil {
		return nil, err
	}
	out := make([]domain.NotificationChannelView, 0, len(list))
	for _, ch := range list {
		out = append(out, n.toView(ch))
	}
	return out, nil
}

func (n *fakeNotificationService) Create(ctx context.Context, input domain.NotificationChannelInput) (*domain.NotificationChannelView, error) {
	n.mu.Lock()
	cp := input
	n.lastInput = &cp
	n.mu.Unlock()
	if strings.TrimSpace(input.Name) == "" {
		return nil, domain.NewValidationError("name", "渠道名称不能为空")
	}
	raw, _ := json.Marshal(storedChannelSecret{
		Telegram: input.Telegram,
		WeCom:    input.WeCom,
		SMTP:     input.SMTP,
	})
	enc, err := n.cipher.Encrypt(string(raw))
	if err != nil {
		return nil, err
	}
	ch := &domain.NotificationChannel{
		Name:            input.Name,
		Type:            input.Type,
		Enabled:         input.Enabled,
		Events:          input.Events,
		ConfigEncrypted: enc,
	}
	if err := n.store.CreateNotificationChannel(ctx, ch); err != nil {
		return nil, err
	}
	v := n.toView(*ch)
	return &v, nil
}

func (n *fakeNotificationService) Update(ctx context.Context, id int64, input domain.NotificationChannelInput) (*domain.NotificationChannelView, error) {
	existing, err := n.store.GetNotificationChannelByID(ctx, id)
	if err != nil {
		return nil, err
	}
	var oldSec storedChannelSecret
	if plain, decErr := n.cipher.Decrypt(existing.ConfigEncrypted); decErr == nil {
		_ = json.Unmarshal([]byte(plain), &oldSec)
	}
	merged := storedChannelSecret{Telegram: input.Telegram, WeCom: input.WeCom, SMTP: input.SMTP}
	if input.Type == domain.NotifyChannelTelegram && merged.Telegram != nil && merged.Telegram.BotToken == "" && oldSec.Telegram != nil {
		merged.Telegram.BotToken = oldSec.Telegram.BotToken
	}
	if input.Type == domain.NotifyChannelWeCom && merged.WeCom != nil && merged.WeCom.WebhookURL == "" && oldSec.WeCom != nil {
		merged.WeCom.WebhookURL = oldSec.WeCom.WebhookURL
	}
	if input.Type == domain.NotifyChannelSMTP && merged.SMTP != nil && merged.SMTP.Password == "" && oldSec.SMTP != nil {
		merged.SMTP.Password = oldSec.SMTP.Password
	}
	raw, _ := json.Marshal(merged)
	enc, err := n.cipher.Encrypt(string(raw))
	if err != nil {
		return nil, err
	}
	existing.Name = input.Name
	existing.Enabled = input.Enabled
	existing.Events = input.Events
	existing.ConfigEncrypted = enc
	if err := n.store.UpdateNotificationChannel(ctx, existing); err != nil {
		return nil, err
	}
	v := n.toView(*existing)
	return &v, nil
}

func (n *fakeNotificationService) Delete(ctx context.Context, id int64) error {
	return n.store.DeleteNotificationChannel(ctx, id)
}

func (n *fakeNotificationService) TestChannel(ctx context.Context, id int64) error {
	if _, err := n.store.GetNotificationChannelByID(ctx, id); err != nil {
		return err
	}
	n.mu.Lock()
	err := n.testErr
	n.mu.Unlock()
	return err
}

func (n *fakeNotificationService) NotifyAsync(payload domain.NotifyEventPayload) {
	n.mu.Lock()
	n.events = append(n.events, payload)
	n.mu.Unlock()
}

func (n *fakeNotificationService) Shutdown(ctx context.Context) error { return nil }

func (n *fakeNotificationService) recordedEvents() []domain.NotifyEventPayload {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]domain.NotifyEventPayload, len(n.events))
	copy(out, n.events)
	return out
}

/* ==================== 测试夹具辅助 ==================== */

type testEnv struct {
	t        *testing.T
	cfg      *config.Config
	store    *sqlite.Store
	auth     *fakeAuthManager
	media    *fakeMediaManager
	ssg      *fakeSSG
	renderer *fakeRenderer
	cipher   *fakeCipher
	ai       *fakeAI
	comments *fakeCommentService
	notifier *fakeNotificationService
	handler  *admin.Handler
	now      time.Time
}

func newTestEnv(t *testing.T, modifyCfg func(*config.Config)) *testEnv {
	return newTestEnvWithExtras(t, modifyCfg, true, true)
}

func newTestEnvWithExtras(t *testing.T, modifyCfg func(*config.Config), withComments, withNotifier bool) *testEnv {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		switch k {
		case "ZBLOG_SITE_URL":
			return "http://localhost:8080", true
		case "ZBLOG_DATA_DIR":
			return dir, true
		case "ZBLOG_ADMIN_PATH":
			return "/studio-x9k", true
		case "ZBLOG_INDEXNOW_KEY":
			return "abcdef0123456789abcdef0123456789", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("加载测试配置失败: %v", err)
	}
	if modifyCfg != nil {
		modifyCfg(cfg)
	}
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatalf("初始化目录失败: %v", err)
	}

	store, err := sqlite.Open(context.Background(), filepath.Join(cfg.DBDir(), "test.db"))
	if err != nil {
		t.Fatalf("打开测试 SQLite 失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	env := &testEnv{
		t:        t,
		cfg:      cfg,
		store:    store,
		media:    &fakeMediaManager{store: store},
		ssg:      &fakeSSG{},
		renderer: &fakeRenderer{},
		cipher:   &fakeCipher{},
		ai:       &fakeAI{},
		now:      time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC),
	}
	env.auth = newFakeAuth(store, func() time.Time { return env.now })

	deps := admin.Dependencies{
		Config:   cfg,
		Store:    store,
		Auth:     env.auth,
		Markdown: &fakeMarkdown{},
		Media:    env.media,
		SSG:      env.ssg,
		Renderer: env.renderer,
		AI:       env.ai,
		Cipher:   env.cipher,
		Now:      func() time.Time { return env.now },
	}
	if withComments {
		env.comments = &fakeCommentService{store: store, nowFn: func() time.Time { return env.now }}
		deps.Comments = env.comments
	}
	if withNotifier {
		env.notifier = &fakeNotificationService{store: store, cipher: env.cipher}
		deps.Notifier = env.notifier
	}

	h, err := admin.NewHandler(deps)
	if err != nil {
		t.Fatalf("构造 admin.Handler 失败: %v", err)
	}
	env.handler = h
	return env
}

func (e *testEnv) doJSON(method, path string, body any, cookie *http.Cookie, extraHeaders ...[2]string) *httptest.ResponseRecorder {
	e.t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("序列化请求体失败: %v", err)
		}
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.RemoteAddr = "203.0.113.10:12345"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	}
	for _, kv := range extraHeaders {
		if kv[1] == "" {
			req.Header.Del(kv[0])
		} else {
			req.Header.Set(kv[0], kv[1])
		}
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) setupAndLogin() *http.Cookie {
	e.t.Helper()
	rec := e.doJSON(http.MethodPost, e.cfg.AdminPath+"/api/auth/setup", map[string]any{
		"username":   "owner",
		"password":   "StrongPass123!",
		"site_title": "测试博客",
	}, nil)
	if rec.Code != http.StatusCreated {
		e.t.Fatalf("首次初始化失败: code=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == admin.SessionCookieName {
			return c
		}
	}
	e.t.Fatal("初始化后未返回会话 Cookie")
	return nil
}

/* ==================== 1. 隐蔽前缀注入、认证、安全与 CSRF 测试 ==================== */

func TestAdminPrefixInjectionAndSecurityHeaders(t *testing.T) {
	env := newTestEnv(t, nil)

	// 访问自定义隐蔽前缀根路径（支持带与不带尾斜杠）。
	for _, p := range []string{"/studio-x9k", "/studio-x9k/", "/"} {
		rec := env.doJSON(http.MethodGet, p, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s 状态码 = %d，期望 200", p, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `window.__ZBLOG_ADMIN_BASE__ = "/studio-x9k"`) {
			t.Errorf("GET %s 未正确注入 window.__ZBLOG_ADMIN_BASE__", p)
		}
		if !strings.Contains(body, `/studio-x9k/assets/admin.css`) {
			t.Errorf("GET %s 静态资源路径未绑定自定义前缀", p)
		}
		if got := rec.Header().Get("X-Robots-Tag"); got != "noindex, nofollow" {
			t.Errorf("X-Robots-Tag = %q，期望 noindex, nofollow", got)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("X-Frame-Options = %q，期望 DENY", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q，期望 no-store", got)
		}
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "'nonce-") {
			t.Errorf("CSP 缺少动态 nonce: %q", rec.Header().Get("Content-Security-Policy"))
		}
	}

	// 静态资产可正常读取，路径穿越被拦截。
	recCSS := env.doJSON(http.MethodGet, "/studio-x9k/assets/admin.css", nil, nil)
	if recCSS.Code != http.StatusOK || !strings.Contains(recCSS.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("读取后台 CSS 失败: code=%d ct=%s", recCSS.Code, recCSS.Header().Get("Content-Type"))
	}
	recTrav := env.doJSON(http.MethodGet, "/studio-x9k/assets/../index.html", nil, nil)
	if recTrav.Code != http.StatusNotFound {
		t.Errorf("静态资源路径穿越应返回 404，实际 %d", recTrav.Code)
	}
}

func TestAuthLifecycleAndCSRFProtection(t *testing.T) {
	env := newTestEnv(t, nil)

	// 1. 未初始化时状态接口返回 setup_required=true、insecure_http=true。
	rec := env.doJSON(http.MethodGet, "/studio-x9k/api/auth/status", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status 返回 %d", rec.Code)
	}
	var st map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st["setup_required"] != true || st["authenticated"] != false || st["insecure_http"] != true {
		t.Fatalf("初始状态异常: %+v", st)
	}

	// 2. 缺少防跨站自定义头 -> 403。
	recNoHeader := env.doJSON(http.MethodPost, "/studio-x9k/api/auth/setup",
		map[string]any{"username": "owner", "password": "Password123!"},
		nil, [2]string{admin.CSRFHeaderName, ""})
	if recNoHeader.Code != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 自定义头应返回 403，实际 %d", recNoHeader.Code)
	}

	// 3. 跨站 Origin -> Go 1.25 CrossOriginProtection 拦截 403。
	recCross := env.doJSON(http.MethodPost, "/studio-x9k/api/auth/setup",
		map[string]any{"username": "owner", "password": "Password123!"},
		nil, [2]string{"Origin", "https://evil.example"}, [2]string{"Sec-Fetch-Site", "cross-site"})
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("跨站 Origin 请求应返回 403，实际 %d", recCross.Code)
	}

	// 4. 首次初始化成功并设置 HttpOnly Cookie（Path=/studio-x9k, Secure=false）。
	cookie := env.setupAndLogin()
	if !cookie.HttpOnly || cookie.Path != "/studio-x9k" || cookie.Secure {
		t.Errorf("Cookie 属性不符合契约: %+v", cookie)
	}

	// 5. 重复调用 /api/auth/setup 必须永久返回 404。
	recAgain := env.doJSON(http.MethodPost, "/studio-x9k/api/auth/setup",
		map[string]any{"username": "hacker", "password": "Password123!"}, nil)
	if recAgain.Code != http.StatusNotFound {
		t.Fatalf("已完成初始化后再次 setup 应返回 404，实际 %d", recAgain.Code)
	}

	// 6. 未携带会话访问受保护接口 -> 401。
	if r := env.doJSON(http.MethodGet, "/studio-x9k/api/dashboard", nil, nil); r.Code != http.StatusUnauthorized {
		t.Errorf("未认证访问 dashboard 应返回 401，实际 %d", r.Code)
	}

	// 7. 携带有效会话访问 dashboard -> 200。
	if r := env.doJSON(http.MethodGet, "/studio-x9k/api/dashboard", nil, cookie); r.Code != http.StatusOK {
		t.Errorf("已认证访问 dashboard 应返回 200，实际 %d", r.Code)
	}

	// 8. 修改密码后原会话立即失效。
	recPwd := env.doJSON(http.MethodPost, "/studio-x9k/api/auth/password", map[string]any{
		"current_password": "StrongPass123!",
		"new_password":     "NewStrongPass456!",
	}, cookie)
	if recPwd.Code != http.StatusOK {
		t.Fatalf("修改密码失败: %d %s", recPwd.Code, recPwd.Body.String())
	}
	if r := env.doJSON(http.MethodGet, "/studio-x9k/api/dashboard", nil, cookie); r.Code != http.StatusUnauthorized {
		t.Errorf("修改密码后旧 Cookie 应立即失效返回 401，实际 %d", r.Code)
	}

	// 9. 错误密码登录返回面向用户的中文文案；随后使用新密码重新登录并登出。
	recBadLogin := env.doJSON(http.MethodPost, "/studio-x9k/api/auth/login", map[string]any{
		"username": "owner",
		"password": "WrongPassword!",
	}, nil)
	if recBadLogin.Code != http.StatusUnauthorized || !strings.Contains(recBadLogin.Body.String(), "用户名或密码错误") {
		t.Fatalf("错误密码登录应返回 401 且提示「用户名或密码错误」，实际: code=%d body=%s", recBadLogin.Code, recBadLogin.Body.String())
	}

	recLogin := env.doJSON(http.MethodPost, "/studio-x9k/api/auth/login", map[string]any{
		"username": "owner",
		"password": "NewStrongPass456!",
	}, nil)
	if recLogin.Code != http.StatusOK {
		t.Fatalf("新密码登录失败: %d %s", recLogin.Code, recLogin.Body.String())
	}
	var newCookie *http.Cookie
	for _, c := range recLogin.Result().Cookies() {
		if c.Name == admin.SessionCookieName {
			newCookie = c
		}
	}
	recLogout := env.doJSON(http.MethodPost, "/studio-x9k/api/auth/logout", map[string]any{}, newCookie)
	if recLogout.Code != http.StatusOK {
		t.Fatalf("登出失败: %d", recLogout.Code)
	}
	if r := env.doJSON(http.MethodGet, "/studio-x9k/api/dashboard", nil, newCookie); r.Code != http.StatusUnauthorized {
		t.Errorf("登出后会话应失效返回 401，实际 %d", r.Code)
	}
}

/* ==================== 2. 文章 CRUD、智能 L1/L2 判定与 SSG 超时反馈 ==================== */

func TestPostCRUDAndSmartSSGDecision(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()
	baseCount := env.ssg.eventCount()

	// 1. 新建草稿：不触发 SSG。
	recDraft := env.doJSON(http.MethodPost, "/studio-x9k/api/posts", map[string]any{
		"title":      "草稿文章",
		"slug":       "draft-post",
		"content_md": "## 引言\n这是一篇草稿正文。",
		"status":     "draft",
		"tags":       []string{"Go语言", "架构"},
	}, cookie)
	if recDraft.Code != http.StatusCreated {
		t.Fatalf("创建草稿失败: %d %s", recDraft.Code, recDraft.Body.String())
	}
	if env.ssg.eventCount() != baseCount {
		t.Fatalf("保存草稿不应触发 SSG，实际触发次数=%d", env.ssg.eventCount()-baseCount)
	}
	var draftResp struct {
		Post domain.Post `json:"post"`
	}
	_ = json.Unmarshal(recDraft.Body.Bytes(), &draftResp)
	postID := draftResp.Post.ID
	if len(draftResp.Post.Tags) != 2 {
		t.Errorf("中文标签解析数量异常: %+v", draftResp.Post.Tags)
	}

	// 2. 草稿 -> 发布：必须触发 L2 全量构建。
	recPub := env.doJSON(http.MethodPut, fmt.Sprintf("/studio-x9k/api/posts/%d", postID), map[string]any{
		"title":      "正式文章",
		"slug":       "first-post",
		"content_md": "## 引言\n第一版正文内容。",
		"summary":    "固定自定义摘要",
		"status":     "published",
		"tags":       []string{"Go语言", "架构"},
	}, cookie)
	if recPub.Code != http.StatusOK {
		t.Fatalf("发布文章失败: %d %s", recPub.Code, recPub.Body.String())
	}
	ev, ok := env.ssg.lastEvent()
	if !ok || ev.Kind != domain.BuildKindFull {
		t.Fatalf("草稿转发布应走 L2 全量构建，实际: %+v", ev)
	}

	// 3. 已发布文章仅修改正文与 SEO（自定义摘要不变，全部列表元数据不变）-> 走 L1 单篇微增量 Patch！
	recPatch := env.doJSON(http.MethodPut, fmt.Sprintf("/studio-x9k/api/posts/%d", postID), map[string]any{
		"title":           "正式文章",
		"slug":            "first-post",
		"content_md":      "## 引言\n修订后的正文内容，补充更多细节。",
		"summary":         "固定自定义摘要",
		"seo_title":       "正式文章 SEO 优化标题",
		"seo_description": "正式文章的 SEO 描述",
		"status":          "published",
		"tags":            []string{"Go语言", "架构"},
	}, cookie)
	if recPatch.Code != http.StatusOK {
		t.Fatalf("L1 Patch 更新失败: %d %s", recPatch.Code, recPatch.Body.String())
	}
	ev, _ = env.ssg.lastEvent()
	if ev.Kind != domain.BuildKindPatch || ev.PostSlug != "first-post" {
		t.Fatalf("仅改正文与 SEO 且生效摘要未变应走 L1 Patch，实际: %+v", ev)
	}

	// 4. summary 为空时改动正文导致自动提取生效摘要变化 -> 必须自动升级 L2 全量构建！
	_ = env.doJSON(http.MethodPut, fmt.Sprintf("/studio-x9k/api/posts/%d", postID), map[string]any{
		"title":      "正式文章",
		"slug":       "first-post",
		"content_md": "原始首段摘要内容",
		"summary":    "",
		"status":     "published",
		"tags":       []string{"Go语言", "架构"},
	}, cookie)
	recAutoSummaryChange := env.doJSON(http.MethodPut, fmt.Sprintf("/studio-x9k/api/posts/%d", postID), map[string]any{
		"title":      "正式文章",
		"slug":       "first-post",
		"content_md": "完全改写后的首段摘要内容",
		"summary":    "",
		"status":     "published",
		"tags":       []string{"Go语言", "架构"},
	}, cookie)
	if recAutoSummaryChange.Code != http.StatusOK {
		t.Fatalf("自动摘要变更更新失败: %d", recAutoSummaryChange.Code)
	}
	ev, _ = env.ssg.lastEvent()
	if ev.Kind != domain.BuildKindFull {
		t.Fatalf("空 summary 下正文改动导致生效摘要变更时应升级 L2，实际: %+v", ev)
	}

	// 5. 已发布文章修改 Slug -> 走 L2 全量构建 + 自动写入 301 + ChangedURLs 含新旧路径。
	recRename := env.doJSON(http.MethodPut, fmt.Sprintf("/studio-x9k/api/posts/%d", postID), map[string]any{
		"title":      "正式文章",
		"slug":       "renamed-post",
		"content_md": "完全改写后的首段摘要内容",
		"summary":    "",
		"status":     "published",
		"tags":       []string{"Go语言", "架构"},
	}, cookie)
	if recRename.Code != http.StatusOK {
		t.Fatalf("改名更新失败: %d %s", recRename.Code, recRename.Body.String())
	}
	var renameResp map[string]any
	_ = json.Unmarshal(recRename.Body.Bytes(), &renameResp)
	if renameResp["redirect_created"] != true {
		t.Errorf("已发布文章改名应返回 redirect_created=true")
	}
	ev, _ = env.ssg.lastEvent()
	if ev.Kind != domain.BuildKindFull || len(ev.ChangedURLs) != 2 {
		t.Errorf("改名应走 L2 并携带新旧双 URL，实际: %+v", ev)
	}
	redirects, err := env.store.ListRedirects(context.Background())
	if err != nil {
		t.Fatalf("查询重定向列表失败: %v", err)
	}
	foundRedirect := false
	for _, r := range redirects {
		if r.FromPath == "/posts/first-post.html" && r.ToPath == "/posts/renamed-post.html" && r.StatusCode == 301 {
			foundRedirect = true
			break
		}
	}
	if !foundRedirect {
		t.Errorf("未写入预期 301 重定向: %+v", redirects)
	}

	// 6. SSG 等待超时（2s 超时转异步）：接口仍返回 200 且告知 synced=false。
	env.ssg.triggerErr = context.DeadlineExceeded
	recRebuild := env.doJSON(http.MethodPost, "/studio-x9k/api/ssg/rebuild", map[string]any{}, cookie)
	if recRebuild.Code != http.StatusOK {
		t.Fatalf("SSG 超时降级异步应返回 200，实际 %d", recRebuild.Code)
	}
	var rb map[string]any
	_ = json.Unmarshal(recRebuild.Body.Bytes(), &rb)
	buildObj := rb["build"].(map[string]any)
	if buildObj["synced"] != false {
		t.Errorf("超时转异步时 synced 应为 false: %+v", buildObj)
	}
}

/* ==================== 3. 草稿实时预览与 AI SEO 限流测试 ==================== */

func TestDraftPreviewAndAISuggestRateLimit(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AIBaseURL = "https://api.example.com/v1"
		c.AIModel = "gpt-4o-mini"
		c.AIAPIKey = "sk-env-secret-987654"
	})
	cookie := env.setupAndLogin()

	// 创建草稿文章与友链独立页。
	recPost := env.doJSON(http.MethodPost, "/studio-x9k/api/posts", map[string]any{
		"title":      "未发布草稿",
		"slug":       "secret-draft",
		"content_md": "## 小节\n草稿内容",
		"status":     "draft",
		"tags":       []string{"Go"},
	}, cookie)
	var postCreated struct {
		Post domain.Post `json:"post"`
	}
	_ = json.Unmarshal(recPost.Body.Bytes(), &postCreated)

	recPage := env.doJSON(http.MethodPost, "/studio-x9k/api/pages", map[string]any{
		"title":    "友情链接",
		"slug":     "friends",
		"template": "links",
		"status":   "draft",
	}, cookie)
	var pageCreated struct {
		Page domain.Page `json:"page"`
	}
	_ = json.Unmarshal(recPage.Body.Bytes(), &pageCreated)
	_ = env.doJSON(http.MethodPost, "/studio-x9k/api/links", map[string]any{
		"name": "Go 官网",
		"url":  "https://go.dev",
	}, cookie)
	if err := env.store.SetSettings(context.Background(), map[string]string{
		domain.SettingCustomHeadHTML: `<script>window.__evilCustomHead=1;</script>`,
	}); err != nil {
		t.Fatal(err)
	}

	// 未登录访问草稿预览 -> 401。
	if r := env.doJSON(http.MethodGet, fmt.Sprintf("/studio-x9k/preview/posts/%d", postCreated.Post.ID), nil, nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("未登录访问文章预览应返回 401，实际 %d", r.Code)
	}

	// 已登录预览文章草稿：验证复用 ThemeRenderer、DraftPreview=true、隔离 CustomHeadHTML 与严格 CSP。
	recPrevPost := env.doJSON(http.MethodGet, fmt.Sprintf("/studio-x9k/preview/posts/%d", postCreated.Post.ID), nil, cookie)
	if recPrevPost.Code != http.StatusOK {
		t.Fatalf("文章草稿预览失败: %d %s", recPrevPost.Code, recPrevPost.Body.String())
	}
	if recPrevPost.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Errorf("草稿预览缺少 X-Robots-Tag")
	}
	prevCSP := recPrevPost.Header().Get("Content-Security-Policy")
	if !strings.Contains(prevCSP, "nonce-") || !strings.Contains(prevCSP, "frame-ancestors 'none'") {
		t.Errorf("草稿预览缺少带 Nonce 的严格 CSP 响应头，实际: %q", prevCSP)
	}
	if env.renderer.lastPostData == nil || !env.renderer.lastPostData.DraftPreview || !env.renderer.lastPostData.IsPostPage {
		t.Fatalf("预览上下文未正确设置 DraftPreview/IsPostPage: %+v", env.renderer.lastPostData)
	}
	if env.renderer.lastPostData.Site.CustomHeadHTML != "" || env.renderer.lastPostData.CSPNonce == "" {
		t.Fatalf("草稿预览必须剥离 CustomHeadHTML 并注入 CSPNonce: head=%q nonce=%q", env.renderer.lastPostData.Site.CustomHeadHTML, env.renderer.lastPostData.CSPNonce)
	}

	// 已登录预览友链独立页：自动走 RenderLinks 并注入启用友链。
	recPrevPage := env.doJSON(http.MethodGet, fmt.Sprintf("/studio-x9k/preview/pages/%d", pageCreated.Page.ID), nil, cookie)
	if recPrevPage.Code != http.StatusOK {
		t.Fatalf("友链页预览失败: %d %s", recPrevPage.Code, recPrevPage.Body.String())
	}
	if env.renderer.lastLinksData == nil || len(env.renderer.lastLinksData.Links) != 1 {
		t.Fatalf("友链页预览未加载友链数据: %+v", env.renderer.lastLinksData)
	}

	// AI SEO 建议：连续 10 次成功，第 11 次触发 429 独立限流。
	for i := 1; i <= 10; i++ {
		recAI := env.doJSON(http.MethodPost, "/studio-x9k/api/ai/seo-suggest", map[string]any{
			"title":      "Go 静态博客实战",
			"content_md": "详细介绍 Go SSG 与 SQLite。",
		}, cookie)
		if recAI.Code != http.StatusOK {
			t.Fatalf("第 %d 次 AI 请求应成功，实际 %d: %s", i, recAI.Code, recAI.Body.String())
		}
	}
	if env.ai.lastCfg.APIKey != "sk-env-secret-987654" {
		t.Errorf("AI 调用未正确透传生效 API Key")
	}
	if len(env.ai.lastInput.ExistingTags) == 0 || env.ai.lastInput.ExistingTags[0] != "Go" {
		t.Errorf("AI 调用未注入站内已有标签: %+v", env.ai.lastInput.ExistingTags)
	}

	recLimited := env.doJSON(http.MethodPost, "/studio-x9k/api/ai/seo-suggest", map[string]any{
		"title": "第 11 次请求",
	}, cookie)
	if recLimited.Code != http.StatusTooManyRequests {
		t.Fatalf("第 11 次 AI 请求应被 10 次/分限流拦截为 429，实际 %d", recLimited.Code)
	}
}

/* ==================== 4. 独立页保留字拦截、分类标签清理与媒体 409 引用保护 ==================== */

func TestPagesReservedSlugAndMediaReferenceConflict(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 1. 独立页系统保留字、自定义后台首段与 IndexNow 密钥均须被严格拦截。
	for _, reserved := range []string{"posts", "archives", "api", "studio-x9k", "abcdef0123456789abcdef0123456789"} {
		rec := env.doJSON(http.MethodPost, "/studio-x9k/api/pages", map[string]any{
			"title":  "非法独立页",
			"slug":   reserved,
			"status": "published",
		}, cookie)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("保留字独立页 slug=%q 应返回 400，实际 %d (%s)", reserved, rec.Code, rec.Body.String())
		}
	}

	// 2. 分类与孤立标签清理。
	recCat := env.doJSON(http.MethodPost, "/studio-x9k/api/categories", map[string]any{
		"name": "工程架构",
		"slug": "architecture",
	}, cookie)
	if recCat.Code != http.StatusCreated {
		t.Fatalf("创建分类失败: %d %s", recCat.Code, recCat.Body.String())
	}
	_ = env.doJSON(http.MethodPost, "/studio-x9k/api/tags", map[string]any{"name": "孤立标签", "slug": "orphan"}, cookie)
	recClean := env.doJSON(http.MethodPost, "/studio-x9k/api/tags/clean", map[string]any{}, cookie)
	if recClean.Code != http.StatusOK {
		t.Fatalf("清理未关联标签失败: %d", recClean.Code)
	}
	var cleanResp map[string]any
	_ = json.Unmarshal(recClean.Body.Bytes(), &cleanResp)
	if cleanResp["deleted"] != float64(1) {
		t.Errorf("预期清理 1 个孤立标签，实际: %+v", cleanResp)
	}

	// 3. 上传媒体并绑定文章封面 -> 删除应返回清晰 409 中文提示；解除引用后可正常删除。
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file", "cover.png")
	_, _ = fw.Write([]byte("fake-png-bytes-content"))
	_ = mw.WriteField("alt_text", "架构封面")
	_ = mw.Close()

	reqUp := httptest.NewRequest(http.MethodPost, "/studio-x9k/api/media", &mp)
	reqUp.Header.Set("Content-Type", mw.FormDataContentType())
	reqUp.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	reqUp.AddCookie(cookie)
	recUp := httptest.NewRecorder()
	env.handler.ServeHTTP(recUp, reqUp)
	if recUp.Code != http.StatusCreated {
		t.Fatalf("上传媒体失败: %d %s", recUp.Code, recUp.Body.String())
	}
	var upResp struct {
		Media domain.Media `json:"media"`
	}
	_ = json.Unmarshal(recUp.Body.Bytes(), &upResp)
	mediaID := upResp.Media.ID

	// 创建引用该封面的文章（检验后端自动回填 media_id 与 width/height）。
	recPost := env.doJSON(http.MethodPost, "/studio-x9k/api/posts", map[string]any{
		"title":        "带封面文章",
		"slug":         "with-cover",
		"content_md":   "正文",
		"status":       "published",
		"card_mode":    "single",
		"cover_images": []map[string]any{{"url": upResp.Media.URL}},
	}, cookie)
	if recPost.Code != http.StatusCreated {
		t.Fatalf("创建带封面文章失败: %d %s", recPost.Code, recPost.Body.String())
	}
	var postResp struct {
		Post domain.Post `json:"post"`
	}
	_ = json.Unmarshal(recPost.Body.Bytes(), &postResp)
	if len(postResp.Post.CoverImages) != 1 || postResp.Post.CoverImages[0].MediaID == nil || *postResp.Post.CoverImages[0].MediaID != mediaID || postResp.Post.CoverImages[0].Width != 1200 {
		t.Fatalf("封面图未自动回填 media_id 与真实宽高: %+v", postResp.Post.CoverImages)
	}

	// 尝试删除被引用的媒体 -> 409 Conflict。
	recDelRef := env.doJSON(http.MethodDelete, fmt.Sprintf("/studio-x9k/api/media/%d", mediaID), nil, cookie)
	if recDelRef.Code != http.StatusConflict {
		t.Fatalf("删除被引用媒体应返回 409，实际 %d (%s)", recDelRef.Code, recDelRef.Body.String())
	}
	if !strings.Contains(recDelRef.Body.String(), "引用") {
		t.Errorf("409 响应缺少清晰中文引用提示: %s", recDelRef.Body.String())
	}

	// 删除文章解除引用后再删媒体 -> 200 OK。
	_ = env.doJSON(http.MethodDelete, fmt.Sprintf("/studio-x9k/api/posts/%d", postResp.Post.ID), nil, cookie)
	recDelOK := env.doJSON(http.MethodDelete, fmt.Sprintf("/studio-x9k/api/media/%d", mediaID), nil, cookie)
	if recDelOK.Code != http.StatusOK {
		t.Fatalf("解除引用后删除媒体应成功，实际 %d (%s)", recDelOK.Code, recDelOK.Body.String())
	}
}

/* ==================== 5. 站点设置、AI 密钥永不回显明文与留空不覆盖测试 ==================== */

func TestSettingsSecretNeverEchoedAndPreservedOnBlank(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	secretKey := "sk-live-super-secret-9a8b7c"

	// 1. 首次保存站点设置与 AI API Key。
	recSave := env.doJSON(http.MethodPut, "/studio-x9k/api/settings", map[string]any{
		"site_title":               "极客小站",
		"author_name":              "张三",
		"author_same_as":           []string{"https://github.com/example"},
		"theme_default_mode":       "dark",
		"posts_per_page":           12,
		"overdue_days":             180,
		"tag_index_min_posts":      3,
		"google_site_verification": "abc_123-XYZ",
		"bing_site_verification":   "BINGTOKEN999",
		"comment_provider":         "giscus",
		"comment_config_json":      `{"repo":"foo/bar","repo_id":"R_123","evil_inject":"<script>alert(1)</script>"}`,
		"ai_base_url":              "https://api.deepseek.com/v1",
		"ai_model":                 "deepseek-chat",
		"ai_api_key":               secretKey,
	}, cookie)
	if recSave.Code != http.StatusOK {
		t.Fatalf("保存设置失败: %d %s", recSave.Code, recSave.Body.String())
	}
	rawBody := recSave.Body.String()
	if strings.Contains(rawBody, secretKey) {
		t.Fatalf("严重安全漏洞：设置保存接口回显了明文 API Key: %s", rawBody)
	}
	if strings.Contains(rawBody, "evil_inject") {
		t.Errorf("评论配置白名单过滤失败，残留非法字段: %s", rawBody)
	}

	// 2. GET /api/settings 验证仅返回掩码与来源，绝不回显明文或密文。
	recGet := env.doJSON(http.MethodGet, "/studio-x9k/api/settings", nil, cookie)
	if recGet.Code != http.StatusOK {
		t.Fatalf("查询设置失败: %d", recGet.Code)
	}
	getRaw := recGet.Body.String()
	if strings.Contains(getRaw, secretKey) || strings.Contains(getRaw, "enc:") {
		t.Fatalf("设置查询接口泄露密钥明文或密文: %s", getRaw)
	}
	var got map[string]any
	_ = json.Unmarshal(recGet.Body.Bytes(), &got)
	if got["ai_key_configured"] != true || got["ai_key_masked"] != "****8b7c" || got["ai_key_source"] != "db" {
		t.Errorf("AI Key 脱敏视图不符预期: %+v", got)
	}

	// 3. 留空 ai_api_key 再次保存设置 -> 必须保留原有加密密钥，不可覆盖清空！
	recBlank := env.doJSON(http.MethodPut, "/studio-x9k/api/settings", map[string]any{
		"site_title":          "极客小站 v2",
		"theme_default_mode":  "auto",
		"posts_per_page":      10,
		"tag_index_min_posts": 3,
		"comment_provider":    "none",
		"ai_base_url":         "https://api.deepseek.com/v1",
		"ai_model":            "deepseek-chat",
		"ai_api_key":          "",
	}, cookie)
	if recBlank.Code != http.StatusOK {
		t.Fatalf("留空保存设置失败: %d %s", recBlank.Code, recBlank.Body.String())
	}
	var afterBlank map[string]any
	_ = json.Unmarshal(recBlank.Body.Bytes(), &afterBlank)
	if afterBlank["ai_key_configured"] != true || afterBlank["ai_key_masked"] != "****8b7c" {
		t.Fatalf("留空提交意外覆盖了原有 AI Key: %+v", afterBlank)
	}
	if siteMap, _ := afterBlank["site"].(map[string]any); siteMap["author_name"] != "张三" || siteMap["google_site_verification"] != "abc_123-XYZ" {
		t.Fatalf("局部 PUT 更新不应静默清空未传字段: %+v", siteMap)
	}

	// 4. 非法站长验证 Token（夹带 HTML 标签）必须拦截返回 400。
	recBadToken := env.doJSON(http.MethodPut, "/studio-x9k/api/settings", map[string]any{
		"site_title":               "极客小站",
		"google_site_verification": `<meta name="google" content="x">`,
	}, cookie)
	if recBadToken.Code != http.StatusBadRequest {
		t.Errorf("非法 HTML 站长验证 Token 应返回 400，实际 %d", recBadToken.Code)
	}

	// 5. 模拟迁移缺失 secret.key 解密失败：GET /api/settings 不报错，平滑降级为未配置。
	env.cipher.decryptErr = errors.New("key mismatch")
	recDegraded := env.doJSON(http.MethodGet, "/studio-x9k/api/settings", nil, cookie)
	if recDegraded.Code != http.StatusOK {
		t.Fatalf("解密失败时应平滑降级返回 200，实际 %d", recDegraded.Code)
	}
	var deg map[string]any
	_ = json.Unmarshal(recDegraded.Body.Bytes(), &deg)
	if deg["ai_key_configured"] != false || deg["ai_key_source"] != "none" {
		t.Errorf("解密失败未降级为未配置: %+v", deg)
	}
}

/* ==================== 6. Markdown YAML Frontmatter 导出与批量导入往返测试 ==================== */

func TestMarkdownExportAndImportRoundTrip(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 先准备分类、文章与独立页。
	recCat := env.doJSON(http.MethodPost, "/studio-x9k/api/categories", map[string]any{
		"name": "后端",
		"slug": "backend",
	}, cookie)
	var catResp struct {
		Category domain.Category `json:"category"`
	}
	_ = json.Unmarshal(recCat.Body.Bytes(), &catResp)

	_ = env.doJSON(http.MethodPost, "/studio-x9k/api/posts", map[string]any{
		"title":           "导出测试文章",
		"slug":            "export-demo",
		"content_md":      "## 第一节\nHello Markdown Export!",
		"summary":         "导出摘要",
		"card_mode":       "single",
		"category_id":     catResp.Category.ID,
		"tags":            []string{"Go", "SSG"},
		"status":          "published",
		"is_pinned":       true,
		"seo_title":       "导出 SEO 标题",
		"seo_description": "导出 SEO 描述",
	}, cookie)

	_ = env.doJSON(http.MethodPost, "/studio-x9k/api/pages", map[string]any{
		"title":       "关于本站",
		"slug":        "about",
		"content_md":  "关于页面正文",
		"template":    "page",
		"status":      "published",
		"show_in_nav": true,
	}, cookie)

	// 1. 导出 .zip。
	recExp := env.doJSON(http.MethodGet, "/studio-x9k/api/posts/export", nil, cookie)
	if recExp.Code != http.StatusOK {
		t.Fatalf("导出失败: %d %s", recExp.Code, recExp.Body.String())
	}
	if ct := recExp.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("导出 Content-Type = %q，期望 application/zip", ct)
	}
	zipBytes := recExp.Body.Bytes()
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("导出 ZIP 无法解析: %v", err)
	}
	fileNames := map[string]bool{}
	for _, f := range zr.File {
		fileNames[f.Name] = true
	}
	if !fileNames["posts/export-demo.md"] || !fileNames["pages/about.md"] {
		t.Fatalf("导出 ZIP 缺少预期条目: %+v", fileNames)
	}

	// 2. 在全新实例中导入导出的 ZIP，校验往返完整性。
	env2 := newTestEnv(t, nil)
	cookie2 := env2.setupAndLogin()

	importFile := func(target *testEnv, ck *http.Cookie, filename string, raw []byte, conflict string) *httptest.ResponseRecorder {
		var mp bytes.Buffer
		mw := multipart.NewWriter(&mp)
		fw, _ := mw.CreateFormFile("file", filename)
		_, _ = fw.Write(raw)
		_ = mw.WriteField("conflict", conflict)
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, "/studio-x9k/api/posts/import", &mp)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
		req.AddCookie(ck)
		rec := httptest.NewRecorder()
		target.handler.ServeHTTP(rec, req)
		return rec
	}

	recImp := importFile(env2, cookie2, "backup.zip", zipBytes, "skip")
	if recImp.Code != http.StatusOK {
		t.Fatalf("ZIP 批量导入失败: %d %s", recImp.Code, recImp.Body.String())
	}
	var impRes map[string]any
	_ = json.Unmarshal(recImp.Body.Bytes(), &impRes)
	if impRes["created"] != float64(2) || impRes["skipped"] != float64(0) {
		t.Fatalf("首次导入统计不符预期: %+v", impRes)
	}

	importedPost, err := env2.store.GetPostBySlug(context.Background(), "export-demo")
	if err != nil || importedPost.Title != "导出测试文章" || !importedPost.IsPinned || importedPost.Category == nil || importedPost.Category.Name != "后端" {
		t.Fatalf("导入后文章元数据未还原: err=%v post=%+v", err, importedPost)
	}

	// 3. 再次以 skip 策略导入 -> 跳过 2 篇；以 overwrite 策略导入 -> 更新 2 篇。
	recSkip := importFile(env2, cookie2, "backup.zip", zipBytes, "skip")
	var skipRes map[string]any
	_ = json.Unmarshal(recSkip.Body.Bytes(), &skipRes)
	if skipRes["skipped"] != float64(2) {
		t.Errorf("skip 冲突策略应跳过 2 篇，实际: %+v", skipRes)
	}

	recOver := importFile(env2, cookie2, "backup.zip", zipBytes, "overwrite")
	var overRes map[string]any
	_ = json.Unmarshal(recOver.Body.Bytes(), &overRes)
	if overRes["updated"] != float64(2) {
		t.Errorf("overwrite 冲突策略应更新 2 篇，实际: %+v", overRes)
	}

	// 3b. 导入未声明 status / show_in_nav 的独立页 Markdown 默认落库为 draft 且不进导航。
	var pageZip bytes.Buffer
	pzw := zip.NewWriter(&pageZip)
	pw, _ := pzw.Create("pages/draft-default.md")
	_, _ = pw.Write([]byte("---\ntitle: 默认草稿页\nslug: draft-default\n---\n\n仅内容。\n"))
	_ = pzw.Close()
	recDefPage := importFile(env2, cookie2, "pages.zip", pageZip.Bytes(), "skip")
	if recDefPage.Code != http.StatusOK {
		t.Fatalf("导入默认独立页失败: %d %s", recDefPage.Code, recDefPage.Body.String())
	}
	defPg, err := env2.store.GetPageBySlug(context.Background(), "draft-default")
	if err != nil {
		t.Fatalf("查询导入独立页失败: %v", err)
	}
	if defPg.Status != domain.StatusDraft || defPg.ShowInNav {
		t.Fatalf("未声明 status/show_in_nav 的独立页导入应默认为 draft 且 show_in_nav=false，实际 status=%s show_in_nav=%v", defPg.Status, defPg.ShowInNav)
	}

	// 4. 含路径穿越的恶意 ZIP 必须被拦截返回 400。
	var badZip bytes.Buffer
	bzw := zip.NewWriter(&badZip)
	bfw, _ := bzw.Create("../escape.md")
	_, _ = bfw.Write([]byte("# bad"))
	_ = bzw.Close()
	recBadZip := importFile(env2, cookie2, "evil.zip", badZip.Bytes(), "skip")
	if recBadZip.Code != http.StatusBadRequest {
		t.Errorf("含路径穿越的 ZIP 应返回 400，实际 %d", recBadZip.Code)
	}

	// 5. 单篇 .md 文件直接导入。
	singleMD := []byte("---\ntitle: 单篇导入测试\nslug: single-md-import\nstatus: published\ntags:\n  - 导入\n---\n\n正文内容。\n")
	recSingle := importFile(env2, cookie2, "single.md", singleMD, "skip")
	if recSingle.Code != http.StatusOK {
		t.Fatalf("单篇 .md 导入失败: %d %s", recSingle.Code, recSingle.Body.String())
	}
	if _, err := env2.store.GetPostBySlug(context.Background(), "single-md-import"); err != nil {
		t.Errorf("单篇 .md 导入后未落库: %v", err)
	}
}

/* ==================== 7. HTTPS Cookie Secure、AI 清除密钥与全端点覆盖测试 ==================== */

func TestHTTPSCookieAndFullEndpointCoverage(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.SiteURL = "https://blog.example.com"
		c.AdminPath = "/admin"
	})

	// 1. HTTPS 站点 Cookie 必须启用 Secure，且 insecure_http=false。
	cookie := env.setupAndLogin()
	if !cookie.Secure {
		t.Errorf("HTTPS 站点会话 Cookie 必须设置 Secure=true")
	}
	recStatus := env.doJSON(http.MethodGet, "/admin/api/auth/status", nil, cookie)
	var st map[string]any
	_ = json.Unmarshal(recStatus.Body.Bytes(), &st)
	if st["insecure_http"] != false || st["authenticated"] != true {
		t.Errorf("HTTPS 状态响应异常: %+v", st)
	}

	// 2. 实时 Markdown 预览接口。
	recPrev := env.doJSON(http.MethodPost, "/admin/api/markdown/preview", map[string]any{
		"content_md": "## 章节一\n测试实时预览内容",
	}, cookie)
	if recPrev.Code != http.StatusOK || !strings.Contains(recPrev.Body.String(), "章节一") {
		t.Fatalf("Markdown 预览失败: %d %s", recPrev.Code, recPrev.Body.String())
	}

	// 3. 媒体上传错误映射：ErrInvalidMedia -> 415，ErrImageTooLarge -> 422。
	uploadOne := func() *httptest.ResponseRecorder {
		var mp bytes.Buffer
		mw := multipart.NewWriter(&mp)
		fw, _ := mw.CreateFormFile("file", "bad.svg")
		_, _ = fw.Write([]byte("<svg></svg>"))
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/admin/api/media", &mp)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		return rec
	}
	env.media.uploadErr = domain.ErrInvalidMedia
	if r := uploadOne(); r.Code != http.StatusUnsupportedMediaType {
		t.Errorf("非法媒体类型应返回 415，实际 %d", r.Code)
	}
	env.media.uploadErr = domain.ErrImageTooLarge
	if r := uploadOne(); r.Code != http.StatusUnprocessableEntity {
		t.Errorf("超大图片应返回 422，实际 %d", r.Code)
	}
	env.media.uploadErr = nil

	// 4. 独立页、友链、分类、标签完整 CRUD 路径。
	recPage := env.doJSON(http.MethodPost, "/admin/api/pages", map[string]any{
		"title": "关于", "slug": "about", "content_md": "你好", "status": "published", "show_in_nav": true,
	}, cookie)
	var pgRes struct {
		Page domain.Page `json:"page"`
	}
	_ = json.Unmarshal(recPage.Body.Bytes(), &pgRes)
	if r := env.doJSON(http.MethodPut, fmt.Sprintf("/admin/api/pages/%d", pgRes.Page.ID), map[string]any{
		"title": "关于我", "slug": "about-me", "content_md": "更新", "status": "published", "show_in_nav": true,
	}, cookie); r.Code != http.StatusOK {
		t.Fatalf("更新独立页失败: %d %s", r.Code, r.Body.String())
	}
	if r := env.doJSON(http.MethodGet, fmt.Sprintf("/admin/preview/pages/%d", pgRes.Page.ID), nil, cookie); r.Code != http.StatusOK {
		t.Fatalf("普通独立页预览失败: %d", r.Code)
	}
	if r := env.doJSON(http.MethodGet, "/admin/api/redirects", nil, cookie); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "/about/") {
		t.Errorf("独立页改名后重定向列表未包含 /about/: %d %s", r.Code, r.Body.String())
	}

	recLink := env.doJSON(http.MethodPost, "/admin/api/links", map[string]any{
		"name": "Example", "url": "https://example.org", "description": "示例",
	}, cookie)
	var lkRes struct {
		Link domain.Link `json:"link"`
	}
	_ = json.Unmarshal(recLink.Body.Bytes(), &lkRes)
	if r := env.doJSON(http.MethodPut, fmt.Sprintf("/admin/api/links/%d", lkRes.Link.ID), map[string]any{
		"name": "Example 2", "url": "https://example.org", "is_active": false,
	}, cookie); r.Code != http.StatusOK {
		t.Fatalf("更新友链失败: %d", r.Code)
	}
	if r := env.doJSON(http.MethodDelete, fmt.Sprintf("/admin/api/links/%d", lkRes.Link.ID), nil, cookie); r.Code != http.StatusOK {
		t.Fatalf("删除友链失败: %d", r.Code)
	}

	// 5. AI 密钥保存后显式清除（ai_api_key_clear=true）。
	_ = env.doJSON(http.MethodPut, "/admin/api/settings", map[string]any{
		"site_title":  "HTTPS 站点",
		"ai_base_url": "https://api.openai.com/v1",
		"ai_model":    "gpt-4o-mini",
		"ai_api_key":  "sk-temp-key-123456",
	}, cookie)
	recCleared := env.doJSON(http.MethodPut, "/admin/api/settings", map[string]any{
		"site_title":       "HTTPS 站点",
		"ai_base_url":      "https://api.openai.com/v1",
		"ai_model":         "gpt-4o-mini",
		"ai_api_key_clear": true,
	}, cookie)
	var cleared map[string]any
	_ = json.Unmarshal(recCleared.Body.Bytes(), &cleared)
	if cleared["ai_key_configured"] != false || cleared["ai_key_source"] != "none" {
		t.Errorf("显式清除 AI Key 后应恢复未配置状态: %+v", cleared)
	}

	// 6. 并发读取与限流竞态检测。
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = env.doJSON(http.MethodGet, "/admin/api/dashboard", nil, cookie)
			_ = env.doJSON(http.MethodGet, "/admin/api/posts?page=1&page_size=10", nil, cookie)
			_ = env.doJSON(http.MethodGet, "/admin/api/media?page=1&page_size=12", nil, cookie)
			_ = env.doJSON(http.MethodGet, "/admin/api/settings", nil, cookie)
		}()
	}
	wg.Wait()
}

func TestAIEnabledRejectsInvalidBaseURLScheme(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AIBaseURL = "ftp://invalid.example/v1"
		c.AIModel = "gpt-4o-mini"
	})
	cookie := env.setupAndLogin()

	// 1. /api/auth/status 的 ai_configured 必须为 false。
	recStatus := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/auth/status", nil, cookie)
	if recStatus.Code != http.StatusOK {
		t.Fatalf("status 返回 %d", recStatus.Code)
	}
	var st map[string]any
	_ = json.Unmarshal(recStatus.Body.Bytes(), &st)
	if st["ai_configured"] != false {
		t.Errorf("非法协议 BaseURL 下 ai_configured 应为 false，实际: %+v", st)
	}

	// 2. /api/settings 的 ai_enabled 与 ai.enabled 必须均为 false。
	recSettings := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/settings", nil, cookie)
	if recSettings.Code != http.StatusOK {
		t.Fatalf("settings 返回 %d", recSettings.Code)
	}
	var setResp map[string]any
	_ = json.Unmarshal(recSettings.Body.Bytes(), &setResp)
	aiObj := setResp["ai"].(map[string]any)
	if setResp["ai_enabled"] != false || aiObj["enabled"] != false {
		t.Errorf("非法协议 BaseURL 下 ai_enabled/ai.enabled 应为 false，实际: %+v", setResp)
	}

	// 3. 实际调用 /api/ai/seo-suggest 保持一致返回 400（未配置）。
	recSuggest := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/ai/seo-suggest", map[string]any{
		"title": "测试标题",
	}, cookie)
	if recSuggest.Code != http.StatusBadRequest {
		t.Errorf("非法协议 BaseURL 下调用 AI 应返回 400，实际 %d (%s)", recSuggest.Code, recSuggest.Body.String())
	}
}

func TestHeroFoundedAtSettingsAndPreviewFooterLinks(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 1. 默认值校验：show_hero 默认为 true，hero_image 与 site_founded_at 默认为空。
	recInit := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/settings", nil, cookie)
	if recInit.Code != http.StatusOK {
		t.Fatalf("读取默认设置失败: %d", recInit.Code)
	}
	var initResp struct {
		Site domain.SiteConfig `json:"site"`
	}
	_ = json.Unmarshal(recInit.Body.Bytes(), &initResp)
	if !initResp.Site.ShowHero || initResp.Site.HeroImage != "" || initResp.Site.SiteFoundedAt != "" {
		t.Fatalf("默认 Hero/建站日期配置不符预期: %+v", initResp.Site)
	}

	// 2. 合法保存（布尔 false + 站内 hero_image + 合法 YYYY-MM-DD）并触发 L2 全量重建。
	beforeBuilds := env.ssg.eventCount()
	recSave := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":      "暖橙技术志",
		"show_hero":       false,
		"hero_image":      "/uploads/2026/11/hero.webp",
		"site_founded_at": "2024-06-15",
	}, cookie)
	if recSave.Code != http.StatusOK {
		t.Fatalf("保存 Hero/建站日期失败: %d %s", recSave.Code, recSave.Body.String())
	}
	if env.ssg.eventCount() <= beforeBuilds {
		t.Errorf("更新 Hero/建站日期设置后应触发 L2 重建")
	}
	var savedResp struct {
		Site domain.SiteConfig `json:"site"`
	}
	_ = json.Unmarshal(recSave.Body.Bytes(), &savedResp)
	if savedResp.Site.ShowHero || savedResp.Site.HeroImage != "/uploads/2026/11/hero.webp" || savedResp.Site.SiteFoundedAt != "2024-06-15" {
		t.Fatalf("保存后回读 Hero/建站日期不符预期: %+v", savedResp.Site)
	}

	// 3. 字符串形式 "true" 兼容与 HTTPS 外链校验。
	recStrBool := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":      "暖橙技术志",
		"show_hero":       "true",
		"hero_image":      "https://cdn.example.com/hero.webp",
		"site_founded_at": "2023-01-01",
	}, cookie)
	if recStrBool.Code != http.StatusOK {
		t.Fatalf("字符串 show_hero=\"true\" 保存失败: %d %s", recStrBool.Code, recStrBool.Body.String())
	}
	var strBoolResp struct {
		Site domain.SiteConfig `json:"site"`
	}
	_ = json.Unmarshal(recStrBool.Body.Bytes(), &strBoolResp)
	if !strBoolResp.Site.ShowHero || strBoolResp.Site.HeroImage != "https://cdn.example.com/hero.webp" {
		t.Fatalf("字符串 show_hero/外链回读异常: %+v", strBoolResp.Site)
	}

	// 4. 非法日期、非法协议 Hero URL 与非法 show_hero 均须被 400 拦截。
	badCases := []struct {
		name    string
		payload map[string]any
	}{
		{"非法公历日期", map[string]any{"site_title": "站", "site_founded_at": "2026-02-30"}},
		{"非YYYY-MM-DD格式", map[string]any{"site_title": "站", "site_founded_at": "2026/01/01"}},
		{"Hero javascript伪协议", map[string]any{"site_title": "站", "hero_image": "javascript:alert(1)"}},
		{"Hero 协议相对URL", map[string]any{"site_title": "站", "hero_image": "//evil.example/bg.png"}},
		{"Hero data URI", map[string]any{"site_title": "站", "hero_image": "data:image/svg+xml,<svg/>"}},
		{"非法show_hero字符串", map[string]any{"site_title": "站", "show_hero": "maybe"}},
	}
	for _, tc := range badCases {
		rec := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", tc.payload, cookie)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s 应返回 400，实际 %d (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 5. 文章草稿预览不再向页脚横条注入 FooterLinks，但独立友链页预览仍正常渲染启用友链。
	_ = env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/links", map[string]any{
		"name": "启用的友链", "url": "https://active.example", "is_active": true,
	}, cookie)
	_ = env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/links", map[string]any{
		"name": "停用的友链", "url": "https://inactive.example", "is_active": false,
	}, cookie)

	recPost := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/posts", map[string]any{
		"title": "草稿预览文章", "slug": "preview-no-footer-links", "content_md": "正文", "status": "draft",
	}, cookie)
	var postCreated struct {
		Post domain.Post `json:"post"`
	}
	_ = json.Unmarshal(recPost.Body.Bytes(), &postCreated)

	recPrev := env.doJSON(http.MethodGet, fmt.Sprintf("%s/preview/posts/%d", env.cfg.AdminPath, postCreated.Post.ID), nil, cookie)
	if recPrev.Code != http.StatusOK {
		t.Fatalf("草稿预览失败: %d %s", recPrev.Code, recPrev.Body.String())
	}
	if env.renderer.lastPostData == nil {
		t.Fatalf("文章草稿预览未调用 RenderPost")
	}

	recLinksPage := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/pages", map[string]any{
		"title": "友链", "slug": "my-links", "template": "links", "status": "draft",
	}, cookie)
	var linksPageCreated struct {
		Page domain.Page `json:"page"`
	}
	_ = json.Unmarshal(recLinksPage.Body.Bytes(), &linksPageCreated)
	recPrevLinks := env.doJSON(http.MethodGet, fmt.Sprintf("%s/preview/pages/%d", env.cfg.AdminPath, linksPageCreated.Page.ID), nil, cookie)
	if recPrevLinks.Code != http.StatusOK || env.renderer.lastLinksData == nil || len(env.renderer.lastLinksData.Links) != 1 || env.renderer.lastLinksData.Links[0].Name != "启用的友链" {
		t.Fatalf("独立友链页预览仍应只渲染启用友链: code=%d data=%+v", recPrevLinks.Code, env.renderer.lastLinksData)
	}
}

/* ==================== 8. 顶部导航管理 API 与主题彩色 SVG Sprite 透传测试 ==================== */

func TestNavManagementAndThemeSprite(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 1. GET /assets/theme-sprite.svg：无 sprite 返 404；有 sprite 透传 200 image/svg+xml。
	if rec404 := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/assets/theme-sprite.svg", nil, nil); rec404.Code != http.StatusNotFound {
		t.Fatalf("无主题 sprite 时应返回 404，实际 %d", rec404.Code)
	}
	env.renderer.spriteContent = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><symbol id="color-home" viewBox="0 0 24 24"></symbol></svg>`)
	recSprite := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/assets/theme-sprite.svg", nil, nil)
	if recSprite.Code != http.StatusOK {
		t.Fatalf("透传主题 sprite 失败: code=%d", recSprite.Code)
	}
	if ct := recSprite.Header().Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
		t.Errorf("theme-sprite.svg Content-Type = %q，期望 image/svg+xml", ct)
	}
	if !strings.Contains(recSprite.Body.String(), `id="color-home"`) {
		t.Errorf("theme-sprite.svg 响应内容未透传预期 symbol: %s", recSprite.Body.String())
	}

	// 2. 准备分类与独立页，验证 GET /api/nav 返回 24 枚彩色图标与默认推荐导航。
	_ = env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/categories", map[string]any{
		"name": "后端架构", "slug": "backend",
	}, cookie)
	_ = env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/pages", map[string]any{
		"title": "关于", "slug": "about", "status": "published", "show_in_nav": true,
	}, cookie)
	_ = env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/pages", map[string]any{
		"title": "友链", "slug": "links", "template": "links", "status": "published", "show_in_nav": true,
	}, cookie)

	recGet := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/nav", nil, cookie)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/nav 失败: %d %s", recGet.Code, recGet.Body.String())
	}
	var getResp struct {
		Items        []domain.NavItem `json:"items"`
		DefaultItems []domain.NavItem `json:"default_items"`
		IsCustom     bool             `json:"is_custom"`
		ColorIcons   []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"color_icons"`
	}
	if err := json.Unmarshal(recGet.Body.Bytes(), &getResp); err != nil {
		t.Fatalf("解析 /api/nav 响应失败: %v", err)
	}
	if getResp.IsCustom || len(getResp.Items) != 0 {
		t.Errorf("初始导航应为自动默认态: is_custom=%v items=%+v", getResp.IsCustom, getResp.Items)
	}
	if len(getResp.ColorIcons) != 60 {
		t.Errorf("color_icons 数量应为 60，实际 %d", len(getResp.ColorIcons))
	}
	if len(getResp.DefaultItems) < 5 || getResp.DefaultItems[0].Icon != "color-home" || getResp.DefaultItems[1].Icon != "color-archive" {
		t.Errorf("默认推荐导航结构不符预期: %+v", getResp.DefaultItems)
	}

	// 3. PUT /api/nav 保存自定义二级导航，验证持久化与触发 L2 重建。
	beforeBuilds := env.ssg.eventCount()
	customItems := []domain.NavItem{
		{ID: "home", Label: "首页", URL: "/", Icon: "color-home"},
		{
			ID: "ai", Label: "AI 专栏", URL: "#", Icon: "color-points",
			Children: []domain.NavItem{
				{ID: "ai-1", Label: "后端架构", URL: "/categories/backend/", Icon: "color-code"},
				{ID: "ai-2", Label: "GitHub", URL: "https://github.com/example", Icon: "color-rocket", OpenNew: true},
			},
		},
	}
	recPut := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/nav", map[string]any{"items": customItems}, cookie)
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/nav 保存失败: %d %s", recPut.Code, recPut.Body.String())
	}
	if env.ssg.eventCount() <= beforeBuilds {
		t.Errorf("保存自定义导航后应触发 L2 全量构建")
	}
	ev, _ := env.ssg.lastEvent()
	if ev.Kind != domain.BuildKindFull {
		t.Errorf("保存导航应走 L2 全量构建，实际: %+v", ev)
	}

	recGet2 := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/nav", nil, cookie)
	var getResp2 struct {
		Items    []domain.NavItem `json:"items"`
		IsCustom bool             `json:"is_custom"`
	}
	_ = json.Unmarshal(recGet2.Body.Bytes(), &getResp2)
	if !getResp2.IsCustom || len(getResp2.Items) != 2 || len(getResp2.Items[1].Children) != 2 || !getResp2.Items[1].Children[1].OpenNew {
		t.Fatalf("保存后回读自定义导航不符预期: %+v", getResp2)
	}

	// 4. PUT /api/nav 传入非法 URL / 三级嵌套 / 空名称 / 非法图标 ID -> 全部返回 400。
	badNavCases := []struct {
		name  string
		items []domain.NavItem
	}{
		{"javascript 伪协议 URL", []domain.NavItem{{Label: "恶意", URL: "javascript:alert(1)"}}},
		{"协议相对 URL", []domain.NavItem{{Label: "外链", URL: "//evil.example/a"}}},
		{"三级嵌套菜单", []domain.NavItem{{
			Label: "一级", URL: "#",
			Children: []domain.NavItem{{
				Label: "二级", URL: "#",
				Children: []domain.NavItem{{Label: "三级", URL: "/"}},
			}},
		}}},
		{"空导航名称", []domain.NavItem{{Label: "   ", URL: "/"}}},
		{"非法图标 ID", []domain.NavItem{{Label: "首页", URL: "/", Icon: "INVALID_ICON!"}}},
	}
	for _, tc := range badNavCases {
		rec := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/nav", map[string]any{"items": tc.items}, cookie)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s 应返回 400，实际 %d (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 5. PUT /api/nav 传空切片 -> 恢复自动默认并触发 L2 重建。
	buildsBeforeReset := env.ssg.eventCount()
	recReset := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/nav", map[string]any{"items": []domain.NavItem{}}, cookie)
	if recReset.Code != http.StatusOK {
		t.Fatalf("清空恢复默认导航失败: %d %s", recReset.Code, recReset.Body.String())
	}
	if env.ssg.eventCount() <= buildsBeforeReset {
		t.Errorf("恢复默认导航应触发 L2 全量构建")
	}
	recGet3 := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/nav", nil, cookie)
	var getResp3 struct {
		Items    []domain.NavItem `json:"items"`
		IsCustom bool             `json:"is_custom"`
	}
	_ = json.Unmarshal(recGet3.Body.Bytes(), &getResp3)
	if getResp3.IsCustom || len(getResp3.Items) != 0 {
		t.Fatalf("清空后应恢复自动默认态: %+v", getResp3)
	}
}

/* ==================== 9. 主题主色、加载动画与顶部导航最大显示数配置测试 ==================== */

func TestThemeColorLoadingAnimAndNavMaxVisible(t *testing.T) {
	env := newTestEnv(t, nil)
	defaultPalette := domain.DeriveThemePalette("#409eff")

	// 1. 未登录状态下 GET /api/auth/status 也应返回默认经典蓝与派生色板；
	// 同时校验嵌入式 admin.css 初始 --tp-* 默认色板与 domain.DeriveThemePalette("#409eff") 严格逐值对齐。
	recCSS := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/assets/admin.css", nil, nil)
	if recCSS.Code != http.StatusOK {
		t.Fatalf("GET /assets/admin.css 失败: %d", recCSS.Code)
	}
	cssText := recCSS.Body.String()
	for cssVar, wantVal := range map[string]string{
		"--tp-brand":            defaultPalette.Brand,
		"--tp-brand-hover":      defaultPalette.BrandHover,
		"--tp-brand-text":       defaultPalette.BrandText,
		"--tp-brand-solid":      defaultPalette.BrandSolid,
		"--tp-brand-soft":       defaultPalette.BrandSoft,
		"--tp-dark-brand":       defaultPalette.DarkBrand,
		"--tp-dark-brand-text":  defaultPalette.DarkBrandText,
		"--tp-dark-brand-solid": defaultPalette.DarkBrandSolid,
		"--tp-dark-brand-soft":  defaultPalette.DarkBrandSoft,
	} {
		wantDecl := fmt.Sprintf("%s: %s;", cssVar, wantVal)
		if !strings.Contains(cssText, wantDecl) {
			t.Errorf("admin.css 默认色板未对齐，期望包含 %q", wantDecl)
		}
	}

	recStatusInit := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/auth/status", nil, nil)
	if recStatusInit.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/status 失败: %d %s", recStatusInit.Code, recStatusInit.Body.String())
	}
	var stInit struct {
		ThemeColor   string              `json:"theme_color"`
		ThemePalette domain.ThemePalette `json:"theme_palette"`
	}
	if err := json.Unmarshal(recStatusInit.Body.Bytes(), &stInit); err != nil {
		t.Fatalf("解析 /api/auth/status 失败: %v", err)
	}
	if stInit.ThemeColor != "#409eff" || stInit.ThemePalette != defaultPalette {
		t.Fatalf("默认认证状态主色与色板不符预期: color=%q palette=%+v want=%+v", stInit.ThemeColor, stInit.ThemePalette, defaultPalette)
	}

	cookie := env.setupAndLogin()

	// 2. GET /api/settings 返回默认值与 theme_palette。
	recGetSet := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/settings", nil, cookie)
	if recGetSet.Code != http.StatusOK {
		t.Fatalf("GET /api/settings 失败: %d %s", recGetSet.Code, recGetSet.Body.String())
	}
	var setResp struct {
		Site         domain.SiteConfig   `json:"site"`
		ThemePalette domain.ThemePalette `json:"theme_palette"`
	}
	if err := json.Unmarshal(recGetSet.Body.Bytes(), &setResp); err != nil {
		t.Fatalf("解析 /api/settings 失败: %v", err)
	}
	if setResp.Site.ThemeColor != "#409eff" || setResp.Site.NavMaxVisible != 4 || setResp.Site.LoadingAnimation != "concise" {
		t.Fatalf("站点设置默认值不符预期: color=%q nav_max=%d anim=%q", setResp.Site.ThemeColor, setResp.Site.NavMaxVisible, setResp.Site.LoadingAnimation)
	}
	if setResp.ThemePalette != defaultPalette {
		t.Fatalf("GET /api/settings theme_palette 不符预期: got=%+v want=%+v", setResp.ThemePalette, defaultPalette)
	}

	// 3. PUT /api/settings 保存新主色（大小写自动规范化）、nav_max_visible 与 loading_animation，触发 L2 重建。
	beforeBuilds := env.ssg.eventCount()
	recPutSet := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":        "经典站点",
		"theme_color":       "#FF5500",
		"nav_max_visible":   6,
		"loading_animation": "lollipop",
	}, cookie)
	if recPutSet.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings 保存新配置失败: %d %s", recPutSet.Code, recPutSet.Body.String())
	}
	if env.ssg.eventCount() <= beforeBuilds {
		t.Errorf("保存站点设置应触发 L2 全量构建")
	}
	ev, _ := env.ssg.lastEvent()
	if ev.Kind != domain.BuildKindFull {
		t.Errorf("更新主色与动画应触发 L2 构建，实际 %+v", ev)
	}

	var putSetResp struct {
		Site         domain.SiteConfig   `json:"site"`
		ThemePalette domain.ThemePalette `json:"theme_palette"`
	}
	_ = json.Unmarshal(recPutSet.Body.Bytes(), &putSetResp)
	orangePalette := domain.DeriveThemePalette("#ff5500")
	if putSetResp.Site.ThemeColor != "#ff5500" || putSetResp.Site.NavMaxVisible != 6 || putSetResp.Site.LoadingAnimation != "lollipop" {
		t.Fatalf("保存后回读站点设置不符预期: %+v", putSetResp.Site)
	}
	if putSetResp.ThemePalette != orangePalette {
		t.Fatalf("保存后派生色板不符预期: got=%+v want=%+v", putSetResp.ThemePalette, orangePalette)
	}

	// 确认 GET /api/auth/status 同步反映最新主色与色板。
	recStatusAfter := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/auth/status", nil, cookie)
	var stAfter struct {
		ThemeColor   string              `json:"theme_color"`
		ThemePalette domain.ThemePalette `json:"theme_palette"`
	}
	_ = json.Unmarshal(recStatusAfter.Body.Bytes(), &stAfter)
	if stAfter.ThemeColor != "#ff5500" || stAfter.ThemePalette != orangePalette {
		t.Fatalf("/api/auth/status 未同步最新主色与色板: color=%q palette=%+v", stAfter.ThemeColor, stAfter.ThemePalette)
	}

	// 4. PUT /api/settings 校验全部 5 种合法加载动画值与非法值拦截。
	for _, anim := range []string{"none", "concise", "lollipop", "taiji", "device"} {
		rec := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
			"site_title":        "经典站点",
			"loading_animation": anim,
		}, cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("合法 loading_animation=%q 应返回 200，实际 %d (%s)", anim, rec.Code, rec.Body.String())
		}
	}

	invalidSettingCases := []struct {
		name    string
		payload map[string]any
	}{
		{"非法十六进制主色 #xyz", map[string]any{"theme_color": "#xyz"}},
		{"非法颜色关键字 red", map[string]any{"theme_color": "red"}},
		{"非法 3 位缩写主色 #409", map[string]any{"theme_color": "#409"}},
		{"nav_max_visible 低于下限 1", map[string]any{"nav_max_visible": 1}},
		{"nav_max_visible 超出上限 13", map[string]any{"nav_max_visible": 13}},
		{"nav_max_visible 非整数字符串", map[string]any{"nav_max_visible": "abc"}},
		{"非法加载动画枚举 yuanshen", map[string]any{"loading_animation": "yuanshen"}},
	}
	for _, tc := range invalidSettingCases {
		rec := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", tc.payload, cookie)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s 应返回 400，实际 %d (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 5. 空字符串回落默认值校验。
	recResetSet := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":        "经典站点",
		"theme_color":       "",
		"nav_max_visible":   "",
		"loading_animation": "",
	}, cookie)
	if recResetSet.Code != http.StatusOK {
		t.Fatalf("重置默认配置失败: %d %s", recResetSet.Code, recResetSet.Body.String())
	}
	var resetSetResp struct {
		Site         domain.SiteConfig   `json:"site"`
		ThemePalette domain.ThemePalette `json:"theme_palette"`
	}
	_ = json.Unmarshal(recResetSet.Body.Bytes(), &resetSetResp)
	if resetSetResp.Site.ThemeColor != "#409eff" || resetSetResp.Site.NavMaxVisible != 4 || resetSetResp.Site.LoadingAnimation != "concise" {
		t.Fatalf("空字符串重置默认值失败: %+v", resetSetResp.Site)
	}

	// 6. GET/PUT /api/nav 支持 max_visible 读写、保留与边界校验。
	recNavGet := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/nav", nil, cookie)
	var navGet struct {
		MaxVisible int `json:"max_visible"`
	}
	_ = json.Unmarshal(recNavGet.Body.Bytes(), &navGet)
	if navGet.MaxVisible != 4 {
		t.Fatalf("GET /api/nav 默认 max_visible 应为 4，实际 %d", navGet.MaxVisible)
	}

	navBeforeBuilds := env.ssg.eventCount()
	recNavPut := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/nav", map[string]any{
		"items":       []domain.NavItem{{ID: "home", Label: "首页", URL: "/", Icon: "color-home"}},
		"max_visible": 7,
	}, cookie)
	if recNavPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/nav 更新 max_visible 失败: %d %s", recNavPut.Code, recNavPut.Body.String())
	}
	if env.ssg.eventCount() <= navBeforeBuilds {
		t.Errorf("PUT /api/nav 更新 max_visible 应触发 L2 构建")
	}
	var navPutResp struct {
		MaxVisible int  `json:"max_visible"`
		IsCustom   bool `json:"is_custom"`
	}
	_ = json.Unmarshal(recNavPut.Body.Bytes(), &navPutResp)
	if navPutResp.MaxVisible != 7 || !navPutResp.IsCustom {
		t.Fatalf("PUT /api/nav 响应不符预期: %+v", navPutResp)
	}

	// 不传 max_visible 清空导航项时，保留原有 max_visible=7。
	recNavReset := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/nav", map[string]any{
		"items": []domain.NavItem{},
	}, cookie)
	if recNavReset.Code != http.StatusOK {
		t.Fatalf("PUT /api/nav 恢复默认导航失败: %d %s", recNavReset.Code, recNavReset.Body.String())
	}
	var navResetResp struct {
		MaxVisible int `json:"max_visible"`
	}
	_ = json.Unmarshal(recNavReset.Body.Bytes(), &navResetResp)
	if navResetResp.MaxVisible != 7 {
		t.Fatalf("未提交 max_visible 时应保留原值 7，实际 %d", navResetResp.MaxVisible)
	}

	// PUT /api/nav 非法 max_visible 返回 400。
	for _, bad := range []any{1, 13, "not-a-number"} {
		rec := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/nav", map[string]any{
			"items":       []domain.NavItem{},
			"max_visible": bad,
		}, cookie)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PUT /api/nav 非法 max_visible=%v 应返回 400，实际 %d (%s)", bad, rec.Code, rec.Body.String())
		}
	}
}

/* ==================== 10. 评论管理、多渠道通知与博主新设置项测试 ==================== */

func TestCommentsAdminWorkflowAndServiceUnavailable(t *testing.T) {
	// 1. 未注入 Comments 服务时应清晰返回 503。
	envOff := newTestEnvWithExtras(t, nil, false, false)
	cookieOff := envOff.setupAndLogin()
	if rec := envOff.doJSON(http.MethodGet, envOff.cfg.AdminPath+"/api/comments", nil, cookieOff); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("未注入 Comments 服务时应返回 503，实际 %d (%s)", rec.Code, rec.Body.String())
	}

	// 2. 注入服务后覆盖评论查询、筛选、审核状态变更、博主回复与级联删除。
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 先创建一篇已发布文章并插入两条访客评论（1 待审、1 通过）。
	recPost := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/posts", map[string]any{
		"title":      "内置评论测试文章",
		"slug":       "builtin-comment-post",
		"content_md": "测试正文",
		"status":     "published",
	}, cookie)
	var postCreated struct {
		Post domain.Post `json:"post"`
	}
	_ = json.Unmarshal(recPost.Body.Bytes(), &postCreated)

	c1 := &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    postCreated.Post.ID,
		AuthorName:  "Alice",
		AuthorEmail: "alice@example.com",
		ContentRaw:  "请问支持 Go 1.25 吗？",
		ContentHTML: "<p>请问支持 Go 1.25 吗？</p>",
		Status:      domain.CommentStatusPending,
		CreatedAt:   env.now,
	}
	c2 := &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    postCreated.Post.ID,
		AuthorName:  "Bob",
		AuthorEmail: "bob@example.com",
		ContentRaw:  "写得非常清晰！",
		ContentHTML: "<p>写得非常清晰！</p>",
		Status:      domain.CommentStatusApproved,
		CreatedAt:   env.now.Add(time.Minute),
	}
	if err := env.store.CreateComment(context.Background(), c1); err != nil {
		t.Fatalf("写入测试评论 c1 失败: %v", err)
	}
	if err := env.store.CreateComment(context.Background(), c2); err != nil {
		t.Fatalf("写入测试评论 c2 失败: %v", err)
	}

	// GET /api/comments?status=pending&q=Go
	recList := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/comments?status=pending&q=Go", nil, cookie)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /api/comments 失败: %d %s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		Items []domain.Comment    `json:"items"`
		Total int                 `json:"total"`
		Stats domain.CommentStats `json:"stats"`
	}
	_ = json.Unmarshal(recList.Body.Bytes(), &listResp)
	if len(listResp.Items) != 1 || listResp.Items[0].ID != c1.ID || listResp.Stats.Pending != 1 || listResp.Stats.Total != 2 {
		t.Fatalf("评论筛选结果或统计不符预期: %+v", listResp)
	}
	if listResp.Items[0].TargetSlug != "builtin-comment-post" || listResp.Items[0].AuthorEmail != "alice@example.com" {
		t.Errorf("后台评论项应包含关联文章 Slug 与管理员可见邮箱: %+v", listResp.Items[0])
	}

	// 非法 status 查询参数应返回 400。
	if recBad := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/comments?status=invalid", nil, cookie); recBad.Code != http.StatusBadRequest {
		t.Errorf("非法评论状态筛选应返回 400，实际 %d", recBad.Code)
	}

	// PUT /api/comments/{id}/status：通过待审评论。
	recApprove := env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/comments/%d/status", env.cfg.AdminPath, c1.ID), map[string]any{
		"status": "approved",
	}, cookie)
	if recApprove.Code != http.StatusOK {
		t.Fatalf("通过评论失败: %d %s", recApprove.Code, recApprove.Body.String())
	}
	var approveResp struct {
		Comment domain.Comment      `json:"comment"`
		Stats   domain.CommentStats `json:"stats"`
	}
	_ = json.Unmarshal(recApprove.Body.Bytes(), &approveResp)
	if approveResp.Comment.Status != domain.CommentStatusApproved || approveResp.Stats.Pending != 0 || approveResp.Stats.Approved != 2 {
		t.Fatalf("通过后状态与统计不符预期: %+v", approveResp)
	}

	// POST /api/comments/{id}/reply：空内容返 400，有效内容返 201 且带博主标记。
	if recEmpty := env.doJSON(http.MethodPost, fmt.Sprintf("%s/api/comments/%d/reply", env.cfg.AdminPath, c1.ID), map[string]any{"content": "   "}, cookie); recEmpty.Code != http.StatusBadRequest {
		t.Errorf("空博主回复应返回 400，实际 %d", recEmpty.Code)
	}
	recReply := env.doJSON(http.MethodPost, fmt.Sprintf("%s/api/comments/%d/reply", env.cfg.AdminPath, c1.ID), map[string]any{
		"content": "完全支持 Go 1.25！",
	}, cookie)
	if recReply.Code != http.StatusCreated {
		t.Fatalf("博主回复失败: %d %s", recReply.Code, recReply.Body.String())
	}
	var replyResp struct {
		Comment domain.Comment      `json:"comment"`
		Stats   domain.CommentStats `json:"stats"`
	}
	_ = json.Unmarshal(recReply.Body.Bytes(), &replyResp)
	if !replyResp.Comment.IsAdmin || replyResp.Comment.AuthorName != "博主" || replyResp.Comment.RootID != c1.ID || replyResp.Stats.Total != 3 {
		t.Fatalf("博主回复实体不符预期: %+v", replyResp)
	}

	// DELETE /api/comments/{id}：删除根评论 c1 应级联删除博主回复（共 2 条）。
	recDel := env.doJSON(http.MethodDelete, fmt.Sprintf("%s/api/comments/%d", env.cfg.AdminPath, c1.ID), nil, cookie)
	if recDel.Code != http.StatusOK {
		t.Fatalf("删除评论失败: %d %s", recDel.Code, recDel.Body.String())
	}
	var delResp struct {
		Deleted      bool                `json:"deleted"`
		DeletedCount int64               `json:"deleted_count"`
		Stats        domain.CommentStats `json:"stats"`
	}
	_ = json.Unmarshal(recDel.Body.Bytes(), &delResp)
	if !delResp.Deleted || delResp.DeletedCount != 2 || delResp.Stats.Total != 1 {
		t.Fatalf("删除根评论级联结果不符预期: %+v", delResp)
	}
}

func TestNotificationsCRUDMaskingTestAndPostPublishEvent(t *testing.T) {
	// 1. 未注入 Notifier 时返回 503。
	envOff := newTestEnvWithExtras(t, nil, false, false)
	cookieOff := envOff.setupAndLogin()
	if rec := envOff.doJSON(http.MethodGet, envOff.cfg.AdminPath+"/api/notifications", nil, cookieOff); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("未注入 Notifier 服务时应返回 503，实际 %d", rec.Code)
	}

	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 2. 创建 Telegram / 企业微信 / SMTP 三个渠道，确认接口响应绝不回显明文密钥。
	tgSecret := "77889900:AAFFGGHHIIJJKKLLMMNNOOPP"
	wcSecret := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=wecom-secret-key-9988"
	smtpSecret := "smtp-super-secret-password-2026"

	recTG := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/notifications", map[string]any{
		"name":    "个人 Telegram",
		"type":    "telegram",
		"enabled": true,
		"events":  []string{"comment.created", "post.published"},
		"telegram": map[string]any{
			"bot_token":    tgSecret,
			"chat_id":      "100012345",
			"api_base_url": "https://api.telegram.org",
		},
	}, cookie)
	if recTG.Code != http.StatusCreated {
		t.Fatalf("创建 Telegram 渠道失败: %d %s", recTG.Code, recTG.Body.String())
	}
	if strings.Contains(recTG.Body.String(), tgSecret) {
		t.Fatalf("创建 Telegram 渠道响应泄露了明文 Bot Token: %s", recTG.Body.String())
	}
	var tgCreated struct {
		Channel domain.NotificationChannelView `json:"channel"`
	}
	_ = json.Unmarshal(recTG.Body.Bytes(), &tgCreated)
	if !tgCreated.Channel.SecretConfigured || tgCreated.Channel.SecretMasked == "" {
		t.Errorf("Telegram 渠道脱敏状态异常: %+v", tgCreated.Channel)
	}

	recWC := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/notifications", map[string]any{
		"name":    "企业微信群",
		"type":    "wecom",
		"enabled": true,
		"events":  []string{"comment.created"},
		"wecom":   map[string]any{"webhook_url": wcSecret},
	}, cookie)
	if recWC.Code != http.StatusCreated || strings.Contains(recWC.Body.String(), wcSecret) {
		t.Fatalf("创建企业微信渠道失败或泄露密钥: %d %s", recWC.Code, recWC.Body.String())
	}

	recSMTP := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/notifications", map[string]any{
		"name":    "博主邮箱",
		"type":    "smtp",
		"enabled": true,
		"events":  []string{"comment.created", "comment.replied"},
		"smtp": map[string]any{
			"host":       "smtp.example.com",
			"port":       465,
			"username":   "noreply@example.com",
			"password":   smtpSecret,
			"from_email": "noreply@example.com",
			"from_name":  "zBlog",
			"to_email":   "admin@example.com",
			"tls_mode":   "ssl",
		},
	}, cookie)
	if recSMTP.Code != http.StatusCreated || strings.Contains(recSMTP.Body.String(), smtpSecret) {
		t.Fatalf("创建 SMTP 渠道失败或泄露密码: %d %s", recSMTP.Code, recSMTP.Body.String())
	}
	if env.notifier.lastInput == nil || env.notifier.lastInput.SMTP == nil || !strings.Contains(env.notifier.lastInput.SMTP.From, "noreply@example.com") || !env.notifier.lastInput.SMTP.UseTLS {
		t.Errorf("SMTP 友好入参映射至 domain.SMTPConfig 不符预期: %+v", env.notifier.lastInput)
	}

	// 3. GET /api/notifications 返回全部 3 个脱敏渠道且零明文泄露。
	recList := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/notifications", nil, cookie)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /api/notifications 失败: %d", recList.Code)
	}
	rawList := recList.Body.String()
	for _, secret := range []string{tgSecret, wcSecret, smtpSecret} {
		if strings.Contains(rawList, secret) {
			t.Fatalf("GET /api/notifications 泄露明文凭据 %q", secret)
		}
	}

	// 4. PUT /api/notifications/{id}：留空 bot_token 时保留原加密密钥。
	recUpd := env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/notifications/%d", env.cfg.AdminPath, tgCreated.Channel.ID), map[string]any{
		"name":    "个人 Telegram（已改名）",
		"type":    "telegram",
		"enabled": true,
		"events":  []string{"post.published"},
		"telegram": map[string]any{
			"bot_token": "",
			"chat_id":   "100012345",
		},
	}, cookie)
	if recUpd.Code != http.StatusOK {
		t.Fatalf("更新通知渠道失败: %d %s", recUpd.Code, recUpd.Body.String())
	}
	var updResp struct {
		Channel domain.NotificationChannelView `json:"channel"`
	}
	_ = json.Unmarshal(recUpd.Body.Bytes(), &updResp)
	if !updResp.Channel.SecretConfigured || updResp.Channel.SecretMasked != domain.MaskSecret(tgSecret) {
		t.Fatalf("更新时留空 bot_token 应保留原密钥: %+v", updResp.Channel)
	}

	// 5. POST /api/notifications/{id}/test：成功返 200，失败透传清晰中文错误返 502。
	recTestOK := env.doJSON(http.MethodPost, fmt.Sprintf("%s/api/notifications/%d/test", env.cfg.AdminPath, tgCreated.Channel.ID), map[string]any{}, cookie)
	if recTestOK.Code != http.StatusOK {
		t.Fatalf("测试通知成功场景应返 200，实际 %d %s", recTestOK.Code, recTestOK.Body.String())
	}
	env.notifier.testErr = errors.New("Telegram 接口返回错误：chat not found")
	recTestFail := env.doJSON(http.MethodPost, fmt.Sprintf("%s/api/notifications/%d/test", env.cfg.AdminPath, tgCreated.Channel.ID), map[string]any{}, cookie)
	if recTestFail.Code != http.StatusBadGateway || !strings.Contains(recTestFail.Body.String(), "chat not found") {
		t.Fatalf("测试通知失败应返回 502 与具体错误原因，实际 %d %s", recTestFail.Code, recTestFail.Body.String())
	}

	// 6. 校验文章发布触发异步 post.published 通知（草稿不发，首次发布发，已发布二次编辑不重复发）。
	recDraft := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/posts", map[string]any{
		"title":      "草稿不通知",
		"slug":       "draft-no-notify",
		"content_md": "草稿正文",
		"status":     "draft",
	}, cookie)
	var draftPost struct {
		Post domain.Post `json:"post"`
	}
	_ = json.Unmarshal(recDraft.Body.Bytes(), &draftPost)
	if len(env.notifier.recordedEvents()) != 0 {
		t.Fatalf("新建草稿不应触发发布通知: %+v", env.notifier.recordedEvents())
	}

	// 草稿首次转为已发布 -> 触发 1 次 post.published。
	_ = env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/posts/%d", env.cfg.AdminPath, draftPost.Post.ID), map[string]any{
		"title":      "草稿转发布",
		"slug":       "draft-no-notify",
		"content_md": "正式正文",
		"status":     "published",
	}, cookie)
	if evs := env.notifier.recordedEvents(); len(evs) != 1 || evs[0].Event != domain.NotifyEventPostPublished || !strings.HasSuffix(evs[0].URL, "/posts/draft-no-notify.html") {
		t.Fatalf("草稿转发布未触发预期 post.published 通知: %+v", evs)
	}

	// 已发布文章二次编辑 -> 不重复触发。
	_ = env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/posts/%d", env.cfg.AdminPath, draftPost.Post.ID), map[string]any{
		"title":      "草稿转发布（修订）",
		"slug":       "draft-no-notify",
		"content_md": "修订正文",
		"status":     "published",
	}, cookie)
	if len(env.notifier.recordedEvents()) != 1 {
		t.Fatalf("已发布文章二次编辑不应重复发送发布通知: %+v", env.notifier.recordedEvents())
	}

	// 新建直接发布 -> 再触发 1 次（共 2 次）。
	_ = env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/posts", map[string]any{
		"title":      "直发文章",
		"slug":       "direct-publish-notify",
		"content_md": "直发正文",
		"status":     "published",
	}, cookie)
	if evs := env.notifier.recordedEvents(); len(evs) != 2 || evs[1].Event != domain.NotifyEventPostPublished {
		t.Fatalf("直发文章未触发 post.published 通知: %+v", evs)
	}

	// 7. DELETE /api/notifications/{id}。
	if recDel := env.doJSON(http.MethodDelete, fmt.Sprintf("%s/api/notifications/%d", env.cfg.AdminPath, tgCreated.Channel.ID), nil, cookie); recDel.Code != http.StatusOK {
		t.Fatalf("删除通知渠道失败: %d %s", recDel.Code, recDel.Body.String())
	}

	// 8. 核验概览统计包含启用通知渠道数（3 - 1 = 2）。
	recDash := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/dashboard", nil, cookie)
	var dashResp struct {
		Stats domain.DashboardStats `json:"stats"`
	}
	_ = json.Unmarshal(recDash.Body.Bytes(), &dashResp)
	if dashResp.Stats.EnabledNotifyChannels != 2 {
		t.Errorf("概览启用通知渠道数应为 2，实际 %d", dashResp.Stats.EnabledNotifyChannels)
	}
}

func TestAuthorSocialAndBuiltinCommentSettings(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 1. 校验新默认博主信息与内置评论默认项。
	recGet := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/settings", nil, cookie)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/settings 失败: %d", recGet.Code)
	}
	var initSet struct {
		Site domain.SiteConfig `json:"site"`
	}
	_ = json.Unmarshal(recGet.Body.Bytes(), &initSet)
	if initSet.Site.AuthorName != "博主" ||
		initSet.Site.AuthorGitHub != "" ||
		initSet.Site.AuthorQQ != "" ||
		initSet.Site.AuthorWechat != "" ||
		initSet.Site.CommentProvider != "builtin" ||
		initSet.Site.CommentModeration {
		t.Fatalf("新默认博主资料或内置评论配置不符预期: %+v", initSet.Site)
	}

	// 2. 更新博主社交字段与评论先审后发开关，验证持久化与 L2 构建。
	beforeBuilds := env.ssg.eventCount()
	recPut := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":         "示例博客",
		"author_name":        "示例博主",
		"author_github":      "https://github.com/example-author",
		"author_qq":          "123456789",
		"author_wechat":      "demo_wechat_dev",
		"comment_provider":   "builtin",
		"comment_moderation": true,
	}, cookie)
	if recPut.Code != http.StatusOK {
		t.Fatalf("保存博主社交与内置评论设置失败: %d %s", recPut.Code, recPut.Body.String())
	}
	if env.ssg.eventCount() <= beforeBuilds {
		t.Errorf("保存设置应触发 L2 全量构建")
	}
	var updatedSet struct {
		Site domain.SiteConfig `json:"site"`
	}
	_ = json.Unmarshal(recPut.Body.Bytes(), &updatedSet)
	if updatedSet.Site.AuthorQQ != "123456789" || updatedSet.Site.AuthorWechat != "demo_wechat_dev" || updatedSet.Site.CommentProvider != "builtin" || !updatedSet.Site.CommentModeration {
		t.Fatalf("更新后回读博主社交与评论审核设置不符预期: %+v", updatedSet.Site)
	}

	// 3. 非法社交字段拦截。
	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{"非法 GitHub 伪协议", map[string]any{"author_github": "javascript:alert(1)"}},
		{"非法 QQ 含字母", map[string]any{"author_qq": "abc123"}},
		{"非法微信号含中文", map[string]any{"author_wechat": "非法微信号"}},
	} {
		rec := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", tc.payload, cookie)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s 应返回 400，实际 %d (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
}

/* ==================== 11. 注册用户管理、注册开关与 SMTP 状态测试 ==================== */

type fakeEmailSender struct {
	hasActive bool
	err       error
	sentTo    []string
}

func (f *fakeEmailSender) HasActiveSMTP(context.Context) (bool, error) {
	return f.hasActive, f.err
}

func (f *fakeEmailSender) SendEmail(_ context.Context, to, _, _ string) error {
	f.sentTo = append(f.sentTo, to)
	return nil
}

func TestUsersAdminWorkflowAndServiceUnavailable(t *testing.T) {
	// 1. 未注入 Users 服务时返回 503。
	envOff := newTestEnvWithExtras(t, nil, false, false)
	cookieOff := envOff.setupAndLogin()
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, envOff.cfg.AdminPath + "/api/users", nil},
		{http.MethodPut, envOff.cfg.AdminPath + "/api/users/1/status", map[string]any{"status": "disabled"}},
		{http.MethodDelete, envOff.cfg.AdminPath + "/api/users/1", nil},
	} {
		rec := envOff.doJSON(tc.method, tc.path, tc.body, cookieOff)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("未注入 Users 时 %s %s 应返回 503，实际 %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 2. 注入真实 user.Service 校验分页、筛选、禁用踢下线、概览统计与删用户回减点赞。
	dir := t.TempDir()
	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		switch k {
		case "ZBLOG_SITE_URL":
			return "http://localhost:8080", true
		case "ZBLOG_DATA_DIR":
			return dir, true
		case "ZBLOG_ADMIN_PATH":
			return "/studio-x9k", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.EnsureDataDirs()
	store, err := sqlite.Open(context.Background(), filepath.Join(cfg.DBDir(), "users.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	emailSender := &fakeEmailSender{hasActive: true}
	userSvc := user.New(user.Options{
		Store:       store,
		EmailSender: emailSender,
		SiteURL:     cfg.SiteURL,
	})
	authMgr := newFakeAuth(store, func() time.Time { return now })
	ssgMock := &fakeSSG{}
	h, err := admin.NewHandler(admin.Dependencies{
		Config:      cfg,
		Store:       store,
		Auth:        authMgr,
		Markdown:    &fakeMarkdown{},
		Media:       &fakeMediaManager{store: store},
		SSG:         ssgMock,
		Renderer:    &fakeRenderer{},
		Cipher:      &fakeCipher{},
		Users:       userSvc,
		EmailSender: emailSender,
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("构造带 Users 依赖的 Handler 失败: %v", err)
	}
	env := &testEnv{t: t, cfg: cfg, store: store, auth: authMgr, ssg: ssgMock, handler: h, now: now}
	cookie := env.setupAndLogin()

	ctx := context.Background()
	pwdHash, err := auth.HashPassword("UserPass123!")
	if err != nil {
		t.Fatal(err)
	}
	alice := &domain.User{
		Username:     "alice_dev",
		Email:        "alice@example.com",
		Nickname:     "爱丽丝",
		PasswordHash: pwdHash,
		Status:       domain.UserStatusActive,
		CreatedAt:    now,
	}
	bob := &domain.User{
		Username:     "bob_ops",
		Email:        "bob@example.com",
		Nickname:     "鲍勃",
		PasswordHash: pwdHash,
		Status:       domain.UserStatusActive,
		CreatedAt:    now.Add(time.Minute),
	}
	if err := store.CreateUser(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateUser(ctx, bob); err != nil {
		t.Fatal(err)
	}

	// 为 alice 签发活跃会话，并创建文章 + 点赞 + 评论。
	_, aliceToken, _, err := userSvc.Login(ctx, domain.UserLoginInput{Account: "alice_dev", Password: "UserPass123!"})
	if err != nil {
		t.Fatalf("alice 登录失败: %v", err)
	}
	pubAt := now
	post := &domain.Post{
		Slug:        "user-like-target",
		Title:       "点赞统计测试文章",
		ContentMD:   "正文",
		ContentHTML: "<p>正文</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &pubAt,
	}
	if err := store.CreatePost(ctx, post, nil); err != nil {
		t.Fatal(err)
	}
	beforePost, _ := store.GetPostByID(ctx, post.ID)
	if _, liked, err := userSvc.TogglePostLike(ctx, alice.ID, post.ID); err != nil || !liked {
		t.Fatalf("alice 点赞失败: liked=%v err=%v", liked, err)
	}
	if err := store.CreateComment(ctx, &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    post.ID,
		UserID:      &alice.ID,
		AuthorName:  alice.Nickname,
		AuthorEmail: alice.Email,
		ContentRaw:  "好文章",
		ContentHTML: "<p>好文章</p>",
		Status:      domain.CommentStatusApproved,
		CreatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}

	// 未认证与缺少 CSRF 头保护校验。
	if r := env.doJSON(http.MethodGet, cfg.AdminPath+"/api/users", nil, nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("未登录请求 GET /api/users 应返回 401，实际 %d", r.Code)
	}
	if r := env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/users/%d/status", cfg.AdminPath, alice.ID), map[string]any{"status": "disabled"}, cookie, [2]string{admin.CSRFHeaderName, ""}); r.Code != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 请求头修改用户状态应返回 403，实际 %d", r.Code)
	}

	// GET /api/users 列表与脱敏校验。
	recList := env.doJSON(http.MethodGet, cfg.AdminPath+"/api/users?status=active&q=alice&page=1&page_size=20", nil, cookie)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /api/users 失败: %d %s", recList.Code, recList.Body.String())
	}
	if strings.Contains(recList.Body.String(), "password_hash") || strings.Contains(recList.Body.String(), pwdHash) {
		t.Fatalf("GET /api/users 严禁泄露 password_hash: %s", recList.Body.String())
	}
	var listResp struct {
		Items      []domain.User    `json:"items"`
		Total      int              `json:"total"`
		Page       int              `json:"page"`
		PageSize   int              `json:"page_size"`
		TotalPages int              `json:"total_pages"`
		Stats      domain.UserStats `json:"stats"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0].Username != "alice_dev" || listResp.Items[0].CommentCount != 1 || listResp.Items[0].LikeCount != 1 {
		t.Fatalf("用户列表筛选或计数不符预期: %+v", listResp.Items)
	}
	if listResp.Stats.Total != 3 || listResp.Stats.Active != 3 || listResp.Stats.Disabled != 0 {
		t.Fatalf("用户统计不符预期: %+v", listResp.Stats)
	}

	// 非法 status 筛选返回 400。
	if r := env.doJSON(http.MethodGet, cfg.AdminPath+"/api/users?status=unknown", nil, cookie); r.Code != http.StatusBadRequest {
		t.Fatalf("非法用户状态筛选应返回 400，实际 %d", r.Code)
	}

	// GET /api/dashboard 验证用户统计。
	recDash := env.doJSON(http.MethodGet, cfg.AdminPath+"/api/dashboard", nil, cookie)
	var dashResp struct {
		Stats domain.DashboardStats `json:"stats"`
	}
	_ = json.Unmarshal(recDash.Body.Bytes(), &dashResp)
	if dashResp.Stats.TotalUsers != 3 || dashResp.Stats.ActiveUsers != 3 {
		t.Fatalf("概览统计用户数不符预期: %+v", dashResp.Stats)
	}

	// PUT /api/users/{id}/status 禁用 alice 并验证其会话立即失效。
	recDisable := env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/users/%d/status", cfg.AdminPath, alice.ID), map[string]any{"status": "disabled"}, cookie)
	if recDisable.Code != http.StatusOK {
		t.Fatalf("禁用用户失败: %d %s", recDisable.Code, recDisable.Body.String())
	}
	var statusResp struct {
		User  domain.User      `json:"user"`
		Stats domain.UserStats `json:"stats"`
	}
	_ = json.Unmarshal(recDisable.Body.Bytes(), &statusResp)
	if statusResp.User.Status != domain.UserStatusDisabled || statusResp.Stats.Disabled != 1 || statusResp.Stats.Active != 2 {
		t.Fatalf("禁用后状态或统计异常: %+v", statusResp)
	}
	if _, authErr := userSvc.Authenticate(ctx, aliceToken); !errors.Is(authErr, domain.ErrForbidden) && !errors.Is(authErr, domain.ErrUnauthorized) {
		t.Fatalf("禁用用户后原会话必须失效，实际 err=%v", authErr)
	}

	// 非法状态与不存在用户错误码校验。
	if r := env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/users/%d/status", cfg.AdminPath, alice.ID), map[string]any{"status": "banned"}, cookie); r.Code != http.StatusBadRequest {
		t.Fatalf("非法用户状态应返回 400，实际 %d", r.Code)
	}
	if r := env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/users/99999/status", cfg.AdminPath), map[string]any{"status": "active"}, cookie); r.Code != http.StatusNotFound {
		t.Fatalf("更新不存在用户应返回 404，实际 %d", r.Code)
	}

	// 重新启用 alice。
	recEnable := env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/users/%d/status", cfg.AdminPath, alice.ID), map[string]any{"status": "active"}, cookie)
	if recEnable.Code != http.StatusOK {
		t.Fatalf("启用用户失败: %d %s", recEnable.Code, recEnable.Body.String())
	}

	// DELETE /api/users/{id} 删除 alice，校验回减点赞数且不改动文章 content_updated_at。
	recDel := env.doJSON(http.MethodDelete, fmt.Sprintf("%s/api/users/%d", cfg.AdminPath, alice.ID), nil, cookie)
	if recDel.Code != http.StatusOK {
		t.Fatalf("删除用户失败: %d %s", recDel.Code, recDel.Body.String())
	}
	var delResp struct {
		Deleted bool             `json:"deleted"`
		Stats   domain.UserStats `json:"stats"`
	}
	_ = json.Unmarshal(recDel.Body.Bytes(), &delResp)
	if !delResp.Deleted || delResp.Stats.Total != 2 || delResp.Stats.Active != 2 {
		t.Fatalf("删除用户后统计异常: %+v", delResp)
	}
	afterPost, _ := store.GetPostByID(ctx, post.ID)
	if afterPost.Likes != 0 || !afterPost.ContentUpdatedAt.Equal(beforePost.ContentUpdatedAt) {
		t.Fatalf("删除用户应回减点赞数为 0 且不碰 content_updated_at，实际 likes=%d updated=%v", afterPost.Likes, afterPost.ContentUpdatedAt)
	}
	if r := env.doJSON(http.MethodDelete, fmt.Sprintf("%s/api/users/%d", cfg.AdminPath, alice.ID), nil, cookie); r.Code != http.StatusNotFound {
		t.Fatalf("重复删除不存在用户应返回 404，实际 %d", r.Code)
	}
}

func TestUserRegistrationSettingAndSMTPConfiguredFlag(t *testing.T) {
	// 1. EmailSender 未注入时回退检查 store 中已启用的 SMTP 渠道。
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	recInit := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/settings", nil, cookie)
	if recInit.Code != http.StatusOK {
		t.Fatalf("读取初始设置失败: %d", recInit.Code)
	}
	var initResp struct {
		Site           domain.SiteConfig `json:"site"`
		SMTPConfigured bool              `json:"smtp_configured"`
	}
	_ = json.Unmarshal(recInit.Body.Bytes(), &initResp)
	if !initResp.Site.UserRegistrationEnabled || initResp.SMTPConfigured {
		t.Fatalf("初始默认设置应为开放注册且 smtp_configured=false，实际: %+v", initResp)
	}

	// 新增已启用 SMTP 渠道后，回退探测应返回 smtp_configured=true。
	recSMTP := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/notifications", map[string]any{
		"name":    "测试 SMTP",
		"type":    "smtp",
		"enabled": true,
		"events":  []string{"comment.created"},
		"smtp": map[string]any{
			"host":     "127.0.0.1",
			"port":     2525,
			"username": "mailer@example.com",
			"password": "secret",
			"from":     "mailer@example.com",
			"to":       "admin@example.com",
			"use_tls":  false,
		},
	}, cookie)
	if recSMTP.Code != http.StatusCreated {
		t.Fatalf("创建 SMTP 渠道失败: %d %s", recSMTP.Code, recSMTP.Body.String())
	}

	recAfterSMTP := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/settings", nil, cookie)
	var afterSMTPResp struct {
		SMTPConfigured bool `json:"smtp_configured"`
	}
	_ = json.Unmarshal(recAfterSMTP.Body.Bytes(), &afterSMTPResp)
	if !afterSMTPResp.SMTPConfigured {
		t.Fatalf("启用 SMTP 渠道后回退检查应返回 smtp_configured=true")
	}

	// 2. 更新关闭新用户注册（显式 false），并验证空值/省略不破坏配置、非法值返回 400。
	recClose := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":                "zBlog",
		"user_registration_enabled": false,
	}, cookie)
	if recClose.Code != http.StatusOK {
		t.Fatalf("关闭用户注册失败: %d %s", recClose.Code, recClose.Body.String())
	}
	var closedResp struct {
		Site           domain.SiteConfig `json:"site"`
		SMTPConfigured bool              `json:"smtp_configured"`
	}
	_ = json.Unmarshal(recClose.Body.Bytes(), &closedResp)
	if closedResp.Site.UserRegistrationEnabled || !closedResp.SMTPConfigured {
		t.Fatalf("关闭注册后回读不符预期: %+v", closedResp)
	}

	// 传入空字符串或省略该字段时不得意外覆写既有值。
	recEmpty := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":                "zBlog",
		"user_registration_enabled": "",
	}, cookie)
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("空字符串保留注册开关失败: %d %s", recEmpty.Code, recEmpty.Body.String())
	}
	var keepResp struct {
		Site domain.SiteConfig `json:"site"`
	}
	_ = json.Unmarshal(recEmpty.Body.Bytes(), &keepResp)
	if keepResp.Site.UserRegistrationEnabled {
		t.Fatalf("传入空字符串不应覆写已关闭的注册开关")
	}

	// 字符串 "true" 兼容恢复开启。
	recOpen := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":                "zBlog",
		"user_registration_enabled": "true",
	}, cookie)
	if recOpen.Code != http.StatusOK {
		t.Fatalf("开启注册失败: %d %s", recOpen.Code, recOpen.Body.String())
	}
	var openResp struct {
		Site domain.SiteConfig `json:"site"`
	}
	_ = json.Unmarshal(recOpen.Body.Bytes(), &openResp)
	if !openResp.Site.UserRegistrationEnabled {
		t.Fatalf("字符串 true 应恢复开启注册")
	}

	// 非法类型/字符串应返回 400。
	if bad := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":                "zBlog",
		"user_registration_enabled": "maybe",
	}, cookie); bad.Code != http.StatusBadRequest {
		t.Fatalf("非法 user_registration_enabled 应返回 400，实际 %d", bad.Code)
	}
}

func TestAdminSendUserNotification(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		switch k {
		case "ZBLOG_SITE_URL":
			return "http://localhost:8080", true
		case "ZBLOG_DATA_DIR":
			return dir, true
		case "ZBLOG_ADMIN_PATH":
			return "/studio-x9k", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.EnsureDataDirs()
	store, err := sqlite.Open(context.Background(), filepath.Join(cfg.DBDir(), "notify.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	emailSender := &fakeEmailSender{hasActive: true}
	userSvc := user.New(user.Options{
		Store:       store,
		EmailSender: emailSender,
		SiteURL:     cfg.SiteURL,
		Now:         func() time.Time { return now },
	})
	t.Cleanup(func() { _ = userSvc.Shutdown(context.Background()) })
	authMgr := newFakeAuth(store, func() time.Time { return now })
	authMgr.realArgon = true
	h, err := admin.NewHandler(admin.Dependencies{
		Config:      cfg,
		Store:       store,
		Auth:        authMgr,
		Markdown:    &fakeMarkdown{},
		Media:       &fakeMediaManager{store: store},
		SSG:         &fakeSSG{},
		Renderer:    &fakeRenderer{},
		Cipher:      &fakeCipher{},
		Users:       userSvc,
		EmailSender: emailSender,
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("构造 Handler 失败: %v", err)
	}
	env := &testEnv{t: t, cfg: cfg, store: store, auth: authMgr, handler: h, now: now}
	cookie := env.setupAndLogin()

	ctx := context.Background()
	alice := &domain.User{Username: "n_alice", Email: "n-alice@example.com", Nickname: "Alice", PasswordHash: "$h1", Status: domain.UserStatusActive, CreatedAt: now}
	bob := &domain.User{Username: "n_bob", Email: "n-bob@example.com", Nickname: "Bob", PasswordHash: "$h2", Status: domain.UserStatusActive, CreatedAt: now}
	charlie := &domain.User{Username: "n_charlie", Email: "n-charlie@example.com", Nickname: "Charlie", PasswordHash: "$h3", Status: domain.UserStatusDisabled, CreatedAt: now}
	for _, u := range []*domain.User{alice, bob, charlie} {
		if err := store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}

	endpoint := cfg.AdminPath + "/api/users/notifications"

	// 1. 未登录 401 与缺 CSRF 头 403。
	if r := env.doJSON(http.MethodPost, endpoint, map[string]any{"scope": "all", "title": "测试", "content": "内容"}, nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("未登录调用发通知应返回 401，实际 %d", r.Code)
	}
	if r := env.doJSON(http.MethodPost, endpoint, map[string]any{"scope": "all", "title": "测试", "content": "内容"}, cookie, [2]string{admin.CSRFHeaderName, ""}); r.Code != http.StatusForbidden {
		t.Fatalf("缺 CSRF 头应返回 403，实际 %d", r.Code)
	}

	// 2. 向单个指定用户发送站内通知。
	recOne := env.doJSON(http.MethodPost, endpoint, map[string]any{
		"scope":    "user",
		"user_id":  alice.ID,
		"title":    "单独提醒",
		"content":  "你的账号资料已同步",
		"link_url": "/account/#settings",
	}, cookie)
	if recOne.Code != http.StatusOK || !strings.Contains(recOne.Body.String(), `"recipient_count":1`) {
		t.Fatalf("单用户发送站内通知失败: %d %s", recOne.Code, recOne.Body.String())
	}

	// 3. 向全站正常用户广播通知（包含自动创建的博主账号、alice 与 bob 共 3 人，不含已禁用的 charlie）。
	recAll := env.doJSON(http.MethodPost, endpoint, map[string]any{
		"scope":    "all",
		"title":    "全站公告",
		"content":  "个人记录中心已上线",
		"link_url": "https://blog.example.com/posts/hello/",
	}, cookie)
	if recAll.Code != http.StatusOK || !strings.Contains(recAll.Body.String(), `"recipient_count":3`) {
		t.Fatalf("全站广播应送达 3 名活跃用户: %d %s", recAll.Code, recAll.Body.String())
	}
	if cnt, _ := store.CountUserUnreadNotifications(ctx, alice.ID); cnt != 2 {
		t.Fatalf("Alice 期望有 2 条未读消息，实际 %d", cnt)
	}
	if cnt, _ := store.CountUserUnreadNotifications(ctx, bob.ID); cnt != 1 {
		t.Fatalf("Bob 期望有 1 条未读消息，实际 %d", cnt)
	}
	if cnt, _ := store.CountUserUnreadNotifications(ctx, charlie.ID); cnt != 0 {
		t.Fatalf("已禁用用户 Charlie 不应收到通知，实际 %d", cnt)
	}

	// 4. 目标用户不存在返回 404，非法 scope 或 link_url 返回 400。
	if r := env.doJSON(http.MethodPost, endpoint, map[string]any{
		"scope": "user", "user_id": 999999, "title": "无效", "content": "无效",
	}, cookie); r.Code != http.StatusNotFound {
		t.Fatalf("不存在用户应返回 404，实际 %d %s", r.Code, r.Body.String())
	}
	if r := env.doJSON(http.MethodPost, endpoint, map[string]any{
		"scope": "invalid", "title": "无效", "content": "无效",
	}, cookie); r.Code != http.StatusBadRequest {
		t.Fatalf("非法 scope 应返回 400，实际 %d", r.Code)
	}
	if r := env.doJSON(http.MethodPost, endpoint, map[string]any{
		"scope": "all", "title": "危险链接", "content": "内容", "link_url": "javascript:alert(1)",
	}, cookie); r.Code != http.StatusBadRequest {
		t.Fatalf("危险 link_url 应返回 400，实际 %d", r.Code)
	}
}

func TestAdminPasswordChangeRateLimit(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 验证跨不同 IP 提交 5 次错误密码后，第 6 次换新 IP 仍返回 429（纯账号维度锁定）。
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodPost, "/studio-x9k/api/auth/password", strings.NewReader(`{"current_password":"WrongPassword123!","new_password":"NewStrongPass123!"}`))
		req.RemoteAddr = fmt.Sprintf("198.51.100.%d:1234", i+10)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("第 %d 次输错当前密码期望 400，实际 %d: %s", i+1, rec.Code, rec.Body.String())
		}
	}

	reqLocked := httptest.NewRequest(http.MethodPost, "/studio-x9k/api/auth/password", strings.NewReader(`{"current_password":"StrongPass123!","new_password":"NewStrongPass123!"}`))
	reqLocked.RemoteAddr = "203.0.113.99:4321"
	reqLocked.Header.Set("Content-Type", "application/json")
	reqLocked.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	reqLocked.AddCookie(cookie)
	recLocked := httptest.NewRecorder()
	env.handler.ServeHTTP(recLocked, reqLocked)
	if recLocked.Code != http.StatusTooManyRequests {
		t.Fatalf("连续 5 次输错原密码后即使切换 IP 第 6 次也期望 429 锁定，实际 %d: %s", recLocked.Code, recLocked.Body.String())
	}

	// 验证并发突刺请求严格串行化：最多仅允许 5 次密码校验失败，其余全部返回 429。
	envRace := newTestEnv(t, nil)
	raceCookie := envRace.setupAndLogin()
	var (
		wg          sync.WaitGroup
		mu          sync.Mutex
		badReqCount int
		lockedCount int
	)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/studio-x9k/api/auth/password", strings.NewReader(`{"current_password":"WrongPassword123!","new_password":"NewStrongPass123!"}`))
			req.RemoteAddr = fmt.Sprintf("198.51.100.%d:5000", idx+20)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
			req.AddCookie(raceCookie)
			rec := httptest.NewRecorder()
			envRace.handler.ServeHTTP(rec, req)
			mu.Lock()
			defer mu.Unlock()
			switch rec.Code {
			case http.StatusBadRequest:
				badReqCount++
			case http.StatusTooManyRequests:
				lockedCount++
			default:
				t.Errorf("并发改密出现非预期状态码 %d: %s", rec.Code, rec.Body.String())
			}
		}(i)
	}
	wg.Wait()
	if badReqCount != 5 || lockedCount != 7 {
		t.Fatalf("并发后台改密限流串行化失效: badReq=%d locked=%d（期望 5/7）", badReqCount, lockedCount)
	}
}

func TestTwikooConfigWhitelistAndSRIValidation(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	validSRI := "sha384-" + strings.Repeat("A", 64)
	recOK := env.doJSON(http.MethodPut, "/studio-x9k/api/settings", map[string]any{
		"site_title":          "zBlog",
		"posts_per_page":      10,
		"theme_default_mode":  "auto",
		"comment_provider":    "twikoo",
		"comment_config_json": fmt.Sprintf(`{"env_id":"https://twikoo.example.com","js_url":"https://cdn.example.com/twikoo.min.js","integrity":%q}`, validSRI),
	}, cookie)
	if recOK.Code != http.StatusOK {
		t.Fatalf("合法 Twikoo js_url+integrity 保存失败: %d %s", recOK.Code, recOK.Body.String())
	}
	if !strings.Contains(recOK.Body.String(), "twikoo.min.js") || !strings.Contains(recOK.Body.String(), validSRI) {
		t.Fatalf("合法 Twikoo js_url/integrity 未被保留: %s", recOK.Body.String())
	}

	// 明文 http:// js_url 与非法 SRI 均须返回 400。
	for _, badCfg := range []string{
		`{"env_id":"https://twikoo.example.com","js_url":"http://cdn.example.com/twikoo.min.js"}`,
		`{"env_id":"https://twikoo.example.com","integrity":"md5-invalid"}`,
	} {
		recBad := env.doJSON(http.MethodPut, "/studio-x9k/api/settings", map[string]any{
			"site_title":          "zBlog",
			"posts_per_page":      10,
			"theme_default_mode":  "auto",
			"comment_provider":    "twikoo",
			"comment_config_json": badCfg,
		}, cookie)
		if recBad.Code != http.StatusBadRequest {
			t.Errorf("非法 Twikoo 配置 %s 期望返回 400，实际 %d: %s", badCfg, recBad.Code, recBad.Body.String())
		}
	}
}

func TestAdminAuthorUserManagement(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		switch k {
		case "ZBLOG_SITE_URL":
			return "https://blog.example.com", true
		case "ZBLOG_DATA_DIR":
			return dir, true
		case "ZBLOG_ADMIN_PATH":
			return "/studio-x9k", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.EnsureDataDirs()
	store, err := sqlite.Open(context.Background(), filepath.Join(cfg.DBDir(), "author_admin.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	if err := store.SetSettings(ctx, map[string]string{
		domain.SettingAuthorName:   "站长测试",
		domain.SettingAuthorAvatar: "/uploads/author.webp",
		domain.SettingAuthorBio:    "个人简介",
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 25, 11, 0, 0, 0, time.UTC)
	emailSender := &fakeEmailSender{hasActive: false}
	userSvc := user.New(user.Options{
		Store:       store,
		EmailSender: emailSender,
		SiteURL:     cfg.SiteURL,
		Now:         func() time.Time { return now },
	})
	t.Cleanup(func() { _ = userSvc.Shutdown(context.Background()) })
	authMgr := newFakeAuth(store, func() time.Time { return now })
	authMgr.realArgon = true
	h, err := admin.NewHandler(admin.Dependencies{
		Config:      cfg,
		Store:       store,
		Auth:        authMgr,
		Markdown:    &fakeMarkdown{},
		Media:       &fakeMediaManager{store: store},
		SSG:         &fakeSSG{},
		Renderer:    &fakeRenderer{},
		Cipher:      &fakeCipher{},
		Users:       userSvc,
		EmailSender: emailSender,
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("构造 Handler 失败: %v", err)
	}
	env := &testEnv{t: t, cfg: cfg, store: store, auth: authMgr, handler: h, now: now}
	cookie := env.setupAndLogin()

	listEndpoint := cfg.AdminPath + "/api/users"

	// 1. 单独的 /api/users/author 设置路由已移除。
	if r := env.doJSON(http.MethodGet, cfg.AdminPath+"/api/users/author", nil, cookie); r.Code != http.StatusNotFound && r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("已移除的 /api/users/author 应返回 404/405，实际 %d", r.Code)
	}

	// 2. 初始化向导完成后应已自动创建博主前台账号（用户名跟随管理员，密码随机独立隔离、绝不复用管理员密码）。
	authorUser, err := userSvc.GetAuthorUser(ctx)
	if err != nil || authorUser == nil || !authorUser.IsAuthor || authorUser.Username != "owner" || authorUser.Nickname != "站长测试" || authorUser.Email != "owner@blog.example.com" || authorUser.Website != "https://blog.example.com" {
		t.Fatalf("初始化应自动创建博主前台账号，实际 user=%+v err=%v", authorUser, err)
	}
	if _, _, _, lErr := userSvc.Login(ctx, domain.UserLoginInput{Account: "owner", Password: "StrongPass123!"}); lErr == nil {
		t.Fatalf("自动创建的博主前台账号不得允许使用后台管理员密码登录")
	}

	// 2.5. 通过后台 POST /api/users/{id}/password 为博主设置独立前台密码并成功登录。
	recReset := env.doJSON(http.MethodPost, fmt.Sprintf("%s/api/users/%d/password", cfg.AdminPath, authorUser.ID), map[string]any{
		"new_password": "AuthorFrontOnly123!",
	}, cookie)
	if recReset.Code != http.StatusOK {
		t.Fatalf("重设博主独立前台密码失败: %d %s", recReset.Code, recReset.Body.String())
	}
	if uLogin, _, _, lErr := userSvc.Login(ctx, domain.UserLoginInput{Account: "owner", Password: "AuthorFrontOnly123!"}); lErr != nil || !uLogin.IsAuthor {
		t.Fatalf("设置独立前台密码后博主前台登录失败: user=%+v err=%v", uLogin, lErr)
	}

	// 3. GET /api/users 列表同步标出 item.is_author，且不返回多余的 author_user/author_defaults 字段。
	recList := env.doJSON(http.MethodGet, listEndpoint, nil, cookie)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /api/users 失败: %d %s", recList.Code, recList.Body.String())
	}
	if strings.Contains(recList.Body.String(), `"author_defaults"`) {
		t.Fatalf("精简后的 GET /api/users 不应再包含 author_defaults: %s", recList.Body.String())
	}
	var listResp struct {
		Items []domain.User `json:"items"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 1 || !listResp.Items[0].IsAuthor {
		t.Fatalf("用户列表未正确标记博主账号状态: %+v", listResp)
	}

	// 4. 站点设置修改 author_name / author_avatar / author_bio 时应完整同步至博主前台账号。
	recSet := env.doJSON(http.MethodPut, cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":         "测试博客",
		"author_name":        "同步新昵称",
		"author_avatar":      "/uploads/synced-avatar.webp",
		"author_bio":         "同步新简介",
		"posts_per_page":     10,
		"theme_default_mode": "auto",
	}, cookie)
	if recSet.Code != http.StatusOK {
		t.Fatalf("更新站点设置失败: %d %s", recSet.Code, recSet.Body.String())
	}
	afterSync, err := userSvc.GetAuthorUser(ctx)
	if err != nil || afterSync == nil || afterSync.Nickname != "同步新昵称" || afterSync.Avatar != "/uploads/synced-avatar.webp" || afterSync.Bio != "同步新简介" {
		t.Fatalf("修改站点博主设置后未全量同步至博主前台账号: user=%+v err=%v", afterSync, err)
	}

	// 5. 修改管理员密码时应吊销博主既有前台会话，但绝不将管理员新密码复制到博主前台账号。
	_, oldFrontToken, _, err := userSvc.Login(ctx, domain.UserLoginInput{Account: "owner", Password: "AuthorFrontOnly123!"})
	if err != nil {
		t.Fatal(err)
	}
	recPwd := env.doJSON(http.MethodPost, cfg.AdminPath+"/api/auth/password", map[string]any{
		"current_password": "StrongPass123!",
		"new_password":     "AdminSyncedPass789!",
	}, cookie)
	if recPwd.Code != http.StatusOK {
		t.Fatalf("修改管理员密码失败: %d %s", recPwd.Code, recPwd.Body.String())
	}
	if _, authErr := userSvc.Authenticate(ctx, oldFrontToken); !errors.Is(authErr, domain.ErrUnauthorized) {
		t.Fatalf("管理员改密后旧前台会话应失效，实际 err=%v", authErr)
	}
	if _, _, _, oldErr := userSvc.Login(ctx, domain.UserLoginInput{Account: "owner", Password: "AdminSyncedPass789!"}); oldErr == nil {
		t.Fatalf("管理员新密码不得用于登录博主前台账号")
	}
	if _, _, _, keepErr := userSvc.Login(ctx, domain.UserLoginInput{Account: "owner", Password: "AuthorFrontOnly123!"}); keepErr != nil {
		t.Fatalf("独立博主前台密码在管理员改密后仍应有效: %v", keepErr)
	}
}

func TestSystemSettings_DockerListenAndRealIPHeader(t *testing.T) {
	var notifiedHeaders []string
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.DockerBindHost = "127.0.0.1"
		cfg.HostPort = 28080
	})
	env.handler.SetOnRealIPHeaderChange(func(hdr string) {
		notifiedHeaders = append(notifiedHeaders, hdr)
	})
	cookie := env.setupAndLogin()

	// 1. GET /api/settings 默认值应为 127.0.0.1 与 X-Forwarded-For。
	recInit := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/settings", nil, cookie)
	if recInit.Code != http.StatusOK {
		t.Fatalf("GET /api/settings 失败: %d %s", recInit.Code, recInit.Body.String())
	}
	var initResp struct {
		Site   domain.SiteConfig `json:"site"`
		System struct {
			DockerListenHost       string   `json:"docker_listen_host"`
			ActiveDockerListenHost string   `json:"active_docker_listen_host"`
			DockerHostPort         int      `json:"docker_host_port"`
			DockerListenSynced     bool     `json:"docker_listen_synced"`
			RealIPHeader           string   `json:"real_ip_header"`
			RealIPHeaderSource     string   `json:"real_ip_header_source"`
			TrustedProxies         []string `json:"trusted_proxies"`
		} `json:"system"`
	}
	if err := json.Unmarshal(recInit.Body.Bytes(), &initResp); err != nil {
		t.Fatalf("解析初始化系统设置响应失败: %v", err)
	}
	if initResp.System.DockerListenHost != "127.0.0.1" || !initResp.System.DockerListenSynced || initResp.System.DockerHostPort != 28080 {
		t.Fatalf("系统设置 Docker 默认值异常: %+v", initResp.System)
	}
	if initResp.System.RealIPHeader != "X-Forwarded-For" || initResp.System.RealIPHeaderSource != "default" {
		t.Fatalf("系统设置 RealIPHeader 默认值异常: %+v", initResp.System)
	}

	// 2. PUT 保存 0.0.0.0 与自定义请求头，校验落库、同步状态提示与热更新回调。
	recSave := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":         "系统设置测试",
		"docker_listen_host": "0.0.0.0",
		"real_ip_header":     "Ali-CDN-Real-IP",
	}, cookie)
	if recSave.Code != http.StatusOK {
		t.Fatalf("保存合法系统设置失败: %d %s", recSave.Code, recSave.Body.String())
	}
	var saveResp struct {
		Site   domain.SiteConfig `json:"site"`
		System struct {
			DockerListenHost       string `json:"docker_listen_host"`
			ActiveDockerListenHost string `json:"active_docker_listen_host"`
			DockerListenSynced     bool   `json:"docker_listen_synced"`
			RealIPHeader           string `json:"real_ip_header"`
			RealIPHeaderSource     string `json:"real_ip_header_source"`
		} `json:"system"`
	}
	if err := json.Unmarshal(recSave.Body.Bytes(), &saveResp); err != nil {
		t.Fatal(err)
	}
	if saveResp.System.DockerListenHost != "0.0.0.0" || saveResp.System.ActiveDockerListenHost != "127.0.0.1" || saveResp.System.DockerListenSynced {
		t.Fatalf("保存 Docker 监听地址后状态不符预期: %+v", saveResp.System)
	}
	if saveResp.System.RealIPHeader != "Ali-CDN-Real-IP" || saveResp.System.RealIPHeaderSource != "db" {
		t.Fatalf("保存 RealIPHeader 后状态不符预期: %+v", saveResp.System)
	}
	if len(notifiedHeaders) == 0 || notifiedHeaders[len(notifiedHeaders)-1] != "Ali-CDN-Real-IP" {
		t.Fatalf("保存后未触发 OnRealIPHeaderChange 热更新回调: %v", notifiedHeaders)
	}

	// 3. 非法 Docker 监听地址与非法请求头返回 400。
	for _, bad := range []map[string]any{
		{"site_title": "bad", "docker_listen_host": "example.com"},
		{"site_title": "bad", "docker_listen_host": "127.0.0.1:8080"},
		{"site_title": "bad", "real_ip_header": "Authorization"},
		{"site_title": "bad", "real_ip_header": "Bad Header"},
	} {
		recBad := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", bad, cookie)
		if recBad.Code != http.StatusBadRequest {
			t.Fatalf("非法系统设置 %v 应返回 400，实际 %d: %s", bad, recBad.Code, recBad.Body.String())
		}
	}

	// 4. 若环境变量锁定 ZBLOG_REAL_IP_HEADER，接口返回 env 来源并忽略数据库覆盖。
	envLocked := newTestEnv(t, func(cfg *config.Config) {
		cfg.RealIPHeader = "CF-Connecting-IP"
	})
	cookieLocked := envLocked.setupAndLogin()
	recLockedSave := envLocked.doJSON(http.MethodPut, envLocked.cfg.AdminPath+"/api/settings", map[string]any{
		"site_title":         "锁头测试",
		"docker_listen_host": "192.168.1.20",
		"real_ip_header":     "X-Real-IP",
	}, cookieLocked)
	if recLockedSave.Code != http.StatusOK {
		t.Fatalf("环境变量锁定时保存设置失败: %d %s", recLockedSave.Code, recLockedSave.Body.String())
	}
	var lockedResp struct {
		System struct {
			DockerListenHost   string `json:"docker_listen_host"`
			RealIPHeader       string `json:"real_ip_header"`
			RealIPHeaderSource string `json:"real_ip_header_source"`
		} `json:"system"`
	}
	_ = json.Unmarshal(recLockedSave.Body.Bytes(), &lockedResp)
	if lockedResp.System.DockerListenHost != "192.168.1.20" {
		t.Fatalf("手工输入合法 IP 192.168.1.20 保存失败: %+v", lockedResp.System)
	}
	if lockedResp.System.RealIPHeader != "CF-Connecting-IP" || lockedResp.System.RealIPHeaderSource != "env" {
		t.Fatalf("环境变量锁定时应优先返回 env 来源 CF-Connecting-IP，实际 %+v", lockedResp.System)
	}
}

func TestSystemSettings_TrustedProxiesOverrideAndReset(t *testing.T) {
	var notifiedProxies []string
	envPrefixes, err := domain.ParseTrustedProxies("127.0.0.1/32, ::1/128, 172.16.0.0/12, 192.168.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.TrustedProxies = envPrefixes
		cfg.TrustedProxiesFromEnv = true
	})
	env.handler.SetOnTrustedProxiesChange(func(raw string) {
		notifiedProxies = append(notifiedProxies, raw)
	})
	cookie := env.setupAndLogin()

	// 1. 初始状态：未在后台覆盖时应回显 env 来源，且公网节点直连 203.0.113.20 应为未信任。
	getFromNode := func() (int, []byte) {
		req := httptest.NewRequest(http.MethodGet, env.cfg.AdminPath+"/api/settings", nil)
		req.RemoteAddr = "203.0.113.20:443"
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Bytes()
	}

	code, body := getFromNode()
	if code != http.StatusOK {
		t.Fatalf("GET /api/settings 失败: %d %s", code, string(body))
	}
	var initResp struct {
		System struct {
			TrustedProxies       []string `json:"trusted_proxies"`
			TrustedProxiesText   string   `json:"trusted_proxies_text"`
			TrustedProxiesSource string   `json:"trusted_proxies_source"`
			EnvTrustedProxies    []string `json:"env_trusted_proxies"`
			DirectRemoteIP       string   `json:"direct_remote_ip"`
			DirectRemoteTrusted  bool     `json:"direct_remote_trusted"`
		} `json:"system"`
	}
	if err := json.Unmarshal(body, &initResp); err != nil {
		t.Fatal(err)
	}
	if initResp.System.TrustedProxiesSource != "env" || initResp.System.DirectRemoteTrusted || initResp.System.DirectRemoteIP != "203.0.113.20" {
		t.Fatalf("初始 env 信任反代状态异常: %+v", initResp.System)
	}
	if len(initResp.System.EnvTrustedProxies) != 4 {
		t.Fatalf("初始 env_trusted_proxies 数量异常: %+v", initResp.System.EnvTrustedProxies)
	}

	// 2. 后台添加 0.0.0.0/0 覆盖环境变量，验证落库、来源切为 db、触发热更新回调且诊断中直连节点变为信任反代。
	reqSave := httptest.NewRequest(http.MethodPut, env.cfg.AdminPath+"/api/settings", strings.NewReader(`{"site_title":"信任反代测试","trusted_proxies":"127.0.0.1/32, ::1/128, 172.16.0.0/12, 192.168.0.0/16, 0.0.0.0/0"}`))
	reqSave.RemoteAddr = "203.0.113.20:443"
	reqSave.Header.Set("Content-Type", "application/json")
	reqSave.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	reqSave.AddCookie(cookie)
	recSave := httptest.NewRecorder()
	env.handler.ServeHTTP(recSave, reqSave)
	if recSave.Code != http.StatusOK {
		t.Fatalf("保存含 0.0.0.0/0 的信任反代配置失败: %d %s", recSave.Code, recSave.Body.String())
	}
	var saveResp struct {
		Site   domain.SiteConfig `json:"site"`
		System struct {
			TrustedProxies       []string `json:"trusted_proxies"`
			TrustedProxiesText   string   `json:"trusted_proxies_text"`
			TrustedProxiesSource string   `json:"trusted_proxies_source"`
			DirectRemoteTrusted  bool     `json:"direct_remote_trusted"`
		} `json:"system"`
	}
	if err := json.Unmarshal(recSave.Body.Bytes(), &saveResp); err != nil {
		t.Fatal(err)
	}
	wantText := "127.0.0.1/32, ::1/128, 172.16.0.0/12, 192.168.0.0/16, 0.0.0.0/0"
	if saveResp.System.TrustedProxiesSource != "db" || saveResp.System.TrustedProxiesText != wantText || !saveResp.System.DirectRemoteTrusted {
		t.Fatalf("保存 0.0.0.0/0 后系统状态不符预期: %+v", saveResp.System)
	}
	if saveResp.Site.TrustedProxies != wantText {
		t.Fatalf("SiteConfig.TrustedProxies 未同步落库: %q", saveResp.Site.TrustedProxies)
	}
	if len(notifiedProxies) == 0 || notifiedProxies[len(notifiedProxies)-1] != wantText {
		t.Fatalf("保存后未触发 OnTrustedProxiesChange 回调: %v", notifiedProxies)
	}

	// 3. 非法 CIDR/IP 返回 400。
	for _, bad := range []string{"not-an-ip", "10.0.0.1/33", "fe80::1%eth0"} {
		recBad := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/settings", map[string]any{
			"site_title":      "bad",
			"trusted_proxies": bad,
		}, cookie)
		if recBad.Code != http.StatusBadRequest {
			t.Fatalf("非法 trusted_proxies %q 应返回 400，实际 %d: %s", bad, recBad.Code, recBad.Body.String())
		}
	}

	// 4. 提交空串清空后台覆盖，恢复回退至 env 来源并同步热更新。
	reqReset := httptest.NewRequest(http.MethodPut, env.cfg.AdminPath+"/api/settings", strings.NewReader(`{"site_title":"恢复信任反代","trusted_proxies":""}`))
	reqReset.RemoteAddr = "203.0.113.20:443"
	reqReset.Header.Set("Content-Type", "application/json")
	reqReset.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	reqReset.AddCookie(cookie)
	recReset := httptest.NewRecorder()
	env.handler.ServeHTTP(recReset, reqReset)
	if recReset.Code != http.StatusOK {
		t.Fatalf("清空恢复信任反代失败: %d %s", recReset.Code, recReset.Body.String())
	}
	var resetResp struct {
		System struct {
			TrustedProxiesSource string `json:"trusted_proxies_source"`
			DirectRemoteTrusted  bool   `json:"direct_remote_trusted"`
		} `json:"system"`
	}
	_ = json.Unmarshal(recReset.Body.Bytes(), &resetResp)
	if resetResp.System.TrustedProxiesSource != "env" || resetResp.System.DirectRemoteTrusted {
		t.Fatalf("清空后应回退至 env 来源且拒绝 203.0.113.20: %+v", resetResp.System)
	}
	if notifiedProxies[len(notifiedProxies)-1] != "" {
		t.Fatalf("清空后应通知热更新空串以触发回退，实际: %v", notifiedProxies)
	}
}

func TestPostFlagsEndpoint_LightweightToggleAndBuildPlanning(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 1. 创建一篇包含代码块的大正文已发布文章，以及一篇草稿文章。
	codeHeavyMD := "# 蓝奏云 SDK\n\n```python\nheaders = {'Cookie': 'phpdisk_info=xxx'}\nsql = \"SELECT * FROM files WHERE id=1 OR 1=1\"\n```\n"
	recCreate := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/posts", map[string]any{
		"title":      "蓝奏云 python sdk库",
		"slug":       "lanzou-python-sdk",
		"content_md": codeHeavyMD,
		"tags":       []string{"Python", "SDK"},
		"status":     "published",
	}, cookie)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("创建测试文章失败: %d %s", recCreate.Code, recCreate.Body.String())
	}
	var createResp struct {
		Post domain.Post `json:"post"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}

	recDraft := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/posts", map[string]any{
		"title":      "草稿推荐位测试",
		"slug":       "draft-flags-test",
		"content_md": "draft body",
		"status":     "draft",
	}, cookie)
	if recDraft.Code != http.StatusCreated {
		t.Fatalf("创建草稿失败: %d %s", recDraft.Code, recDraft.Body.String())
	}
	var draftResp struct {
		Post domain.Post `json:"post"`
	}
	_ = json.Unmarshal(recDraft.Body.Bytes(), &draftResp)

	// 2. 轻量切换单字段 is_featured=true（不携带任何正文），应仅更新推荐位并触发已发布站点的全量构建。
	pubPostID := createResp.Post.ID
	flagsPath := fmt.Sprintf("%s/api/posts/%d/flags", env.cfg.AdminPath, pubPostID)
	recFlagOn := env.doJSON(http.MethodPut, flagsPath, map[string]any{
		"is_featured": true,
	}, cookie)
	if recFlagOn.Code != http.StatusOK {
		t.Fatalf("设置推荐位失败: %d %s", recFlagOn.Code, recFlagOn.Body.String())
	}
	var flagOnResp struct {
		Post  domain.Post `json:"post"`
		Build struct {
			Triggered bool   `json:"triggered"`
			Synced    bool   `json:"synced"`
			Message   string `json:"message"`
		} `json:"build"`
	}
	if err := json.Unmarshal(recFlagOn.Body.Bytes(), &flagOnResp); err != nil {
		t.Fatal(err)
	}
	if !flagOnResp.Post.IsFeatured || flagOnResp.Post.IsPinned || flagOnResp.Post.IsCarousel {
		t.Fatalf("仅设置 is_featured=true 时其它推荐位应保持 false: %+v", flagOnResp.Post)
	}
	if flagOnResp.Post.ContentMD != codeHeavyMD || len(flagOnResp.Post.Tags) != 2 {
		t.Fatalf("轻量推荐位接口不得破坏正文或标签: len(tags)=%d", len(flagOnResp.Post.Tags))
	}
	if !flagOnResp.Build.Triggered {
		t.Fatalf("已发布文章切换推荐位后应触发静态化构建: %+v", flagOnResp.Build)
	}

	// 3. 取消推荐 is_featured=false 并验证数据库持久化。
	recFlagOff := env.doJSON(http.MethodPut, flagsPath, map[string]any{
		"is_featured": false,
		"is_pinned":   true,
	}, cookie)
	if recFlagOff.Code != http.StatusOK {
		t.Fatalf("更新多推荐位失败: %d %s", recFlagOff.Code, recFlagOff.Body.String())
	}
	gotPub, err := env.store.GetPostByID(context.Background(), pubPostID)
	if err != nil {
		t.Fatal(err)
	}
	if gotPub.IsFeatured || !gotPub.IsPinned || gotPub.IsCarousel {
		t.Fatalf("数据库推荐位状态与预期不符: %+v", gotPub)
	}

	// 4. 草稿文章切换推荐位不应触发构建。
	recDraftFlag := env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/posts/%d/flags", env.cfg.AdminPath, draftResp.Post.ID), map[string]any{
		"is_carousel": true,
	}, cookie)
	if recDraftFlag.Code != http.StatusOK {
		t.Fatalf("草稿设置推荐位失败: %d %s", recDraftFlag.Code, recDraftFlag.Body.String())
	}
	var draftFlagResp struct {
		Post  domain.Post `json:"post"`
		Build struct {
			Triggered bool   `json:"triggered"`
			Synced    bool   `json:"synced"`
			Message   string `json:"message"`
		} `json:"build"`
	}
	_ = json.Unmarshal(recDraftFlag.Body.Bytes(), &draftFlagResp)
	if !draftFlagResp.Post.IsCarousel || draftFlagResp.Build.Triggered {
		t.Fatalf("草稿设置推荐位后状态异常或误触发了构建: post=%+v build=%+v", draftFlagResp.Post, draftFlagResp.Build)
	}

	// 5. 参数校验与鉴权/CSRF 防护：空体 400、不存在 404、缺 CSRF 403。
	recEmpty := env.doJSON(http.MethodPut, flagsPath, map[string]any{}, cookie)
	if recEmpty.Code != http.StatusBadRequest {
		t.Fatalf("空请求体应返回 400，实际 %d: %s", recEmpty.Code, recEmpty.Body.String())
	}
	recNotFound := env.doJSON(http.MethodPut, env.cfg.AdminPath+"/api/posts/99999/flags", map[string]any{"is_pinned": true}, cookie)
	if recNotFound.Code != http.StatusNotFound {
		t.Fatalf("不存在文章应返回 404，实际 %d: %s", recNotFound.Code, recNotFound.Body.String())
	}
	reqNoCSRF := httptest.NewRequest(http.MethodPut, flagsPath, strings.NewReader(`{"is_pinned":false}`))
	reqNoCSRF.Header.Set("Content-Type", "application/json")
	reqNoCSRF.AddCookie(cookie)
	recNoCSRF := httptest.NewRecorder()
	env.handler.ServeHTTP(recNoCSRF, reqNoCSRF)
	if recNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 请求头应被拒绝 403，实际 %d", recNoCSRF.Code)
	}
}

func TestAdminSubcategoriesAndMarkdownRoundtrip(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 1. 创建一级父分类与二级子分类。
	recParent := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/categories", map[string]any{
		"name": "后端开发", "slug": "backend", "sort_order": 1,
	}, cookie)
	if recParent.Code != http.StatusCreated {
		t.Fatalf("创建父分类失败: %d %s", recParent.Code, recParent.Body.String())
	}
	var parentResp struct {
		Category domain.Category `json:"category"`
	}
	_ = json.Unmarshal(recParent.Body.Bytes(), &parentResp)

	recChild := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/categories", map[string]any{
		"parent_id": parentResp.Category.ID,
		"name":      "Go 工程",
		"slug":      "go",
		"sort_order": 1,
	}, cookie)
	if recChild.Code != http.StatusCreated {
		t.Fatalf("创建二级子分类失败: %d %s", recChild.Code, recChild.Body.String())
	}
	var childResp struct {
		Category domain.Category `json:"category"`
	}
	_ = json.Unmarshal(recChild.Body.Bytes(), &childResp)
	if childResp.Category.ParentID == nil || *childResp.Category.ParentID != parentResp.Category.ID {
		t.Fatalf("创建子分类返回未携带 parent_id: %+v", childResp.Category)
	}

	// 2. 拒绝三级分类与有子分类的一级分类降级。
	recL3 := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/categories", map[string]any{
		"parent_id": childResp.Category.ID,
		"name":      "三级非法",
		"slug":      "level3",
	}, cookie)
	if recL3.Code != http.StatusBadRequest {
		t.Fatalf("期望拒绝三级分类 400，实际 %d: %s", recL3.Code, recL3.Body.String())
	}

	recOtherRoot := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/categories", map[string]any{
		"name": "其他", "slug": "other",
	}, cookie)
	var otherResp struct {
		Category domain.Category `json:"category"`
	}
	_ = json.Unmarshal(recOtherRoot.Body.Bytes(), &otherResp)

	recDowngrade := env.doJSON(http.MethodPut, fmt.Sprintf("%s/api/categories/%d", env.cfg.AdminPath, parentResp.Category.ID), map[string]any{
		"parent_id": otherResp.Category.ID,
		"name":      "后端开发",
		"slug":      "backend",
	}, cookie)
	if recDowngrade.Code != http.StatusBadRequest {
		t.Fatalf("期望拒绝已有子分类的一级分类降级 400，实际 %d: %s", recDowngrade.Code, recDowngrade.Body.String())
	}

	// 3. 在子分类下创建文章并验证按父分类过滤聚合返回。
	recPost := env.doJSON(http.MethodPost, env.cfg.AdminPath+"/api/posts", map[string]any{
		"title":       "二级分类聚合测试",
		"slug":        "subcat-post",
		"content_md":  "正文内容",
		"category_id": childResp.Category.ID,
		"status":      "published",
	}, cookie)
	if recPost.Code != http.StatusCreated {
		t.Fatalf("创建文章失败: %d %s", recPost.Code, recPost.Body.String())
	}

	recFilter := env.doJSON(http.MethodGet, fmt.Sprintf("%s/api/posts?category_id=%d", env.cfg.AdminPath, parentResp.Category.ID), nil, cookie)
	if recFilter.Code != http.StatusOK {
		t.Fatalf("按父分类筛选文章失败: %d %s", recFilter.Code, recFilter.Body.String())
	}
	var listResp struct {
		Total int           `json:"total"`
		Items []domain.Post `json:"items"`
	}
	_ = json.Unmarshal(recFilter.Body.Bytes(), &listResp)
	if listResp.Total != 1 || len(listResp.Items) != 1 || listResp.Items[0].Slug != "subcat-post" {
		t.Fatalf("父分类聚合筛选应返回 1 篇子分类文章，实际: %+v", listResp)
	}

	// 4. 验证 Markdown 导出包含 "后端开发 / Go 工程"，并在新环境导入时自动重建两级分类。
	recExport := env.doJSON(http.MethodGet, env.cfg.AdminPath+"/api/posts/export", nil, cookie)
	if recExport.Code != http.StatusOK {
		t.Fatalf("导出失败: %d", recExport.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(recExport.Body.Bytes()), int64(recExport.Body.Len()))
	if err != nil {
		t.Fatalf("解析导出 ZIP 失败: %v", err)
	}
	var mdRaw []byte
	for _, f := range zr.File {
		if f.Name == "posts/subcat-post.md" {
			rc, _ := f.Open()
			mdRaw, _ = io.ReadAll(rc)
			_ = rc.Close()
		}
	}
	if !strings.Contains(string(mdRaw), "category: 后端开发 / Go 工程") {
		t.Fatalf("导出 Frontmatter 应包含二级分类路径，实际:\n%s", string(mdRaw))
	}

	// 使用全新后台实例导入该 .md 文件，验证自动创建父+子两级分类。
	env2 := newTestEnv(t, nil)
	cookie2 := env2.setupAndLogin()

	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file", "subcat-post.md")
	_, _ = fw.Write(mdRaw)
	_ = mw.WriteField("conflict", "overwrite")
	_ = mw.Close()

	reqImp := httptest.NewRequest(http.MethodPost, env2.cfg.AdminPath+"/api/posts/import", &mp)
	reqImp.Header.Set("Content-Type", mw.FormDataContentType())
	reqImp.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	reqImp.AddCookie(cookie2)
	recImport := httptest.NewRecorder()
	env2.handler.ServeHTTP(recImport, reqImp)
	if recImport.Code != http.StatusOK {
		t.Fatalf("导入失败: %d %s", recImport.Code, recImport.Body.String())
	}
	imported, err := env2.store.GetPostBySlug(context.Background(), "subcat-post")
	if err != nil || imported.Category == nil || imported.Category.Parent == nil {
		t.Fatalf("导入后未重建二级分类层级: post=%+v err=%v", imported, err)
	}
	if imported.Category.Parent.Name != "后端开发" || imported.Category.Name != "Go 工程" {
		t.Fatalf("导入后分类层级名称不匹配: parent=%q child=%q", imported.Category.Parent.Name, imported.Category.Name)
	}
}

func TestEmptyFrontmatterAndZipImportAtomicity(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	postImport := func(filename string, raw []byte) *httptest.ResponseRecorder {
		var mp bytes.Buffer
		mw := multipart.NewWriter(&mp)
		fw, _ := mw.CreateFormFile("file", filename)
		_, _ = fw.Write(raw)
		_ = mw.WriteField("conflict", "overwrite")
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, env.cfg.AdminPath+"/api/posts/import", &mp)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. 空 Frontmatter 必须保留下方正文而非当作普通 Markdown 误解析。
	recEmptyFM := postImport("empty-fm-post.md", []byte("---\n---\n\n正文段落"))
	if recEmptyFM.Code != http.StatusOK {
		t.Fatalf("空 Frontmatter 导入失败: %d %s", recEmptyFM.Code, recEmptyFM.Body.String())
	}
	gotEmptyFM, err := env.store.GetPostBySlug(context.Background(), "empty-fm-post")
	if err != nil || strings.TrimSpace(gotEmptyFM.ContentMD) != "正文段落" {
		t.Fatalf("空 Frontmatter 正文异常: post=%+v err=%v", gotEmptyFM, err)
	}

	// 2. ZIP 首条合法后接非法路径条目时必须在落库前整体拒绝，不留下半截写入。
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fGood, _ := zw.Create("posts/good.md")
	_, _ = fGood.Write([]byte("---\ntitle: Good\nslug: good-zip-item\n---\nBody"))
	fBad, _ := zw.Create("../escape.md")
	_, _ = fBad.Write([]byte("---\ntitle: Bad\n---\nBad"))
	_ = zw.Close()

	recZip := postImport("bad-bundle.zip", zipBuf.Bytes())
	if recZip.Code != http.StatusBadRequest {
		t.Fatalf("包含非法路径的 ZIP 应返回 400，实际 %d: %s", recZip.Code, recZip.Body.String())
	}
	if _, gErr := env.store.GetPostBySlug(context.Background(), "good-zip-item"); !errors.Is(gErr, domain.ErrNotFound) {
		t.Fatalf("ZIP 预校验失败后不应部分写入合法条目: err=%v", gErr)
	}
}

type zeroContentUpdatedPageStore struct {
	domain.Store
	pages []domain.Page
}

func (s *zeroContentUpdatedPageStore) ListPages(_ context.Context, _ bool) ([]domain.Page, error) {
	out := make([]domain.Page, len(s.pages))
	copy(out, s.pages)
	return out, nil
}

func TestMarkdownExport_PageZeroContentUpdatedAtFallback(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	fallbackUpdatedAt := time.Date(2026, 6, 15, 9, 30, 0, 0, time.UTC)
	explicitContentAt := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	wrappedStore := &zeroContentUpdatedPageStore{
		Store: env.store,
		pages: []domain.Page{
			{
				ID:        1,
				Slug:      "fallback-page",
				Title:     "回退更新时间测试页",
				ContentMD: "正文 1",
				Status:    domain.StatusPublished,
				Template:  domain.PageTemplatePage,
				UpdatedAt: fallbackUpdatedAt,
			},
			{
				ID:        2,
				Slug:      "both-zero-page",
				Title:     "双零值时间测试页",
				ContentMD: "正文 2",
				Status:    domain.StatusDraft,
				Template:  domain.PageTemplatePage,
			},
			{
				ID:               3,
				Slug:             "explicit-page",
				Title:            "显式内容更新时间测试页",
				ContentMD:        "正文 3",
				Status:           domain.StatusPublished,
				Template:         domain.PageTemplatePage,
				ContentUpdatedAt: explicitContentAt,
				UpdatedAt:        fallbackUpdatedAt,
			},
		},
	}

	h, err := admin.NewHandler(admin.Dependencies{
		Config:   env.cfg,
		Store:    wrappedStore,
		Auth:     env.auth,
		Markdown: &fakeMarkdown{},
		Media:    env.media,
		SSG:      env.ssg,
		Renderer: env.renderer,
		Cipher:   env.cipher,
		AI:       env.ai,
		Comments: env.comments,
		Notifier: env.notifier,
	})
	if err != nil {
		t.Fatalf("构造 admin.Handler 失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, env.cfg.AdminPath+"/api/posts/export", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("导出独立页失败: %d %s", rec.Code, rec.Body.String())
	}

	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("解析导出 ZIP 失败: %v", err)
	}
	contents := make(map[string]string, len(zr.File))
	for _, f := range zr.File {
		rc, openErr := f.Open()
		if openErr != nil {
			t.Fatalf("打开 ZIP 条目 %s 失败: %v", f.Name, openErr)
		}
		raw, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil {
			t.Fatalf("读取 ZIP 条目 %s 失败: %v", f.Name, readErr)
		}
		contents[f.Name] = string(raw)
	}

	fallbackDoc := contents["pages/fallback-page.md"]
	if strings.Contains(fallbackDoc, "0001-01-01") {
		t.Fatalf("独立页零值 ContentUpdatedAt 不应输出 0001-01-01:\n%s", fallbackDoc)
	}
	if !strings.Contains(fallbackDoc, "updated: \""+fallbackUpdatedAt.Format(time.RFC3339)+"\"") &&
		!strings.Contains(fallbackDoc, "updated: "+fallbackUpdatedAt.Format(time.RFC3339)) {
		t.Fatalf("独立页零值 ContentUpdatedAt 应回退输出 UpdatedAt，实际:\n%s", fallbackDoc)
	}

	bothZeroDoc := contents["pages/both-zero-page.md"]
	if strings.Contains(bothZeroDoc, "0001-01-01") || strings.Contains(bothZeroDoc, "\nupdated:") {
		t.Fatalf("独立页双零值时间应省略 updated 字段且不含 0001-01-01，实际:\n%s", bothZeroDoc)
	}

	explicitDoc := contents["pages/explicit-page.md"]
	if !strings.Contains(explicitDoc, "updated: \""+explicitContentAt.Format(time.RFC3339)+"\"") &&
		!strings.Contains(explicitDoc, "updated: "+explicitContentAt.Format(time.RFC3339)) {
		t.Fatalf("独立页非零 ContentUpdatedAt 应优先输出 ContentUpdatedAt，实际:\n%s", explicitDoc)
	}
}
