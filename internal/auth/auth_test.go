package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zblog/internal/domain"
)

type memAuthStore struct {
	mu       sync.Mutex
	users    map[int64]domain.AdminUser
	sessions map[string]domain.Session
}

func newMemAuthStore() *memAuthStore {
	return &memAuthStore{
		users:    make(map[int64]domain.AdminUser),
		sessions: make(map[string]domain.Session),
	}
}

func (s *memAuthStore) seedAdmin(u domain.AdminUser) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[u.ID] = u
}

func (s *memAuthStore) GetAdminByUsername(_ context.Context, username string) (*domain.AdminUser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.users {
		if u.Username == username {
			cp := u
			return &cp, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (s *memAuthStore) GetAdminByID(_ context.Context, id int64) (*domain.AdminUser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return &u, nil
}

func (s *memAuthStore) CreateSession(_ context.Context, sess *domain.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sess.TokenHash] = *sess
	return nil
}

func (s *memAuthStore) GetSessionByTokenHash(_ context.Context, tokenHash string) (*domain.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[tokenHash]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return &sess, nil
}

func (s *memAuthStore) DeleteSession(_ context.Context, tokenHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, tokenHash)
	return nil
}

func (s *memAuthStore) CleanExpiredSessions(_ context.Context) (int64, error) {
	return 0, nil
}

func TestSecretCipher_AutoCreateAndRoundTrip(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "config", "secret.key")

	c1, err := LoadOrCreateCipher(keyPath)
	if err != nil {
		t.Fatalf("首次创建主密钥失败: %v", err)
	}

	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("读取密钥文件状态失败: %v", err)
	}
	if info.Size() != 32 {
		t.Fatalf("期望密钥长度 32 字节，实际 %d", info.Size())
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("期望密钥权限 0600，实际 %04o", perm)
	}

	plain := "sk-live-secret-api-key-1234567890"
	enc1, err := c1.Encrypt(plain)
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}
	enc2, err := c1.Encrypt(plain)
	if err != nil {
		t.Fatalf("二次加密失败: %v", err)
	}
	if enc1 == enc2 {
		t.Fatalf("每次 AES-GCM 加密应使用独立随机 Nonce")
	}

	// 重载同一文件应成功解密。
	c2, err := LoadOrCreateCipher(keyPath)
	if err != nil {
		t.Fatalf("重新加载主密钥失败: %v", err)
	}
	dec, err := c2.Decrypt(enc1)
	if err != nil {
		t.Fatalf("解密失败: %v", err)
	}
	if dec != plain {
		t.Fatalf("解密结果不一致: got=%q want=%q", dec, plain)
	}

	// 篡改密文或更换密钥必须报错。
	if _, err := c2.Decrypt(enc1 + "A"); err == nil {
		t.Fatalf("篡改密文应拒绝解密")
	}
	otherCipher, err := LoadOrCreateCipher(filepath.Join(t.TempDir(), "other.key"))
	if err != nil {
		t.Fatalf("创建另一密钥失败: %v", err)
	}
	if _, err := otherCipher.Decrypt(enc1); err == nil {
		t.Fatalf("错误密钥应拒绝解密")
	}
}

func TestArgon2idHashAndVerify(t *testing.T) {
	hash, err := HashPassword("SuperSecret!2026")
	if err != nil {
		t.Fatalf("HashPassword 失败: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("哈希参数不符合规范: %s", hash)
	}

	ok, err := VerifyPassword("SuperSecret!2026", hash)
	if err != nil || !ok {
		t.Fatalf("正确密码校验应通过: ok=%v err=%v", ok, err)
	}
	ok, err = VerifyPassword("WrongPass", hash)
	if err != nil || ok {
		t.Fatalf("错误密码校验应失败: ok=%v err=%v", ok, err)
	}
	if _, err := VerifyPassword("abc", "$bcrypt$invalid"); err == nil {
		t.Fatalf("非法格式哈希应返回错误")
	}
}

func TestManager_LoginAuthenticateLogoutAndCookie(t *testing.T) {
	store := newMemAuthStore()
	hash, err := HashPassword("AdminPass#99")
	if err != nil {
		t.Fatalf("HashPassword 失败: %v", err)
	}
	store.seedAdmin(domain.AdminUser{ID: 1, Username: "admin", PasswordHash: hash})

	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	mgr := NewManager(Options{
		Store:      store,
		SessionTTL: 7 * 24 * time.Hour,
		Now:        func() time.Time { return now },
	})

	rawToken, exp, err := mgr.Login(context.Background(), "admin", "AdminPass#99", "GoTestUA", "203.0.113.10")
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}
	if len(rawToken) < 40 {
		t.Fatalf("256-bit 会话令牌过短: %q", rawToken)
	}
	if !exp.Equal(now.Add(7 * 24 * time.Hour)) {
		t.Fatalf("会话过期时间异常: %v", exp)
	}

	// 数据库仅存 SHA-256 哈希，不存原始明文 Token。
	if _, rawStored := store.sessions[rawToken]; rawStored {
		t.Fatalf("会话表严禁存储原始明文 Token")
	}
	if _, hashedStored := store.sessions[HashSessionToken(rawToken)]; !hashedStored {
		t.Fatalf("会话表未存入 Token 的 SHA-256 哈希")
	}

	// Authenticate 校验成功。
	u, err := mgr.Authenticate(context.Background(), rawToken)
	if err != nil || u.Username != "admin" {
		t.Fatalf("有效会话鉴权失败: user=%+v err=%v", u, err)
	}

	// 超过 7 天过期后鉴权失败。
	now = now.Add(7*24*time.Hour + time.Minute)
	if _, err := mgr.Authenticate(context.Background(), rawToken); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("过期会话期望 ErrUnauthorized，实际: %v", err)
	}

	// 重新登录后注销应失效。
	rawToken2, _, err := mgr.Login(context.Background(), "admin", "AdminPass#99", "GoTestUA", "203.0.113.10")
	if err != nil {
		t.Fatalf("二次登录失败: %v", err)
	}
	if err := mgr.Logout(context.Background(), rawToken2); err != nil {
		t.Fatalf("注销失败: %v", err)
	}
	if _, err := mgr.Authenticate(context.Background(), rawToken2); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("注销后会话期望 ErrUnauthorized，实际: %v", err)
	}
}

