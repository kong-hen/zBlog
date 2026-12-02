package user

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"zblog/internal/auth"
	"zblog/internal/domain"
)

const (
	defaultUserSessionTTL       = 7 * 24 * time.Hour
	invalidVerificationCodeMsg  = "邮箱验证码无效或已过期，请重新获取"
	verificationCodeTTL         = 10 * time.Minute
	maxVerificationAttempts     = domain.MaxEmailVerificationAttempts
	verificationPurposeRegister = "register"
	maxUserAgentLength          = 256
	defaultMinSendCodeDuration  = 300 * time.Millisecond
	sendCodeTimingJitterMS      = 80
)

// Store 抽象用户业务服务所需的最小持久化接口（由 domain.Store 满足）。
type Store interface {
	GetSettings(ctx context.Context) (map[string]string, error)
	GetSetting(ctx context.Context, key string) (string, error)
	SetSettings(ctx context.Context, kv map[string]string) error
	CreateUser(ctx context.Context, u *domain.User) error
	GetUserByID(ctx context.Context, id int64) (*domain.User, error)
	GetUserByUsername(ctx context.Context, username string) (*domain.User, error)
	GetUserByEmail(ctx context.Context, email string) (*domain.User, error)
	UpdateUserProfile(ctx context.Context, id int64, input domain.UserProfileInput) (*domain.User, error)
	UpdateUserPassword(ctx context.Context, id int64, passwordHash string) error
	UpdateUserLastLogin(ctx context.Context, id int64, loginAt time.Time) error
	UpdateUserStatus(ctx context.Context, id int64, status domain.UserStatus) (*domain.User, error)
	DeleteUser(ctx context.Context, id int64) error
	ListUsers(ctx context.Context, filter domain.UserFilter) (*domain.PagedResult[domain.User], error)
	CountUsersByStatus(ctx context.Context) (domain.UserStats, error)

	CreateUserSession(ctx context.Context, s *domain.UserSession) error
	GetUserSessionByTokenHash(ctx context.Context, tokenHash string) (*domain.UserSession, error)
	DeleteUserSession(ctx context.Context, tokenHash string) error
	DeleteAllUserSessions(ctx context.Context, userID int64) error
	CleanExpiredUserSessions(ctx context.Context) (int64, error)

	CreateEmailVerificationCode(ctx context.Context, code *domain.EmailVerificationCode) error
	GetLatestEmailVerificationCode(ctx context.Context, email, purpose string) (*domain.EmailVerificationCode, error)
	IncrementEmailVerificationCodeAttempts(ctx context.Context, id int64) error
	MarkEmailVerificationCodeUsed(ctx context.Context, id int64, usedAt time.Time) error
	RegisterUserWithVerificationCode(ctx context.Context, codeID int64, usedAt time.Time, u *domain.User, sess *domain.UserSession) error
	CleanExpiredVerificationCodes(ctx context.Context) (int64, error)

	TogglePostLike(ctx context.Context, userID, postID int64) (counts domain.PostCounts, liked bool, err error)
	ListUserLikedPostIDs(ctx context.Context, userID int64, postIDs []int64) ([]int64, error)

	CreateUserNotification(ctx context.Context, n *domain.UserNotification) error
	BroadcastUserNotification(ctx context.Context, n domain.UserNotification) (int, error)
	ListUserNotifications(ctx context.Context, filter domain.UserNotificationFilter) (*domain.PagedResult[domain.UserNotification], int, error)
	CountUserUnreadNotifications(ctx context.Context, userID int64) (int, error)
	MarkUserNotificationRead(ctx context.Context, userID, id int64) (int, error)
	MarkAllUserNotificationsRead(ctx context.Context, userID int64) (int64, error)
	DeleteUserNotification(ctx context.Context, userID, id int64) (int, error)
	GetUserAccountSummary(ctx context.Context, userID int64) (domain.UserAccountSummary, error)
	ListUserComments(ctx context.Context, filter domain.UserCommentFilter) (*domain.PagedResult[domain.UserCommentRecord], error)
	DeleteUserOwnComment(ctx context.Context, userID, commentID int64) (int64, error)
	ListUserLikedPosts(ctx context.Context, userID int64, page, pageSize int) (*domain.PagedResult[domain.UserLikedPostRecord], error)
	UnlikePost(ctx context.Context, userID, postID int64) (counts domain.PostCounts, removed bool, err error)
}

// Options 配置前台用户注册、认证、资料管理与点赞服务。
type Options struct {
	Store               Store
	EmailSender         domain.EmailSender
	Stats               domain.StatsCollector
	SiteURL             string
	SessionTTL          time.Duration
	CodeHashKey         string
	MinSendCodeDuration time.Duration
	SyncEmailSend       bool
	LoginRateLimiter    *auth.LoginRateLimiter
	PasswordRateLimiter *auth.LoginRateLimiter
	CodeRateLimiter     *CodeRateLimiter
	Now                 func() time.Time
	Logger              *slog.Logger
}

type sendCodeMailTask struct {
	email      string
	subject    string
	body       string
	codeID     int64
	reservedAt time.Time
	createdAt  time.Time
}

// Service 实现 domain.UserService，提供完整的前台用户注册登录、会话、资料与文章点赞服务。
type Service struct {
	store          Store
	emailSender    domain.EmailSender
	stats          domain.StatsCollector
	siteURL        string
	sessionTTL     time.Duration
	codeHashKey    []byte
	minSendCodeDur time.Duration
	syncEmailSend  bool
	loginLimiter   *auth.LoginRateLimiter
	accountLimiter *auth.LoginRateLimiter
	pwdLimiter     *auth.LoginRateLimiter
	codeLimiter    *CodeRateLimiter
	now            func() time.Time
	logger         *slog.Logger
	dummyHash      string
	keyLocksMu     sync.Mutex
	keyLocks       map[string]*userKeyLockEntry

	mailMu      sync.Mutex
	mailClosed  bool
	mailCh      chan sendCodeMailTask
	mailWG      sync.WaitGroup
	mailPending atomic.Int64
}

type userKeyLockEntry struct {
	mu   sync.Mutex
	refs int
}

func (s *Service) lockKey(key string) func() {
	s.keyLocksMu.Lock()
	if s.keyLocks == nil {
		s.keyLocks = make(map[string]*userKeyLockEntry)
	}
	entry, ok := s.keyLocks[key]
	if !ok {
		entry = &userKeyLockEntry{}
		s.keyLocks[key] = entry
	}
	entry.refs++
	s.keyLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.keyLocksMu.Lock()
		entry.refs--
		if entry.refs <= 0 {
			delete(s.keyLocks, key)
		}
		s.keyLocksMu.Unlock()
	}
}

// 编译期接口契约检查。
var _ domain.UserService = (*Service)(nil)

