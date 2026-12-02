package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"zblog/internal/domain"
)

const (
	defaultSessionTTL   = 7 * 24 * time.Hour
	sessionTokenBytes   = 32 // 256-bit 随机令牌
	maxUserAgentLengths = 256
)

// Store 抽象认证管理器所需的最小持久化接口（由 domain.Store 满足）。
type Store interface {
	GetAdminByUsername(ctx context.Context, username string) (*domain.AdminUser, error)
	GetAdminByID(ctx context.Context, id int64) (*domain.AdminUser, error)
	CreateSession(ctx context.Context, s *domain.Session) error
	GetSessionByTokenHash(ctx context.Context, tokenHash string) (*domain.Session, error)
	DeleteSession(ctx context.Context, tokenHash string) error
	CleanExpiredSessions(ctx context.Context) (int64, error)
}

// Options 配置单管理员认证、会话与限流管理器。
type Options struct {
	Store       Store
	SessionTTL  time.Duration
	RateLimiter *LoginRateLimiter
	Now         func() time.Time
	Logger      *slog.Logger
}

// Manager 实现 domain.AuthManager 接口，封装 Argon2id 密码校验、256-bit 会话与 RealIP 防爆破。
type Manager struct {
	store       Store
	sessionTTL  time.Duration
	rateLimiter *LoginRateLimiter
	now         func() time.Time
	logger      *slog.Logger
	dummyHash   string
	ipLocksMu   sync.Mutex
	ipLocks     map[string]*keyLockEntry
}

type keyLockEntry struct {
	mu   sync.Mutex
	refs int
}

func (m *Manager) lockIP(clientIP string) func() {
	key := strings.TrimSpace(clientIP)
	m.ipLocksMu.Lock()
	if m.ipLocks == nil {
		m.ipLocks = make(map[string]*keyLockEntry)
	}
	entry, ok := m.ipLocks[key]
	if !ok {
		entry = &keyLockEntry{}
		m.ipLocks[key] = entry
	}
	entry.refs++
	m.ipLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		m.ipLocksMu.Lock()
		entry.refs--
		if entry.refs <= 0 {
			delete(m.ipLocks, key)
		}
		m.ipLocksMu.Unlock()
	}
}

// 编译期接口契约检查。
var _ domain.AuthManager = (*Manager)(nil)