func TestLoginRateLimiter_LockoutAndRecovery(t *testing.T) {
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	rl := NewLoginRateLimiter(RateLimitOptions{
		Now: func() time.Time { return now },
	})

	ip := "198.51.100.7"
	for i := 0; i < 4; i++ {
		rl.RecordFailure(ip)
		if err := rl.Check(ip); err != nil {
			t.Fatalf("第 %d 次失败不应锁定，实际: %v", i+1, err)
		}
		now = now.Add(30 * time.Second)
	}

	// 5 分钟内第 5 次失败触发 15 分钟锁定。
	rl.RecordFailure(ip)
	if err := rl.Check(ip); !errors.Is(err, domain.ErrRateLimited) {
		t.Fatalf("第 5 次失败后期望 ErrRateLimited，实际: %v", err)
	}

	// 其他 IP 不受影响。
	if err := rl.Check("198.51.100.8"); err != nil {
		t.Fatalf("其他 IP 不应受牵连: %v", err)
	}

	// 14 分钟后仍处于锁定。
	now = now.Add(14 * time.Minute)
	if err := rl.Check(ip); !errors.Is(err, domain.ErrRateLimited) {
		t.Fatalf("14 分钟后仍应锁定: %v", err)
	}

	// 超过 15 分钟后自动解锁。
	now = now.Add(2 * time.Minute)
	if err := rl.Check(ip); err != nil {
		t.Fatalf("超过 15 分钟应已解锁: %v", err)
	}
}

func TestCSRFMiddleware_CrossOriginProtection(t *testing.T) {
	cop, err := NewCrossOriginProtection(CSRFOptions{
		TrustedOrigins: []string{"https://trusted.example.com"},
	})
	if err != nil {
		t.Fatalf("初始化 CSRF 中间件失败: %v", err)
	}

	handler := cop.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 1. 跨站 POST（Sec-Fetch-Site: cross-site）必须被 403 拦截。
	req := httptest.NewRequest(http.MethodPost, "https://blog.example.com/admin/api/posts", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("跨站 POST 期望 403，实际 %d", rec.Code)
	}

	// 2. 同源 POST（Sec-Fetch-Site: same-origin）放行。
	reqSame := httptest.NewRequest(http.MethodPost, "https://blog.example.com/admin/api/posts", nil)
	reqSame.Header.Set("Sec-Fetch-Site", "same-origin")
	reqSame.Header.Set("Origin", "https://blog.example.com")
	recSame := httptest.NewRecorder()
	handler.ServeHTTP(recSame, reqSame)
	if recSame.Code != http.StatusOK {
		t.Fatalf("同源 POST 期望 200，实际 %d", recSame.Code)
	}

	// 3. 安全方法 GET 放行。
	reqGet := httptest.NewRequest(http.MethodGet, "https://blog.example.com/admin/api/posts", nil)
	reqGet.Header.Set("Sec-Fetch-Site", "cross-site")
	recGet := httptest.NewRecorder()
	handler.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET 请求期望 200，实际 %d", recGet.Code)
	}
}

func TestPasswordContextCancelWhileWaiting(t *testing.T) {
	hash, err := HashPassword("InitPass123!")
	if err != nil {
		t.Fatal(err)
	}

	// 占满唯一的 Argon2id 并发槽位，验证带取消上下文的调用能立即退出而不阻塞。
	argonSem <- struct{}{}
	defer func() { <-argonSem }()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := HashPasswordContext(ctx, "AnotherPass123!"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("期望 HashPasswordContext 返回 DeadlineExceeded，实际: %v", err)
	}
	if _, err := VerifyPasswordContext(ctx, "InitPass123!", hash); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("期望 VerifyPasswordContext 返回 DeadlineExceeded，实际: %v", err)
	}
}

func TestLoginRateLimiter_ProtectsLockedEntriesOnEviction(t *testing.T) {
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	rl := NewLoginRateLimiter(RateLimitOptions{
		MaxTracked: 2,
		Now:        func() time.Time { return now },
	})

	for i := 0; i < 5; i++ {
		rl.RecordFailure("198.51.100.1")
	}
	now = now.Add(5 * time.Second)
	rl.RecordFailure("198.51.100.2")
	now = now.Add(5 * time.Second)
	rl.RecordFailure("198.51.100.3")

	if err := rl.Check("198.51.100.1"); !errors.Is(err, domain.ErrRateLimited) {
		t.Fatalf("容量淘汰时不应驱逐处于锁定状态的 IP，实际: %v", err)
	}
}

func TestLoadOrCreateCipher_ConcurrentCreate(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "master.key")
	const workers = 8
	ciphers := make([]*AESGCMKeyCipher, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			ciphers[idx], errs[idx] = LoadOrCreateCipher(keyPath)
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("并发 LoadOrCreateCipher #%d 失败: %v", i, err)
		}
	}
	enc, err := ciphers[0].Encrypt("secret-payload")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < workers; i++ {
		dec, err := ciphers[i].Decrypt(enc)
		if err != nil || dec != "secret-payload" {
			t.Fatalf("worker #%d 解密主密钥不一致: dec=%q err=%v", i, dec, err)
		}
	}
}