// New 创建用户业务服务实例。
func New(opts Options) *Service {
	ttl := opts.SessionTTL
	if ttl <= 0 {
		ttl = defaultUserSessionTTL
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	loginLimiter := opts.LoginRateLimiter
	if loginLimiter == nil {
		loginLimiter = auth.NewLoginRateLimiter(auth.RateLimitOptions{
			Now:    nowFn,
			Logger: logger,
		})
	}
	accountLimiter := auth.NewLoginRateLimiter(auth.RateLimitOptions{
		Now:    nowFn,
		Logger: logger,
	})
	pwdLimiter := opts.PasswordRateLimiter
	if pwdLimiter == nil {
		pwdLimiter = auth.NewLoginRateLimiter(auth.RateLimitOptions{
			Now:    nowFn,
			Logger: logger,
		})
	}
	codeLimiter := opts.CodeRateLimiter
	if codeLimiter == nil {
		codeLimiter = NewCodeRateLimiter(CodeRateLimitOptions{
			Now:    nowFn,
			Logger: logger,
		})
	}
	minSendDur := opts.MinSendCodeDuration
	if minSendDur == 0 {
		minSendDur = defaultMinSendCodeDuration
	} else if minSendDur < 0 {
		minSendDur = 0
	}
	var codeHashKey []byte
	if k := strings.TrimSpace(opts.CodeHashKey); k != "" {
		codeHashKey = []byte(k)
	}

	// 预计算固定虚拟哈希，防止登录探测用户名/邮箱是否存在的时序侧信道。
	dummyHash, _ := auth.HashPassword("zblog-user-dummy-timing-guard")

	svc := &Service{
		store:          opts.Store,
		emailSender:    opts.EmailSender,
		stats:          opts.Stats,
		siteURL:        strings.TrimSpace(opts.SiteURL),
		sessionTTL:     ttl,
		codeHashKey:    codeHashKey,
		minSendCodeDur: minSendDur,
		syncEmailSend:  opts.SyncEmailSend,
		loginLimiter:   loginLimiter,
		accountLimiter: accountLimiter,
		pwdLimiter:     pwdLimiter,
		codeLimiter:    codeLimiter,
		now:            nowFn,
		logger:         logger,
		dummyHash:      dummyHash,
	}
	if !svc.syncEmailSend {
		svc.mailCh = make(chan sendCodeMailTask, 64)
		for range 2 {
			svc.mailWG.Add(1)
			go svc.mailWorker()
		}
	}
	return svc
}

func (s *Service) mailWorker() {
	defer s.mailWG.Done()
	for task := range s.mailCh {
		func(t sendCodeMailTask) {
			defer s.mailPending.Add(-1)
			sendCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := s.emailSender.SendEmail(sendCtx, t.email, t.subject, t.body); err != nil {
				s.codeLimiter.ReleaseEmail(t.email, t.reservedAt)
				_ = s.store.MarkEmailVerificationCodeUsed(context.Background(), t.codeID, t.createdAt)
				if s.logger != nil {
					s.logger.Warn("异步发送注册验证码邮件失败", "email", t.email, "err", err)
				}
			}
		}(task)
	}
}

// Shutdown 停止接收新的异步验证码发信任务并在预算内等待在途发信完成。
func (s *Service) Shutdown(ctx context.Context) error {
	if s == nil || s.syncEmailSend || s.mailCh == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mailMu.Lock()
	if !s.mailClosed {
		s.mailClosed = true
		close(s.mailCh)
	}
	s.mailMu.Unlock()

	done := make(chan struct{})
	go func() {
		s.mailWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WaitPendingEmails 等待当前所有已入队的异步验证码邮件处理完毕（主要供单元测试使用）。
func (s *Service) WaitPendingEmails(ctx context.Context) error {
	if s == nil || s.syncEmailSend {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for s.mailPending.Load() > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return nil
}

// AuthStatus 返回前台用户当前登录态、注册开放状态与 SMTP 可用状态。
func (s *Service) AuthStatus(ctx context.Context, rawToken string) (*domain.AuthStatusResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, errors.New("用户服务未配置 Store")
	}

	siteCfg, err := s.loadSiteConfig(ctx)
	if err != nil {
		return nil, err
	}

	smtpConfigured := false
	if s.emailSender != nil {
		hasSMTP, sErr := s.emailSender.HasActiveSMTP(ctx)
		if sErr != nil {
			s.logger.Warn("检测 SMTP 邮件渠道状态失败", "err", sErr)
		} else {
			smtpConfigured = hasSMTP
		}
	}

	res := &domain.AuthStatusResult{
		Authenticated:       false,
		User:                nil,
		RegistrationEnabled: siteCfg.UserRegistrationEnabled,
		SMTPConfigured:      smtpConfigured,
	}

	if strings.TrimSpace(rawToken) != "" {
		pubUser, authErr := s.Authenticate(ctx, rawToken)
		if authErr == nil && pubUser != nil {
			res.Authenticated = true
			res.User = pubUser
			unread, uErr := s.store.CountUserUnreadNotifications(ctx, pubUser.ID)
			if uErr != nil && s.logger != nil {
				s.logger.Warn("统计用户未读消息数失败", "user_id", pubUser.ID, "err", uErr)
			} else {
				res.UnreadNotifications = unread
			}
		} else if authErr != nil && !errors.Is(authErr, domain.ErrUnauthorized) && !errors.Is(authErr, domain.ErrForbidden) {
			return nil, authErr
		}
	}

	return res, nil
}

// SendRegisterCode 校验站点注册配置与 SMTP 状态，生成 6 位随机数字验证码并发送至用户邮箱。
func (s *Service) SendRegisterCode(ctx context.Context, input domain.UserSendCodeInput) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return 0, errors.New("用户服务未配置 Store")
	}

	siteCfg, err := s.loadSiteConfig(ctx)
	if err != nil {
		return 0, err
	}
	if !siteCfg.UserRegistrationEnabled {
		return 0, domain.ErrRegistrationClosed
	}

	email := strings.ToLower(strings.TrimSpace(input.Email))
	if err := domain.ValidateUserEmail(email); err != nil {
		return 0, err
	}

	if s.emailSender == nil {
		return 0, domain.ErrSMTPNotConfigured
	}
	hasSMTP, err := s.emailSender.HasActiveSMTP(ctx)
	if err != nil {
		return 0, fmt.Errorf("检查 SMTP 邮件渠道失败: %w", err)
	}
	if !hasSMTP {
		return 0, domain.ErrSMTPNotConfigured
	}

	// 先占位消耗冷却与 IP 限流配额，防止未认证调用方借助并发绕过限流并探测邮箱是否已注册。
	reservedAt, err := s.codeLimiter.Reserve(email, input.ClientIP)
	if err != nil {
		return 0, err
	}

	// 无论邮箱是否已注册都保持一致的最小响应时间窗口，消除本地查询与网络发信的毫秒级时序差。
	startedAt := time.Now()
	defer s.waitSendCodeTimingFloor(ctx, startedAt)

	// 若邮箱已注册则保持相同的冷却响应口径（不发送邮件、不释放配额、不泄露邮箱存在性）。
	if _, err := s.store.GetUserByEmail(ctx, email); err == nil {
		return s.codeLimiter.CooldownSeconds(), nil
	} else if !errors.Is(err, domain.ErrNotFound) {
		s.codeLimiter.ReleaseEmail(email, reservedAt)
		return 0, fmt.Errorf("检查邮箱注册状态失败: %w", err)
	}

	rawCode, err := generateNumericCode(6)
	if err != nil {
		s.codeLimiter.ReleaseEmail(email, reservedAt)
		return 0, fmt.Errorf("生成邮箱验证码失败: %w", err)
	}

	now := s.now().UTC()
	codeRec := &domain.EmailVerificationCode{
		Email:     email,
		Purpose:   verificationPurposeRegister,
		CodeHash:  s.hashVerificationCode(email, verificationPurposeRegister, rawCode),
		Attempts:  0,
		ExpiresAt: now.Add(verificationCodeTTL),
		IPAddr:    strings.TrimSpace(input.ClientIP),
		CreatedAt: now,
	}
	if err := s.store.CreateEmailVerificationCode(ctx, codeRec); err != nil {
		s.codeLimiter.ReleaseEmail(email, reservedAt)
		return 0, fmt.Errorf("保存邮箱验证码失败: %w", err)
	}

	siteTitle := strings.TrimSpace(siteCfg.SiteTitle)
	if siteTitle == "" {
		siteTitle = "zBlog"
	}
	subject := fmt.Sprintf("[%s] 邮箱注册验证码", siteTitle)
	body := fmt.Sprintf(
		"您好，\n\n您正在注册 %s 账号，本次邮箱验证码为：%s\n\n验证码有效期为 10 分钟，最多支持 5 次验证尝试，请勿泄露给他人。\n如果这不是您本人的操作，请忽略本邮件。",
		siteTitle,
		rawCode,
	)

	if s.syncEmailSend {
		if err := s.emailSender.SendEmail(ctx, email, subject, body); err != nil {
			s.codeLimiter.ReleaseEmail(email, reservedAt)
			// 投递失败时立即作废该条未成功送达的验证码记录。
			_ = s.store.MarkEmailVerificationCodeUsed(ctx, codeRec.ID, now)
			s.logger.Warn("发送注册验证码邮件失败", "email", email, "err", err)
			return 0, fmt.Errorf("发送验证码邮件失败: %w", err)
		}
		return s.codeLimiter.CooldownSeconds(), nil
	}

	task := sendCodeMailTask{
		email:      email,
		subject:    subject,
		body:       body,
		codeID:     codeRec.ID,
		reservedAt: reservedAt,
		createdAt:  now,
	}
	s.mailMu.Lock()
	enqueued := false
	if !s.mailClosed && s.mailCh != nil {
		select {
		case s.mailCh <- task:
			s.mailPending.Add(1)
			enqueued = true
		default:
		}
	}
	s.mailMu.Unlock()
	if !enqueued {
		s.codeLimiter.ReleaseEmail(email, reservedAt)
		_ = s.store.MarkEmailVerificationCodeUsed(ctx, codeRec.ID, now)
		return 0, errors.New("验证码发信队列繁忙，请稍后重试")
	}

	return s.codeLimiter.CooldownSeconds(), nil
}

// Register 校验邮箱验证码并完成注册建号，核销验证码后签发 256-bit 随机用户会话。
func (s *Service) Register(ctx context.Context, input domain.UserRegisterInput) (*domain.PublicUser, string, time.Time, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, "", time.Time{}, errors.New("用户服务未配置 Store")
	}

	siteCfg, err := s.loadSiteConfig(ctx)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	if !siteCfg.UserRegistrationEnabled {
		return nil, "", time.Time{}, domain.ErrRegistrationClosed
	}

	username := strings.TrimSpace(input.Username)
	if err := domain.ValidateUsername(username); err != nil {
		return nil, "", time.Time{}, err
	}
	email := strings.ToLower(strings.TrimSpace(input.Email))
	if err := domain.ValidateUserEmail(email); err != nil {
		return nil, "", time.Time{}, err
	}
	code := strings.TrimSpace(input.Code)
	if !isSixDigitCode(code) {
		return nil, "", time.Time{}, domain.NewValidationError("code", "验证码须为 6 位数字")
	}
	if err := domain.ValidateUserPassword(input.Password); err != nil {
		return nil, "", time.Time{}, err
	}
	nickname := strings.TrimSpace(input.Nickname)
	if nickname == "" {
		nickname = username
	}
	if err := domain.ValidateUserNickname(nickname); err != nil {
		return nil, "", time.Time{}, err
	}

	now := s.now().UTC()
	unlockEmail := s.lockKey("code:" + email)
	latest, err := s.store.GetLatestEmailVerificationCode(ctx, email, verificationPurposeRegister)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			// 执行虚拟 HMAC 对齐时序，且所有验证码校验失败均返回完全一致文案以防枚举已注册邮箱。
			_ = s.hashVerificationCode(email, verificationPurposeRegister, code)
			unlockEmail()
			return nil, "", time.Time{}, domain.NewValidationError("code", invalidVerificationCodeMsg)
		}
		unlockEmail()
		return nil, "", time.Time{}, fmt.Errorf("查询邮箱验证码失败: %w", err)
	}
	if latest.UsedAt != nil || latest.Attempts >= maxVerificationAttempts || !latest.ExpiresAt.After(now) {
		_ = s.hashVerificationCode(email, verificationPurposeRegister, code)
		unlockEmail()
		return nil, "", time.Time{}, domain.NewValidationError("code", invalidVerificationCodeMsg)
	}

	expectedHash := s.hashVerificationCode(email, verificationPurposeRegister, code)
	if subtle.ConstantTimeCompare([]byte(expectedHash), []byte(latest.CodeHash)) != 1 {
		if incErr := s.store.IncrementEmailVerificationCodeAttempts(ctx, latest.ID); incErr != nil {
			s.logger.Warn("累加验证码失败次数异常", "code_id", latest.ID, "err", incErr)
		}
		unlockEmail()
		return nil, "", time.Time{}, domain.NewValidationError("code", invalidVerificationCodeMsg)
	}
	unlockEmail()

	// 验证码通过后先检查用户名与邮箱冲突，避免浪费 Argon2id 哈希开销与误烧验证码。
	if _, err := s.store.GetUserByUsername(ctx, username); err == nil {
		return nil, "", time.Time{}, fmt.Errorf("%w: 用户名已被占用", domain.ErrConflict)
	} else if !errors.Is(err, domain.ErrNotFound) {
		return nil, "", time.Time{}, fmt.Errorf("校验用户名唯一性失败: %w", err)
	}
	if _, err := s.store.GetUserByEmail(ctx, email); err == nil {
		return nil, "", time.Time{}, fmt.Errorf("%w: 该邮箱已被注册", domain.ErrConflict)
	} else if !errors.Is(err, domain.ErrNotFound) {
		return nil, "", time.Time{}, fmt.Errorf("校验邮箱唯一性失败: %w", err)
	}

	pwdHash, err := auth.HashPasswordContext(ctx, input.Password)
	if err != nil {
		return nil, "", time.Time{}, fmt.Errorf("加密用户密码失败: %w", err)
	}

	rawToken, err := auth.GenerateSessionToken()
	if err != nil {
		return nil, "", time.Time{}, fmt.Errorf("生成用户会话令牌失败: %w", err)
	}
	expiresAt := now.Add(s.sessionTTL)

	u := &domain.User{
		Username:     username,
		Email:        email,
		Nickname:     nickname,
		PasswordHash: pwdHash,
		Status:       domain.UserStatusActive,
		LastLoginAt:  &now,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	sess := &domain.UserSession{
		TokenHash: auth.HashSessionToken(rawToken),
		UserAgent: truncateUserAgent(input.UserAgent),
		IPAddr:    strings.TrimSpace(input.ClientIP),
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}

	if err := s.store.RegisterUserWithVerificationCode(ctx, latest.ID, now, u, sess); err != nil {
		return nil, "", time.Time{}, err
	}

	pub := u.Public()
	return &pub, rawToken, expiresAt, nil
}