// NewManager 创建认证管理器实例。
func NewManager(opts Options) *Manager {
	ttl := opts.SessionTTL
	if ttl <= 0 {
		ttl = defaultSessionTTL
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	rl := opts.RateLimiter
	if rl == nil {
		rl = NewLoginRateLimiter(RateLimitOptions{
			Now:    nowFn,
			Logger: logger,
		})
	}

	// 预计算固定格式的虚拟哈希，用于在用户名不存在时拉平校验耗时，防止账号探测时序侧信道。
	dummyHash, _ := HashPassword("zblog-dummy-timing-guard")

	return &Manager{
		store:       opts.Store,
		sessionTTL:  ttl,
		rateLimiter: rl,
		now:         nowFn,
		logger:      logger,
		dummyHash:   dummyHash,
	}
}

// HashPassword 实现 domain.AuthManager.HashPassword。
func (m *Manager) HashPassword(password string) (string, error) {
	return HashPassword(password)
}

// VerifyPassword 实现 domain.AuthManager.VerifyPassword。
func (m *Manager) VerifyPassword(password, encodedHash string) (bool, error) {
	return VerifyPassword(password, encodedHash)
}

// CheckLoginRateLimit 检查客户端 RealIP 是否已被登录防爆破锁定。
func (m *Manager) CheckLoginRateLimit(clientIP string) error {
	return m.rateLimiter.Check(clientIP)
}

// RecordLoginFailure 记录一次客户端 RealIP 登录失败。
func (m *Manager) RecordLoginFailure(clientIP string) {
	m.rateLimiter.RecordFailure(clientIP)
}

// ClearLoginFailures 清空客户端 RealIP 的登录失败记录。
func (m *Manager) ClearLoginFailures(clientIP string) {
	m.rateLimiter.Clear(clientIP)
}

// Login 校验单管理员账号口令，签发 256-bit 随机 Session Token 并仅将 SHA-256 哈希落库。
func (m *Manager) Login(ctx context.Context, username, password, userAgent, clientIP string) (string, time.Time, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if m.store == nil {
		return "", time.Time{}, errors.New("认证管理器未配置 Store")
	}
	unlock := m.lockIP(clientIP)
	defer unlock()

	if err := m.CheckLoginRateLimit(clientIP); err != nil {
		return "", time.Time{}, err
	}

	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		m.RecordLoginFailure(clientIP)
		return "", time.Time{}, domain.ErrUnauthorized
	}

	user, err := m.store.GetAdminByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			if _, vErr := VerifyPasswordContext(ctx, password, m.dummyHash); vErr != nil && (errors.Is(vErr, context.Canceled) || errors.Is(vErr, context.DeadlineExceeded)) {
				return "", time.Time{}, vErr
			}
			m.RecordLoginFailure(clientIP)
			return "", time.Time{}, domain.ErrUnauthorized
		}
		return "", time.Time{}, fmt.Errorf("查询管理员账号失败: %w", err)
	}

	ok, err := VerifyPasswordContext(ctx, password, user.PasswordHash)
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return "", time.Time{}, err
	}
	if err != nil || !ok {
		m.RecordLoginFailure(clientIP)
		return "", time.Time{}, domain.ErrUnauthorized
	}

	m.ClearLoginFailures(clientIP)

	rawToken, err := GenerateSessionToken()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("生成会话令牌失败: %w", err)
	}
	now := m.now().UTC()
	expiresAt := now.Add(m.sessionTTL)

	ua := domain.TruncateUTF8(strings.TrimSpace(userAgent), maxUserAgentLengths)

	sess := &domain.Session{
		TokenHash: HashSessionToken(rawToken),
		UserID:    user.ID,
		UserAgent: ua,
		IPAddr:    strings.TrimSpace(clientIP),
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}
	if err := m.store.CreateSession(ctx, sess); err != nil {
		return "", time.Time{}, fmt.Errorf("保存会话失败: %w", err)
	}
	return rawToken, expiresAt, nil
}

// Logout 注销指定原始会话令牌对应的服务端会话记录。
func (m *Manager) Logout(ctx context.Context, rawToken string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if m.store == nil {
		return errors.New("认证管理器未配置 Store")
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil
	}
	return m.store.DeleteSession(ctx, HashSessionToken(rawToken))
}

// Authenticate 根据原始会话令牌校验会话有效性并返回管理员实体；过期或不存在返回 ErrUnauthorized。
func (m *Manager) Authenticate(ctx context.Context, rawToken string) (*domain.AdminUser, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if m.store == nil {
		return nil, errors.New("认证管理器未配置 Store")
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, domain.ErrUnauthorized
	}

	tokenHash := HashSessionToken(rawToken)
	sess, err := m.store.GetSessionByTokenHash(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrUnauthorized
		}
		return nil, fmt.Errorf("查询会话失败: %w", err)
	}

	if !sess.ExpiresAt.After(m.now().UTC()) {
		_ = m.store.DeleteSession(ctx, tokenHash)
		return nil, domain.ErrUnauthorized
	}

	user, err := m.store.GetAdminByID(ctx, sess.UserID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrUnauthorized
		}
		return nil, fmt.Errorf("查询会话关联管理员失败: %w", err)
	}
	return user, nil
}

// GenerateSessionToken 生成 256-bit 加密安全随机令牌（Base64 RawURL 编码）。
func GenerateSessionToken() (string, error) {
	buf := make([]byte, sessionTokenBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashSessionToken 计算原始会话令牌的 64 位小写 SHA-256 十六进制摘要。
func HashSessionToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}