// Login 校验用户名/邮箱与密码（含防枚举虚拟哈希与 RealIP 限流），签发用户会话。
func (s *Service) Login(ctx context.Context, input domain.UserLoginInput) (*domain.PublicUser, string, time.Time, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, "", time.Time{}, errors.New("用户服务未配置 Store")
	}
	unlockIP := s.lockKey("login:" + strings.TrimSpace(input.ClientIP))
	defer unlockIP()

	if err := s.loginLimiter.Check(input.ClientIP); err != nil {
		return nil, "", time.Time{}, err
	}

	account := strings.TrimSpace(input.Account)
	accountKey := ""
	if account != "" {
		accountKey = "acct:" + strings.ToLower(account)
		unlockAcct := s.lockKey("login-acct:" + accountKey)
		defer unlockAcct()
		if err := s.accountLimiter.Check(accountKey); err != nil {
			return nil, "", time.Time{}, err
		}
	}
	if account == "" || input.Password == "" {
		s.loginLimiter.RecordFailure(input.ClientIP)
		if accountKey != "" {
			s.accountLimiter.RecordFailure(accountKey)
		}
		return nil, "", time.Time{}, domain.ErrUnauthorized
	}

	var (
		u   *domain.User
		err error
	)
	if strings.Contains(account, "@") {
		u, err = s.store.GetUserByEmail(ctx, strings.ToLower(account))
	} else {
		u, err = s.store.GetUserByUsername(ctx, account)
	}
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			if _, vErr := auth.VerifyPasswordContext(ctx, input.Password, s.dummyHash); vErr != nil && (errors.Is(vErr, context.Canceled) || errors.Is(vErr, context.DeadlineExceeded)) {
				return nil, "", time.Time{}, vErr
			}
			s.loginLimiter.RecordFailure(input.ClientIP)
			s.accountLimiter.RecordFailure(accountKey)
			return nil, "", time.Time{}, domain.ErrUnauthorized
		}
		return nil, "", time.Time{}, fmt.Errorf("查询用户账号失败: %w", err)
	}

	ok, err := auth.VerifyPasswordContext(ctx, input.Password, u.PasswordHash)
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return nil, "", time.Time{}, err
	}
	if err != nil || !ok {
		s.loginLimiter.RecordFailure(input.ClientIP)
		s.accountLimiter.RecordFailure(accountKey)
		return nil, "", time.Time{}, domain.ErrUnauthorized
	}

	// 密码验证通过后再校验禁用状态，避免未认证探测账号状态。
	if u.Status == domain.UserStatusDisabled {
		return nil, "", time.Time{}, domain.ErrForbidden
	}

	s.loginLimiter.Clear(input.ClientIP)
	s.accountLimiter.Clear(accountKey)
	if uname := strings.ToLower(strings.TrimSpace(u.Username)); uname != "" {
		s.accountLimiter.Clear("acct:" + uname)
	}
	if uemail := strings.ToLower(strings.TrimSpace(u.Email)); uemail != "" {
		s.accountLimiter.Clear("acct:" + uemail)
	}

	rawToken, err := auth.GenerateSessionToken()
	if err != nil {
		return nil, "", time.Time{}, fmt.Errorf("生成用户会话令牌失败: %w", err)
	}
	now := s.now().UTC()
	expiresAt := now.Add(s.sessionTTL)

	sess := &domain.UserSession{
		TokenHash: auth.HashSessionToken(rawToken),
		UserID:    u.ID,
		UserAgent: truncateUserAgent(input.UserAgent),
		IPAddr:    strings.TrimSpace(input.ClientIP),
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}
	if err := s.store.CreateUserSession(ctx, sess); err != nil {
		return nil, "", time.Time{}, fmt.Errorf("保存用户会话失败: %w", err)
	}
	if err := s.store.UpdateUserLastLogin(ctx, u.ID, now); err != nil {
		s.logger.Warn("更新用户最近登录时间失败", "user_id", u.ID, "err", err)
	} else {
		u.LastLoginAt = &now
	}

	s.markUserAuthorFlag(ctx, u)
	pub := u.Public()
	return &pub, rawToken, expiresAt, nil
}

// Logout 注销指定原始用户会话令牌。
func (s *Service) Logout(ctx context.Context, rawToken string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return errors.New("用户服务未配置 Store")
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil
	}
	return s.store.DeleteUserSession(ctx, auth.HashSessionToken(rawToken))
}

// Authenticate 校验原始会话令牌并返回公开用户视图；若用户已被禁用，立即清理会话并返回 ErrForbidden。
func (s *Service) Authenticate(ctx context.Context, rawToken string) (*domain.PublicUser, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, errors.New("用户服务未配置 Store")
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, domain.ErrUnauthorized
	}

	tokenHash := auth.HashSessionToken(rawToken)
	sess, err := s.store.GetUserSessionByTokenHash(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrUnauthorized
		}
		return nil, fmt.Errorf("查询用户会话失败: %w", err)
	}

	if !sess.ExpiresAt.After(s.now().UTC()) {
		_ = s.store.DeleteUserSession(ctx, tokenHash)
		return nil, domain.ErrUnauthorized
	}

	u, err := s.store.GetUserByID(ctx, sess.UserID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			_ = s.store.DeleteUserSession(ctx, tokenHash)
			return nil, domain.ErrUnauthorized
		}
		return nil, fmt.Errorf("查询会话关联用户失败: %w", err)
	}

	if u.Status == domain.UserStatusDisabled {
		_ = s.store.DeleteAllUserSessions(ctx, u.ID)
		return nil, domain.ErrForbidden
	}

	s.markUserAuthorFlag(ctx, u)
	pub := u.Public()
	return &pub, nil
}

// UpdateProfile 校验并更新当前登录用户的个人资料（昵称、头像、个人网址、简介）。
func (s *Service) UpdateProfile(ctx context.Context, userID int64, input domain.UserProfileInput) (*domain.PublicUser, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return nil, domain.ErrUnauthorized
	}

	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrUnauthorized
		}
		return nil, err
	}
	if u.Status == domain.UserStatusDisabled {
		return nil, domain.ErrForbidden
	}

	clean := domain.UserProfileInput{
		Nickname: strings.TrimSpace(input.Nickname),
		Avatar:   strings.TrimSpace(input.Avatar),
		Website:  strings.TrimSpace(input.Website),
		Bio:      strings.TrimSpace(input.Bio),
	}
	if err := domain.ValidateUserNickname(clean.Nickname); err != nil {
		return nil, err
	}
	if err := domain.ValidateMediaOrHTTPURL("avatar", clean.Avatar); err != nil {
		return nil, err
	}
	if err := domain.ValidateHTTPURL("website", clean.Website); err != nil {
		return nil, err
	}
	if err := domain.ValidateUserBio(clean.Bio); err != nil {
		return nil, err
	}

	updated, err := s.store.UpdateUserProfile(ctx, userID, clean)
	if err != nil {
		return nil, err
	}
	s.markUserAuthorFlag(ctx, updated)
	pub := updated.Public()
	return &pub, nil
}

// ChangePassword 校验当前密码后更新密码哈希，吊销该用户全部既有会话并签发新会话。
func (s *Service) ChangePassword(ctx context.Context, userID int64, input domain.UserPasswordInput) (string, time.Time, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return "", time.Time{}, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return "", time.Time{}, domain.ErrUnauthorized
	}
	if input.CurrentPassword == "" {
		return "", time.Time{}, domain.NewValidationError("current_password", "请输入当前密码")
	}
	if err := domain.ValidateUserPassword(input.NewPassword); err != nil {
		return "", time.Time{}, err
	}

	rateKey := fmt.Sprintf("user-pwd:%d", userID)
	unlockPwd := s.lockKey(rateKey)
	defer unlockPwd()

	if err := s.pwdLimiter.Check(rateKey); err != nil {
		return "", time.Time{}, err
	}

	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return "", time.Time{}, domain.ErrUnauthorized
		}
		return "", time.Time{}, err
	}
	if u.Status == domain.UserStatusDisabled {
		return "", time.Time{}, domain.ErrForbidden
	}

	ok, err := auth.VerifyPasswordContext(ctx, input.CurrentPassword, u.PasswordHash)
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return "", time.Time{}, err
	}
	if err != nil || !ok {
		s.pwdLimiter.RecordFailure(rateKey)
		return "", time.Time{}, domain.NewValidationError("current_password", "当前密码不正确")
	}
	s.pwdLimiter.Clear(rateKey)

	newHash, err := auth.HashPasswordContext(ctx, input.NewPassword)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("加密新密码失败: %w", err)
	}
	if err := s.store.UpdateUserPassword(ctx, userID, newHash); err != nil {
		return "", time.Time{}, err
	}

	rawToken, err := auth.GenerateSessionToken()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("签发新用户会话失败: %w", err)
	}
	now := s.now().UTC()
	expiresAt := now.Add(s.sessionTTL)
	sess := &domain.UserSession{
		TokenHash: auth.HashSessionToken(rawToken),
		UserID:    userID,
		UserAgent: truncateUserAgent(input.UserAgent),
		IPAddr:    strings.TrimSpace(input.ClientIP),
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}
	if err := s.store.CreateUserSession(ctx, sess); err != nil {
		return "", time.Time{}, fmt.Errorf("保存新用户会话失败: %w", err)
	}
	return rawToken, expiresAt, nil
}

// TogglePostLike 切换已登录用户对已发布文章的点赞状态，并合并实时阅读量返回最新计数。
func (s *Service) TogglePostLike(ctx context.Context, userID, postID int64) (domain.PostCounts, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return domain.PostCounts{}, false, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return domain.PostCounts{}, false, domain.ErrUnauthorized
	}
	if postID <= 0 {
		return domain.PostCounts{}, false, domain.NewValidationError("post_id", "文章 ID 必须为正整数")
	}

	counts, liked, err := s.store.TogglePostLike(ctx, userID, postID)
	if err != nil {
		return domain.PostCounts{}, false, err
	}

	if s.stats != nil {
		if merged, gErr := s.stats.GetCounts(ctx, []int64{postID}); gErr == nil {
			if c, ok := merged[postID]; ok {
				counts = c
			}
		}
	}
	return counts, liked, nil
}

// ListUserLikedPostIDs 查询指定用户在给定文章 ID 列表中已点赞的文章 ID 切片。
func (s *Service) ListUserLikedPostIDs(ctx context.Context, userID int64, postIDs []int64) ([]int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 || len(postIDs) == 0 {
		return []int64{}, nil
	}
	return s.store.ListUserLikedPostIDs(ctx, userID, postIDs)
}

// ListUsers 按条件分页查询注册用户列表并返回全局用户状态统计（供管理后台使用）。
func (s *Service) ListUsers(ctx context.Context, filter domain.UserFilter) (*domain.PagedResult[domain.User], domain.UserStats, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, domain.UserStats{}, errors.New("用户服务未配置 Store")
	}
	paged, err := s.store.ListUsers(ctx, filter)
	if err != nil {
		return nil, domain.UserStats{}, err
	}
	if authorID := s.getAuthorUserID(ctx); authorID > 0 && paged != nil {
		for i := range paged.Items {
			if paged.Items[i].ID == authorID {
				paged.Items[i].IsAuthor = true
			}
		}
	}
	stats, err := s.store.CountUsersByStatus(ctx)
	if err != nil {
		return nil, domain.UserStats{}, err
	}
	return paged, stats, nil
}

// UpdateUserStatus 更新用户启用或禁用状态，禁用时清空其活跃会话并返回最新统计（供管理后台使用）。
func (s *Service) UpdateUserStatus(ctx context.Context, id int64, status domain.UserStatus) (*domain.User, domain.UserStats, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, domain.UserStats{}, errors.New("用户服务未配置 Store")
	}
	if id <= 0 {
		return nil, domain.UserStats{}, domain.NewValidationError("id", "无效的用户 ID")
	}
	if err := domain.ValidateUserStatus(status); err != nil {
		return nil, domain.UserStats{}, err
	}
	u, err := s.store.UpdateUserStatus(ctx, id, status)
	if err != nil {
		return nil, domain.UserStats{}, err
	}
	s.markUserAuthorFlag(ctx, u)
	stats, err := s.store.CountUsersByStatus(ctx)
	if err != nil {
		return nil, domain.UserStats{}, err
	}
	return u, stats, nil
}

// DeleteUser 删除指定用户、回减其点赞文章的点赞数并返回最新用户统计（供管理后台使用）。
func (s *Service) DeleteUser(ctx context.Context, id int64) (domain.UserStats, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return domain.UserStats{}, errors.New("用户服务未配置 Store")
	}
	if id <= 0 {
		return domain.UserStats{}, domain.NewValidationError("id", "无效的用户 ID")
	}
	wasAuthor := s.getAuthorUserID(ctx) == id
	if err := s.store.DeleteUser(ctx, id); err != nil {
		return domain.UserStats{}, err
	}
	if wasAuthor {
		// 删除博主前台账号后保留自动初始化完成标记，避免服务重启时被再次自动复活。
		_ = s.store.SetSettings(ctx, map[string]string{
			domain.SettingAuthorUserAutoSeeded: "1",
		})
	}
	return s.store.CountUsersByStatus(ctx)
}

// GetAuthorUser 返回当前已绑定的博主前台账号（若尚未创建或绑定用户已删除，返回 nil, nil）。
func (s *Service) GetAuthorUser(ctx context.Context) (*domain.User, error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return nil, errors.New("用户服务未配置 Store")
	}
	authorID := s.getAuthorUserID(ctx)
	if authorID <= 0 {
		return nil, nil
	}
	u, err := s.store.GetUserByID(ctx, authorID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	u.IsAuthor = true
	return u, nil
}

// EnsureAuthorUserFromAdmin 在尚未初始化过博主前台账号时，按管理员用户名与站点博主资料自动创建并绑定；
// 密码使用独立的随机高强度密钥单独哈希，严禁复用后台管理员密码哈希，确保前后台凭据隔离。
func (s *Service) EnsureAuthorUserFromAdmin(ctx context.Context, adminUsername string) (*domain.User, error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return nil, errors.New("用户服务未配置 Store")
	}
	existing, err := s.GetAuthorUser(ctx)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		_ = s.store.SetSettings(ctx, map[string]string{
			domain.SettingAuthorUserAutoSeeded: "1",
		})
		return existing, nil
	}

	var randomSecret [32]byte
	if _, err := rand.Read(randomSecret[:]); err != nil {
		return nil, fmt.Errorf("生成博主前台独立密钥失败: %w", err)
	}
	isolatedHash, err := auth.HashPasswordContext(ctx, hex.EncodeToString(randomSecret[:]))
	if err != nil {
		return nil, fmt.Errorf("哈希博主前台独立密码失败: %w", err)
	}

	username := strings.TrimSpace(adminUsername)
	if err := domain.ValidateAuthorUsername(username); err != nil {
		username = "author"
	}

	// 若同名用户已存在于 users 表，则尊重现有普通用户，绝不劫持或覆盖。
	if _, lookupErr := s.store.GetUserByUsername(ctx, username); lookupErr == nil {
		s.logger.Warn("自动初始化博主前台账号跳过：同名用户已存在", "username", username)
		_ = s.store.SetSettings(ctx, map[string]string{
			domain.SettingAuthorUserAutoSeeded: "1",
		})
		return nil, nil
	} else if !errors.Is(lookupErr, domain.ErrNotFound) {
		return nil, lookupErr
	}

	siteCfg, _ := s.loadSiteConfig(ctx)
	nickname := sanitizeSingleLineRunes(siteCfg.AuthorName, 32)
	if nickname == "" {
		nickname = username
	}
	avatar := strings.TrimSpace(siteCfg.AuthorAvatar)
	if err := domain.ValidateMediaOrHTTPURL("avatar", avatar); err != nil {
		avatar = ""
	}
	website := ""
	if trimmedSiteURL := strings.TrimSpace(s.siteURL); domain.ValidateHTTPURL("website", trimmedSiteURL) == nil {
		website = trimmedSiteURL
	}
	bio := sanitizeRunes(siteCfg.AuthorBio, 160)
	email := s.resolveAvailableAuthorEmail(ctx, username)

	now := s.now().UTC()
	u := &domain.User{
		Username:     username,
		Email:        email,
		Nickname:     nickname,
		Avatar:       avatar,
		Website:      website,
		Bio:          bio,
		PasswordHash: isolatedHash,
		Status:       domain.UserStatusActive,
		IsAuthor:     true,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.store.CreateUser(ctx, u); err != nil {
		return nil, err
	}
	if err := s.store.SetSettings(ctx, map[string]string{
		domain.SettingAuthorUserID:         strconv.FormatInt(u.ID, 10),
		domain.SettingAuthorUserAutoSeeded: "1",
	}); err != nil {
		return nil, fmt.Errorf("写入博主前台账号绑定设置失败: %w", err)
	}
	created, err := s.store.GetUserByID(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	created.IsAuthor = true
	return created, nil
}

// RevokeAuthorSessions 在管理后台修改管理员密码等安全事件发生时，仅吊销博主前台既有会话而不复制管理员密码。
func (s *Service) RevokeAuthorSessions(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return errors.New("用户服务未配置 Store")
	}
	authorUser, err := s.GetAuthorUser(ctx)
	if err != nil || authorUser == nil {
		return err
	}
	return s.store.DeleteAllUserSessions(ctx, authorUser.ID)
}

// ResetUserPassword 允许管理员在后台为指定前台用户（含博主前台账号）单独设置新密码并吊销其全部既有会话。
func (s *Service) ResetUserPassword(ctx context.Context, userID int64, newPassword string) error {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return domain.NewValidationError("id", "无效的用户 ID")
	}
	if err := domain.ValidateUserPassword(newPassword); err != nil {
		return err
	}
	if _, err := s.store.GetUserByID(ctx, userID); err != nil {
		return err
	}
	newHash, err := auth.HashPasswordContext(ctx, newPassword)
	if err != nil {
		return fmt.Errorf("加密新密码失败: %w", err)
	}
	return s.store.UpdateUserPassword(ctx, userID, newHash)
}

// SyncAuthorFromSiteSettings 在管理后台保存站点设置后，将博主昵称、头像、主页与简介全量同步至博主前台账号。
func (s *Service) SyncAuthorFromSiteSettings(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return errors.New("用户服务未配置 Store")
	}
	authorUser, err := s.GetAuthorUser(ctx)
	if err != nil || authorUser == nil {
		return err
	}
	siteCfg, err := s.loadSiteConfig(ctx)
	if err != nil {
		return err
	}
	nickname := sanitizeSingleLineRunes(siteCfg.AuthorName, 32)
	if nickname == "" {
		nickname = authorUser.Username
	}
	avatar := strings.TrimSpace(siteCfg.AuthorAvatar)
	if err := domain.ValidateMediaOrHTTPURL("avatar", avatar); err != nil {
		avatar = ""
	}
	website := ""
	if trimmedSiteURL := strings.TrimSpace(s.siteURL); domain.ValidateHTTPURL("website", trimmedSiteURL) == nil {
		website = trimmedSiteURL
	}
	bio := sanitizeRunes(siteCfg.AuthorBio, 160)

	if nickname == authorUser.Nickname &&
		avatar == authorUser.Avatar &&
		website == authorUser.Website &&
		bio == authorUser.Bio {
		return nil
	}

	_, err = s.store.UpdateUserProfile(ctx, authorUser.ID, domain.UserProfileInput{
		Nickname: nickname,
		Avatar:   avatar,
		Website:  website,
		Bio:      bio,
	})
	return err
}

func (s *Service) resolveAvailableAuthorEmail(ctx context.Context, username string) string {
	baseLocal, host := splitDefaultAuthorEmail(username, s.siteURL)
	candidates := []string{
		baseLocal + "@" + host,
		baseLocal + ".author@" + host,
	}
	for i := 1; i <= 20; i++ {
		candidates = append(candidates, fmt.Sprintf("%s.author%d@%s", baseLocal, i, host))
	}
	for _, addr := range candidates {
		if domain.ValidateUserEmail(addr) != nil {
			continue
		}
		if _, err := s.store.GetUserByEmail(ctx, addr); errors.Is(err, domain.ErrNotFound) {
			return addr
		}
	}
	return baseLocal + "@" + host
}

func splitDefaultAuthorEmail(username, siteURL string) (string, string) {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(username)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
	}
	local := strings.Trim(b.String(), ".")
	if local == "" {
		local = "author"
	}
	if len(local) > 48 {
		local = strings.TrimRight(local[:48], ".")
		if local == "" {
			local = "author"
		}
	}

	host := "zblog.local"
	if rawURL := strings.TrimSpace(siteURL); rawURL != "" {
		if parsed, err := url.Parse(rawURL); err == nil {
			h := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
			if h != "" {
				if _, ipErr := netip.ParseAddr(h); ipErr != nil && strings.Contains(h, ".") && !strings.Contains(h, "..") {
					if domain.ValidateUserEmail(local+"@"+h) == nil {
						host = h
					}
				}
			}
		}
	}
	return local, host
}

func sanitizeSingleLineRunes(raw string, maxRunes int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsControl(r) {
			return -1
		}
		return r
	}, raw)
	cleaned = strings.TrimSpace(cleaned)
	if maxRunes > 0 && utf8.RuneCountInString(cleaned) > maxRunes {
		cleaned = strings.TrimSpace(string([]rune(cleaned)[:maxRunes]))
	}
	return cleaned
}

func sanitizeRunes(raw string, maxRunes int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') {
			return -1
		}
		return r
	}, raw)
	cleaned = strings.TrimSpace(cleaned)
	if maxRunes > 0 && utf8.RuneCountInString(cleaned) > maxRunes {
		cleaned = strings.TrimSpace(string([]rune(cleaned)[:maxRunes]))
	}
	return cleaned
}

func (s *Service) getAuthorUserID(ctx context.Context) int64 {
	if s.store == nil {
		return 0
	}
	raw, err := s.store.GetSetting(ctx, domain.SettingAuthorUserID)
	if err != nil || strings.TrimSpace(raw) == "" {
		return 0
	}
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func (s *Service) markUserAuthorFlag(ctx context.Context, u *domain.User) {
	if u == nil {
		return
	}
	if authorID := s.getAuthorUserID(ctx); authorID > 0 && u.ID == authorID {
		u.IsAuthor = true
	}
}

// GetAccountSummary 返回当前登录用户的消息、评论与点赞计数概览。
func (s *Service) GetAccountSummary(ctx context.Context, userID int64) (domain.UserAccountSummary, error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return domain.UserAccountSummary{}, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return domain.UserAccountSummary{}, domain.ErrUnauthorized
	}
	return s.store.GetUserAccountSummary(ctx, userID)
}

// ListNotifications 分页查询当前登录用户的站内消息列表，并返回最新未读计数。
func (s *Service) ListNotifications(ctx context.Context, filter domain.UserNotificationFilter) (*domain.PagedResult[domain.UserNotification], int, error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return nil, 0, errors.New("用户服务未配置 Store")
	}
	if filter.UserID <= 0 {
		return nil, 0, domain.ErrUnauthorized
	}
	return s.store.ListUserNotifications(ctx, filter)
}

// MarkNotificationRead 将指定站内消息标记为已读并返回最新未读计数。
func (s *Service) MarkNotificationRead(ctx context.Context, userID, id int64) (int, error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return 0, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return 0, domain.ErrUnauthorized
	}
	if id <= 0 {
		return 0, domain.ErrNotFound
	}
	return s.store.MarkUserNotificationRead(ctx, userID, id)
}

// MarkAllNotificationsRead 将用户全部未读站内消息标为已读并返回更新条数。
func (s *Service) MarkAllNotificationsRead(ctx context.Context, userID int64) (int64, error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return 0, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return 0, domain.ErrUnauthorized
	}
	return s.store.MarkAllUserNotificationsRead(ctx, userID)
}

// DeleteNotification 删除用户本人名下的单条站内消息并返回最新未读计数。
func (s *Service) DeleteNotification(ctx context.Context, userID, id int64) (int, error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return 0, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return 0, domain.ErrUnauthorized
	}
	if id <= 0 {
		return 0, domain.ErrNotFound
	}
	return s.store.DeleteUserNotification(ctx, userID, id)
}

// ListUserComments 分页查询当前登录用户的全部历史评论记录。
func (s *Service) ListUserComments(ctx context.Context, filter domain.UserCommentFilter) (*domain.PagedResult[domain.UserCommentRecord], error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return nil, errors.New("用户服务未配置 Store")
	}
	if filter.UserID <= 0 {
		return nil, domain.ErrUnauthorized
	}
	if filter.Status != "" {
		if err := domain.ValidateCommentStatus(filter.Status); err != nil {
			return nil, err
		}
	}
	return s.store.ListUserComments(ctx, filter)
}

// DeleteOwnComment 删除用户本人发表的评论及其楼内后代子回复。
func (s *Service) DeleteOwnComment(ctx context.Context, userID, commentID int64) (int64, error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return 0, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return 0, domain.ErrUnauthorized
	}
	if commentID <= 0 {
		return 0, domain.ErrNotFound
	}
	return s.store.DeleteUserOwnComment(ctx, userID, commentID)
}

// ListLikedPosts 分页查询当前登录用户点赞过的已发布文章，并合并内存实时阅读与点赞数。
func (s *Service) ListLikedPosts(ctx context.Context, userID int64, page, pageSize int) (*domain.PagedResult[domain.UserLikedPostRecord], error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return nil, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return nil, domain.ErrUnauthorized
	}
	paged, err := s.store.ListUserLikedPosts(ctx, userID, page, pageSize)
	if err != nil {
		return nil, err
	}
	if s.stats != nil && len(paged.Items) > 0 {
		ids := make([]int64, 0, len(paged.Items))
		for _, item := range paged.Items {
			ids = append(ids, item.PostID)
		}
		if merged, gErr := s.stats.GetCounts(ctx, ids); gErr == nil {
			for i := range paged.Items {
				if c, ok := merged[paged.Items[i].PostID]; ok {
					paged.Items[i].Views = c.Views
					paged.Items[i].Likes = c.Likes
				}
			}
		}
	}
	return paged, nil
}

// UnlikePost 幂等取消指定文章的点赞并合并实时阅读计数返回。
func (s *Service) UnlikePost(ctx context.Context, userID, postID int64) (domain.PostCounts, bool, error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return domain.PostCounts{}, false, errors.New("用户服务未配置 Store")
	}
	if userID <= 0 {
		return domain.PostCounts{}, false, domain.ErrUnauthorized
	}
	if postID <= 0 {
		return domain.PostCounts{}, false, domain.NewValidationError("post_id", "文章 ID 必须为正整数")
	}
	counts, removed, err := s.store.UnlikePost(ctx, userID, postID)
	if err != nil {
		return domain.PostCounts{}, false, err
	}
	if s.stats != nil {
		if merged, gErr := s.stats.GetCounts(ctx, []int64{postID}); gErr == nil {
			if c, ok := merged[postID]; ok {
				counts = c
			}
		}
	}
	return counts, removed, nil
}

// SendAdminNotification 由管理员向指定单个用户或全部正常用户发送站内系统通知。
func (s *Service) SendAdminNotification(ctx context.Context, input domain.AdminSendNotificationInput) (domain.AdminSendNotificationResult, error) {
	ctx = normalizeCtx(ctx)
	if s.store == nil {
		return domain.AdminSendNotificationResult{}, errors.New("用户服务未配置 Store")
	}

	scope := strings.ToLower(strings.TrimSpace(input.Scope))
	if scope != "user" && scope != "all" {
		return domain.AdminSendNotificationResult{}, domain.NewValidationError("scope", "发送范围仅支持 user 或 all")
	}

	title := strings.TrimSpace(input.Title)
	if title == "" {
		return domain.AdminSendNotificationResult{}, domain.NewValidationError("title", "通知标题不能为空")
	}
	if utf8.RuneCountInString(title) > 80 {
		return domain.AdminSendNotificationResult{}, domain.NewValidationError("title", "通知标题不能超过 80 个字符")
	}

	content := strings.TrimSpace(input.Content)
	if content == "" {
		return domain.AdminSendNotificationResult{}, domain.NewValidationError("content", "通知内容不能为空")
	}
	if utf8.RuneCountInString(content) > 500 {
		return domain.AdminSendNotificationResult{}, domain.NewValidationError("content", "通知内容不能超过 500 个字符")
	}

	linkURL := strings.TrimSpace(input.LinkURL)
	if err := domain.ValidateNotificationLinkURL("link_url", linkURL); err != nil {
		return domain.AdminSendNotificationResult{}, err
	}

	now := s.now().UTC()
	if scope == "user" {
		if input.UserID <= 0 {
			return domain.AdminSendNotificationResult{}, domain.NewValidationError("user_id", "请指定接收通知的用户 ID")
		}
		if _, err := s.store.GetUserByID(ctx, input.UserID); err != nil {
			return domain.AdminSendNotificationResult{}, err
		}
		rec := &domain.UserNotification{
			UserID:    input.UserID,
			Type:      domain.UserNotifySystem,
			Title:     title,
			Content:   content,
			LinkURL:   linkURL,
			ActorName: "系统通知",
			CreatedAt: now,
		}
		if err := s.store.CreateUserNotification(ctx, rec); err != nil {
			return domain.AdminSendNotificationResult{}, err
		}
		return domain.AdminSendNotificationResult{RecipientCount: 1}, nil
	}

	count, err := s.store.BroadcastUserNotification(ctx, domain.UserNotification{
		Type:      domain.UserNotifySystem,
		Title:     title,
		Content:   content,
		LinkURL:   linkURL,
		ActorName: "全站公告",
		CreatedAt: now,
	})
	if err != nil {
		return domain.AdminSendNotificationResult{}, err
	}
	return domain.AdminSendNotificationResult{RecipientCount: count}, nil
}

func normalizeCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (s *Service) loadSiteConfig(ctx context.Context) (domain.SiteConfig, error) {
	kv, err := s.store.GetSettings(ctx)
	if err != nil {
		return domain.SiteConfig{}, fmt.Errorf("读取站点配置失败: %w", err)
	}
	return domain.ParseSiteConfig(kv, s.siteURL), nil
}

func generateNumericCode(digits int) (string, error) {
	if digits <= 0 {
		digits = 6
	}
	maxVal := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil)
	n, err := rand.Int(rand.Reader, maxVal)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", digits, n.Int64()), nil
}

func (s *Service) hashVerificationCode(email, purpose, code string) string {
	payload := strings.ToLower(strings.TrimSpace(email)) + "|" + strings.TrimSpace(purpose) + "|" + strings.TrimSpace(code)
	if len(s.codeHashKey) > 0 {
		mac := hmac.New(sha256.New, s.codeHashKey)
		_, _ = mac.Write([]byte(payload))
		return hex.EncodeToString(mac.Sum(nil))
	}
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

func (s *Service) waitSendCodeTimingFloor(ctx context.Context, startedAt time.Time) {
	if s.minSendCodeDur <= 0 {
		return
	}
	target := s.minSendCodeDur
	if n, err := rand.Int(rand.Reader, big.NewInt(sendCodeTimingJitterMS)); err == nil {
		target += time.Duration(n.Int64()) * time.Millisecond
	}
	remain := target - time.Since(startedAt)
	if remain <= 0 {
		return
	}
	timer := time.NewTimer(remain)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func isSixDigitCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

func truncateUserAgent(ua string) string {
	return domain.TruncateUTF8(strings.TrimSpace(ua), maxUserAgentLength)
}
