package user

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"zblog/internal/auth"
	"zblog/internal/domain"
	"zblog/internal/stats"
	"zblog/internal/storage/sqlite"
)

type sentMail struct {
	to      string
	subject string
	body    string
}

type fakeEmailSender struct {
	mu      sync.Mutex
	active  bool
	failErr error
	delay   time.Duration
	sent    []sentMail
}

func (f *fakeEmailSender) HasActiveSMTP(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active, nil
}

func (f *fakeEmailSender) SendEmail(_ context.Context, to, subject, textBody string) error {
	f.mu.Lock()
	delay := f.delay
	failErr := f.failErr
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if failErr != nil {
		return failErr
	}
	f.sent = append(f.sent, sentMail{to: to, subject: subject, body: textBody})
	return nil
}

func (f *fakeEmailSender) lastCode(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		f.mu.Lock()
		n := len(f.sent)
		var body string
		if n > 0 {
			body = f.sent[n-1].body
		}
		f.mu.Unlock()
		if n > 0 {
			re := regexp.MustCompile(`\b(\d{6})\b`)
			m := re.FindStringSubmatch(body)
			if len(m) < 2 {
				t.Fatalf("邮件正文未包含 6 位数字验证码: %q", body)
			}
			return m[1]
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待异步验证码邮件超时，尚未发送任何验证码邮件")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func newTestUserEnv(t *testing.T) (*sqlite.Store, *fakeEmailSender, *time.Time, *Service) {
	t.Helper()
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "zblog.db"))
	if err != nil {
		t.Fatalf("打开测试 SQLite 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sender := &fakeEmailSender{active: true}
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	svc := New(Options{
		Store:               st,
		EmailSender:         sender,
		SiteURL:             "https://blog.example.com",
		CodeHashKey:         "unit-test-hmac-secret",
		MinSendCodeDuration: -1,
		Now:                 nowFn,
	})
	t.Cleanup(func() { _ = svc.Shutdown(context.Background()) })
	return st, sender, &now, svc
}

func TestSendCodeRateLimitsAndRegistrationGuards(t *testing.T) {
	ctx := context.Background()
	st, sender, now, svc := newTestUserEnv(t)

	// 1. 关闭注册时 AuthStatus 反映状态，且 SendRegisterCode 返回 ErrRegistrationClosed。
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingUserRegistrationEnabled: "false",
	}); err != nil {
		t.Fatal(err)
	}
	statusRes, err := svc.AuthStatus(ctx, "")
	if err != nil || statusRes.Authenticated || statusRes.RegistrationEnabled || !statusRes.SMTPConfigured {
		t.Fatalf("AuthStatus 状态异常: %+v err=%v", statusRes, err)
	}
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "a@example.com",
		ClientIP: "198.51.100.1",
	}); !errors.Is(err, domain.ErrRegistrationClosed) {
		t.Fatalf("关闭注册时期望 ErrRegistrationClosed，实际: %v", err)
	}

	// 2. 开启注册但未配置 SMTP 时返回 ErrSMTPNotConfigured。
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingUserRegistrationEnabled: "true",
	}); err != nil {
		t.Fatal(err)
	}
	sender.mu.Lock()
	sender.active = false
	sender.mu.Unlock()
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "a@example.com",
		ClientIP: "198.51.100.1",
	}); !errors.Is(err, domain.ErrSMTPNotConfigured) {
		t.Fatalf("未启用 SMTP 时期望 ErrSMTPNotConfigured，实际: %v", err)
	}

	// 3. 启用 SMTP：同邮箱 60 秒冷却、同 IP 15 分钟最多 5 次。
	sender.mu.Lock()
	sender.active = true
	sender.mu.Unlock()

	cooldown, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "u1@example.com",
		ClientIP: "203.0.113.10",
	})
	if err != nil || cooldown != 60 {
		t.Fatalf("首次发码失败: cooldown=%d err=%v", cooldown, err)
	}
	// 30 秒内同邮箱再次发码被冷却拦截。
	*now = now.Add(30 * time.Second)
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "u1@example.com",
		ClientIP: "203.0.113.11",
	}); !errors.Is(err, domain.ErrRateLimited) {
		t.Fatalf("60 秒内同邮箱重复发码期望 ErrRateLimited，实际: %v", err)
	}
	// 超过 60 秒后冷却解除。
	*now = now.Add(31 * time.Second)
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "u1@example.com",
		ClientIP: "203.0.113.10",
	}); err != nil {
		t.Fatalf("冷却结束后发码应成功，实际: %v", err)
	}

	// 同 IP 203.0.113.10 已发 2 次，继续换邮箱再发 3 次（共 5 次），第 6 次触发 IP 限流。
	for _, em := range []string{"u2@example.com", "u3@example.com", "u4@example.com"} {
		if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
			Email:    em,
			ClientIP: "203.0.113.10",
		}); err != nil {
			t.Fatalf("第 <=5 次 IP 发码(%s)失败: %v", em, err)
		}
	}
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "u5@example.com",
		ClientIP: "203.0.113.10",
	}); !errors.Is(err, domain.ErrRateLimited) {
		t.Fatalf("同 IP 15 分钟超 5 次应触发 ErrRateLimited，实际: %v", err)
	}

	// 推进 16 分钟后 IP 滑窗重置。
	*now = now.Add(16 * time.Minute)
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "u5@example.com",
		ClientIP: "203.0.113.10",
	}); err != nil {
		t.Fatalf("15 分钟滑窗过期后应恢复发码，实际: %v", err)
	}
}

func TestVerificationAttemptsAndRegisterFlow(t *testing.T) {
	ctx := context.Background()
	st, sender, now, svc := newTestUserEnv(t)

	// 1. 发送验证码，验证输错 5 次立即作废。
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "alice@example.com",
		ClientIP: "198.51.100.20",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitPendingEmails(ctx); err != nil {
		t.Fatal(err)
	}
	realCode := sender.lastCode(t)
	wrongCode := "000000"
	if wrongCode == realCode {
		wrongCode = "999999"
	}

	for i := 0; i < 5; i++ {
		_, _, _, err := svc.Register(ctx, domain.UserRegisterInput{
			Username: "alice_dev",
			Email:    "alice@example.com",
			Code:     wrongCode,
			Password: "Password123!",
		})
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("第 %d 次错误验证码期望 ErrValidation，实际: %v", i+1, err)
		}
	}
	// 即使现在用正确验证码也必须被作废拦截，且统一返回防枚举提示。
	if _, _, _, err := svc.Register(ctx, domain.UserRegisterInput{
		Username: "alice_dev",
		Email:    "alice@example.com",
		Code:     realCode,
		Password: "Password123!",
	}); !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "无效或已过期") {
		t.Fatalf("错误 5 次后正确验证码应已作废，实际: %v", err)
	}

	// 2. 61 秒后重新发码并测试 10 分钟过期逻辑。
	*now = now.Add(61 * time.Second)
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "alice@example.com",
		ClientIP: "198.51.100.20",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitPendingEmails(ctx); err != nil {
		t.Fatal(err)
	}
	expiredCode := sender.lastCode(t)
	*now = now.Add(11 * time.Minute)
	if _, _, _, err := svc.Register(ctx, domain.UserRegisterInput{
		Username: "alice_dev",
		Email:    "alice@example.com",
		Code:     expiredCode,
		Password: "Password123!",
	}); !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "无效或已过期") {
		t.Fatalf("过期验证码应被拒绝，实际: %v", err)
	}

	// 3. 重新发码成功注册（未填昵称自动回退 username），且不可重复使用同一验证码。
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "alice@example.com",
		ClientIP: "198.51.100.20",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitPendingEmails(ctx); err != nil {
		t.Fatal(err)
	}
	code3 := sender.lastCode(t)
	pubUser, token, expiresAt, err := svc.Register(ctx, domain.UserRegisterInput{
		Username:  "alice_dev",
		Email:     "Alice@Example.com",
		Code:      code3,
		Password:  "Password123!",
		Nickname:  "",
		ClientIP:  "198.51.100.20",
		UserAgent: "Browser/1.0",
	})
	if err != nil {
		t.Fatalf("正常注册失败: %v", err)
	}
	if pubUser.Nickname != "alice_dev" || pubUser.Email != "alice@example.com" || token == "" || expiresAt.IsZero() {
		t.Fatalf("注册返回结果异常: user=%+v token=%q exp=%v", pubUser, token, expiresAt)
	}

	// 校验 AuthStatus 与 Authenticate。
	authRes, err := svc.AuthStatus(ctx, token)
	if err != nil || !authRes.Authenticated || authRes.User == nil || authRes.User.ID != pubUser.ID {
		t.Fatalf("AuthStatus 校验失败: %+v err=%v", authRes, err)
	}

	// 同一验证码核销后不能再次用于注册。
	if _, _, _, err := svc.Register(ctx, domain.UserRegisterInput{
		Username: "alice_dev_2",
		Email:    "alice@example.com",
		Code:     code3,
		Password: "Password123!",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("已使用的验证码应被拦截，实际: %v", err)
	}

	// 4. 关闭注册开关后连 Register 也一并拦截。
	if err := st.SetSettings(ctx, map[string]string{domain.SettingUserRegistrationEnabled: "false"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.Register(ctx, domain.UserRegisterInput{
		Username: "bob_dev",
		Email:    "bob@example.com",
		Code:     "123456",
		Password: "Password123!",
	}); !errors.Is(err, domain.ErrRegistrationClosed) {
		t.Fatalf("关闭注册开关时 Register 期望 ErrRegistrationClosed，实际: %v", err)
	}
}

func TestLoginSecurityProfilePasswordRotationAndLikes(t *testing.T) {
	ctx := context.Background()
	st, sender, now, _ := newTestUserEnv(t)

	// 准备文章与 StatsCollector 验证实时 views 合并。
	pubPost := &domain.Post{
		Slug:        "user-service-like",
		Title:       "用户点赞集成测试",
		ContentMD:   "内容",
		ContentHTML: "<p>内容</p>",
		Status:      domain.StatusPublished,
	}
	if err := st.CreatePost(ctx, pubPost, nil); err != nil {
		t.Fatal(err)
	}
	collector := stats.New(stats.Options{Store: st, Now: func() time.Time { return *now }})
	svcWithStats := New(Options{
		Store:       st,
		EmailSender: sender,
		Stats:       collector,
		SiteURL:     "https://blog.example.com",
		Now:         func() time.Time { return *now },
	})
	if _, err := collector.RecordView(ctx, pubPost.ID, "198.51.100.88"); err != nil {
		t.Fatal(err)
	}

	// 注册用户 Alice。
	if _, err := svcWithStats.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "alice@example.com",
		ClientIP: "198.51.100.30",
	}); err != nil {
		t.Fatal(err)
	}
	alice, tok1, _, err := svcWithStats.Register(ctx, domain.UserRegisterInput{
		Username: "alice_01",
		Email:    "alice@example.com",
		Code:     sender.lastCode(t),
		Password: "OldPassword123",
		Nickname: "爱丽丝",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 支持用户名或邮箱登录，连续失败 5 次触发 IP 防爆破锁定。
	for i := 0; i < 5; i++ {
		if _, _, _, err := svcWithStats.Login(ctx, domain.UserLoginInput{
			Account:  "alice_01",
			Password: "WrongPassword",
			ClientIP: "203.0.113.99",
		}); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("错误密码期望 ErrUnauthorized，实际: %v", err)
		}
	}
	if _, _, _, err := svcWithStats.Login(ctx, domain.UserLoginInput{
		Account:  "alice@example.com",
		Password: "OldPassword123",
		ClientIP: "203.0.113.99",
	}); !errors.Is(err, domain.ErrRateLimited) {
		t.Fatalf("触发防爆破后期望 ErrRateLimited，实际: %v", err)
	}

	// 换正常 IP 使用邮箱登录成功。
	loggedUser, tok2, _, err := svcWithStats.Login(ctx, domain.UserLoginInput{
		Account:  "ALICE@example.com",
		Password: "OldPassword123",
		ClientIP: "203.0.113.100",
	})
	if err != nil || loggedUser.ID != alice.ID || tok2 == "" {
		t.Fatalf("邮箱登录失败: user=%+v err=%v", loggedUser, err)
	}

	// 2. 修改个人资料。
	updated, err := svcWithStats.UpdateProfile(ctx, alice.ID, domain.UserProfileInput{
		Nickname: "新昵称",
		Avatar:   "/uploads/2026/11/avatar.webp",
		Website:  "https://alice.example.com",
		Bio:      "Go 开发者",
	})
	if err != nil || updated.Nickname != "新昵称" || updated.Avatar != "/uploads/2026/11/avatar.webp" {
		t.Fatalf("UpdateProfile 失败: %+v err=%v", updated, err)
	}

	// 3. 修改密码：错误当前密码拦截；成功后吊销 tok1/tok2 并签发 tok3。
	if _, _, err := svcWithStats.ChangePassword(ctx, alice.ID, domain.UserPasswordInput{
		CurrentPassword: "WrongOldPassword",
		NewPassword:     "NewPassword123",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("错误当前密码期望 ErrValidation，实际: %v", err)
	}
	tok3, _, err := svcWithStats.ChangePassword(ctx, alice.ID, domain.UserPasswordInput{
		CurrentPassword: "OldPassword123",
		NewPassword:     "NewPassword123",
		ClientIP:        "203.0.113.100",
	})
	if err != nil || tok3 == "" {
		t.Fatalf("改密失败: %v", err)
	}
	if _, err := svcWithStats.Authenticate(ctx, tok1); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("改密后旧会话 tok1 应失效，实际: %v", err)
	}
	if _, err := svcWithStats.Authenticate(ctx, tok2); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("改密后旧会话 tok2 应失效，实际: %v", err)
	}
	if authU, err := svcWithStats.Authenticate(ctx, tok3); err != nil || authU.ID != alice.ID {
		t.Fatalf("改密后新会话 tok3 应有效，实际: user=%+v err=%v", authU, err)
	}

	// 4. 点赞 Toggle 与实时 views 合并。
	counts, liked, err := svcWithStats.TogglePostLike(ctx, alice.ID, pubPost.ID)
	if err != nil || !liked || counts.Likes != 1 || counts.Views != 1 {
		t.Fatalf("TogglePostLike 应合并实时 views=1 且 likes=1，实际 counts=%+v liked=%v err=%v", counts, liked, err)
	}
	likedIDs, err := svcWithStats.ListUserLikedPostIDs(ctx, alice.ID, []int64{pubPost.ID})
	if err != nil || len(likedIDs) != 1 || likedIDs[0] != pubPost.ID {
		t.Fatalf("ListUserLikedPostIDs 异常: %v err=%v", likedIDs, err)
	}
	// 再次 Toggle 取消点赞。
	counts, liked, err = svcWithStats.TogglePostLike(ctx, alice.ID, pubPost.ID)
	if err != nil || liked || counts.Likes != 0 || counts.Views != 1 {
		t.Fatalf("取消点赞后期望 likes=0 views=1 liked=false，实际 counts=%+v liked=%v err=%v", counts, liked, err)
	}

	// 5. 后台禁用用户：UpdateUserStatus 同事务清空活跃会话；若残留会话命中 disabled 用户则由 Authenticate 清理并返回 ErrForbidden。
	if _, _, err := svcWithStats.TogglePostLike(ctx, alice.ID, pubPost.ID); err != nil {
		t.Fatal(err)
	}
	disUser, uStats, err := svcWithStats.UpdateUserStatus(ctx, alice.ID, domain.UserStatusDisabled)
	if err != nil || disUser.Status != domain.UserStatusDisabled || uStats.Disabled != 1 {
		t.Fatalf("禁用用户失败: user=%+v stats=%+v err=%v", disUser, uStats, err)
	}
	// UpdateUserStatus 禁用时已清空 user_sessions，tok3 立即失效。
	if _, err := st.GetUserSessionByTokenHash(ctx, auth.HashSessionToken(tok3)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("禁用用户后会话记录应已被清空，实际: %v", err)
	}
	if _, err := svcWithStats.Authenticate(ctx, tok3); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("会话被清空后 Authenticate 期望 ErrUnauthorized，实际: %v", err)
	}
	// 若存在未清理的会话记录命中 disabled 用户，Authenticate 必须删除该会话并返回 ErrForbidden。
	const staleTok = "stale-disabled-user-token"
	if err := st.CreateUserSession(ctx, &domain.UserSession{
		TokenHash: auth.HashSessionToken(staleTok),
		UserID:    alice.ID,
		ExpiresAt: now.Add(time.Hour),
		CreatedAt: *now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svcWithStats.Authenticate(ctx, staleTok); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("残留会话命中 disabled 用户时 Authenticate 期望 ErrForbidden，实际: %v", err)
	}
	if _, err := st.GetUserSessionByTokenHash(ctx, auth.HashSessionToken(staleTok)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Authenticate 发现 disabled 用户后应删除其会话，实际: %v", err)
	}
	if _, _, _, err := svcWithStats.Login(ctx, domain.UserLoginInput{
		Account:  "alice_01",
		Password: "NewPassword123",
		ClientIP: "203.0.113.100",
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("已禁用用户密码登录期望 ErrForbidden，实际: %v", err)
	}

	// 6. 后台列表与删除用户回减点赞。
	paged, statsList, err := svcWithStats.ListUsers(ctx, domain.UserFilter{Status: domain.UserStatusDisabled, Page: 1, PageSize: 10})
	if err != nil || paged.Total != 1 || statsList.Total != 1 {
		t.Fatalf("ListUsers 异常: paged=%+v stats=%+v err=%v", paged, statsList, err)
	}
	delStats, err := svcWithStats.DeleteUser(ctx, alice.ID)
	if err != nil || delStats.Total != 0 {
		t.Fatalf("DeleteUser 异常: stats=%+v err=%v", delStats, err)
	}
	afterDelPost, err := st.GetPostByID(ctx, pubPost.ID)
	if err != nil || afterDelPost.Likes != 0 {
		t.Fatalf("删除用户后文章 likes 应回减为 0，实际: %+v err=%v", afterDelPost, err)
	}
}

func TestSendEmailFailureReleasesCooldownAndUsernameConflictPreservesCode(t *testing.T) {
	ctx := context.Background()
	st, sender, _, svc := newTestUserEnv(t)

	// 1. 模拟 SMTP 短暂失败：入队后由后台异步尝试投递并回滚冷却+作废验证码，恢复后可立即重试成功。
	sender.mu.Lock()
	sender.failErr = errors.New("smtp connection timeout")
	sender.mu.Unlock()
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "retry@example.com",
		ClientIP: "198.51.100.40",
	}); err != nil {
		t.Fatalf("异步发信入队不应阻塞失败: %v", err)
	}
	if err := svc.WaitPendingEmails(ctx); err != nil {
		t.Fatal(err)
	}
	failedRec, err := st.GetLatestEmailVerificationCode(ctx, "retry@example.com", verificationPurposeRegister)
	if err != nil || failedRec.UsedAt == nil {
		t.Fatalf("异步 SMTP 失败后应自动作废该条验证码记录: rec=%+v err=%v", failedRec, err)
	}

	sender.mu.Lock()
	sender.failErr = nil
	sender.mu.Unlock()
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "retry@example.com",
		ClientIP: "198.51.100.40",
	}); err != nil {
		t.Fatalf("SMTP 恢复后同邮箱应可立即重发，实际: %v", err)
	}
	if err := svc.WaitPendingEmails(ctx); err != nil {
		t.Fatal(err)
	}
	code := sender.lastCode(t)

	// 2. 先创建一个占用了 username 的已有用户，再用上述有效验证码注册冲突用户名 -> 返回 ErrConflict，且验证码未被烧毁，换新用户名可成功注册。
	if err := st.CreateUser(ctx, &domain.User{
		Username:     "taken_name",
		Email:        "existing@example.com",
		Nickname:     "Existing",
		PasswordHash: "$argon2id$existing",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.Register(ctx, domain.UserRegisterInput{
		Username: "TAKEN_NAME",
		Email:    "retry@example.com",
		Code:     code,
		Password: "Password123",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("重复用户名期望 ErrConflict，实际: %v", err)
	}
	if _, _, _, err := svc.Register(ctx, domain.UserRegisterInput{
		Username: "fresh_name",
		Email:    "retry@example.com",
		Code:     code,
		Password: "Password123",
	}); err != nil {
		t.Fatalf("冲突失败后更换未占用用户名应可使用原验证码注册成功，实际: %v", err)
	}
}

func TestUserAccountActivityAndAdminNotifications(t *testing.T) {
	ctx := context.Background()
	st, sender, now, _ := newTestUserEnv(t)
	collector := stats.New(stats.Options{Store: st, Now: func() time.Time { return *now }})
	svc := New(Options{
		Store:       st,
		EmailSender: sender,
		Stats:       collector,
		SiteURL:     "https://blog.example.com",
		Now:         func() time.Time { return *now },
	})

	aliceHash, err := auth.HashPassword("AlicePass123!")
	if err != nil {
		t.Fatal(err)
	}
	alice := &domain.User{Username: "u_alice", Email: "u-alice@example.com", Nickname: "Alice", PasswordHash: aliceHash, Status: domain.UserStatusActive, CreatedAt: *now}
	bob := &domain.User{Username: "u_bob", Email: "u-bob@example.com", Nickname: "Bob", PasswordHash: "$h2", Status: domain.UserStatusDisabled, CreatedAt: *now}
	for _, u := range []*domain.User{alice, bob} {
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	_, aliceToken, _, err := svc.Login(ctx, domain.UserLoginInput{Account: "u_alice", Password: "AlicePass123!"})
	if err != nil {
		t.Fatalf("Alice 登录失败: %v", err)
	}

	pubAt := *now
	pubPost := &domain.Post{
		Slug:        "user-activity-post",
		Title:       "用户记录联调文章",
		ContentMD:   "内容",
		ContentHTML: "<p>内容</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &pubAt,
	}
	if err := st.CreatePost(ctx, pubPost, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := collector.RecordView(ctx, pubPost.ID, "198.51.100.70"); err != nil {
		t.Fatal(err)
	}

	// 1. SendAdminNotification 校验（空标题/内容、非法 scope、非法 link_url、不存在用户）。
	badInputs := []domain.AdminSendNotificationInput{
		{Scope: "group", Title: "标题", Content: "内容"},
		{Scope: "all", Title: "   ", Content: "内容"},
		{Scope: "all", Title: "标题", Content: "   "},
		{Scope: "all", Title: "标题", Content: "内容", LinkURL: "javascript:alert(1)"},
		{Scope: "all", Title: "标题", Content: "内容", LinkURL: "//evil.test/x"},
		{Scope: "user", UserID: 0, Title: "标题", Content: "内容"},
	}
	for _, bad := range badInputs {
		if _, err := svc.SendAdminNotification(ctx, bad); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("非法通知参数 %+v 期望 ErrValidation，实际: %v", bad, err)
		}
	}
	if _, err := svc.SendAdminNotification(ctx, domain.AdminSendNotificationInput{
		Scope: "user", UserID: 99999, Title: "不存在", Content: "内容",
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("目标用户不存在应返回 ErrNotFound，实际: %v", err)
	}

	// 正常单人发送与全站群发（仅统计 active 用户，不含 disabled 用户 bob）。
	if res, err := svc.SendAdminNotification(ctx, domain.AdminSendNotificationInput{
		Scope: "user", UserID: alice.ID, Title: "定向通知", Content: "欢迎体验用户中心", LinkURL: "/account/#messages",
	}); err != nil || res.RecipientCount != 1 {
		t.Fatalf("定向通知失败: res=%+v err=%v", res, err)
	}
	if res, err := svc.SendAdminNotification(ctx, domain.AdminSendNotificationInput{
		Scope: "all", Title: "全站公告", Content: "仅活跃用户可见",
	}); err != nil || res.RecipientCount != 1 {
		t.Fatalf("全站广播仅应统计 1 名 active 用户: res=%+v err=%v", res, err)
	}

	// 2. AuthStatus 与 GetAccountSummary 返回准确 UnreadNotifications。
	status, err := svc.AuthStatus(ctx, aliceToken)
	if err != nil || !status.Authenticated || status.UnreadNotifications != 2 {
		t.Fatalf("AuthStatus UnreadNotifications 应为 2: %+v err=%v", status, err)
	}

	// 评论 + 点赞。
	cmt := &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    pubPost.ID,
		UserID:      &alice.ID,
		AuthorName:  alice.Nickname,
		ContentRaw:  "评论测试",
		ContentHTML: "<p>评论测试</p>",
		Status:      domain.CommentStatusApproved,
		CreatedAt:   *now,
	}
	if err := st.CreateComment(ctx, cmt); err != nil {
		t.Fatal(err)
	}
	if _, liked, err := svc.TogglePostLike(ctx, alice.ID, pubPost.ID); err != nil || !liked {
		t.Fatalf("点赞失败: liked=%v err=%v", liked, err)
	}

	sum, err := svc.GetAccountSummary(ctx, alice.ID)
	if err != nil || sum.UnreadNotifications != 2 || sum.TotalNotifications != 2 || sum.TotalComments != 1 || sum.TotalLikes != 1 {
		t.Fatalf("GetAccountSummary 汇总异常: %+v err=%v", sum, err)
	}

	// 3. 通知已读/全读/删除。
	notes, unread, err := svc.ListNotifications(ctx, domain.UserNotificationFilter{UserID: alice.ID, Page: 1, PageSize: 10})
	if err != nil || unread != 2 || len(notes.Items) != 2 {
		t.Fatalf("ListNotifications 异常: notes=%+v unread=%d err=%v", notes, unread, err)
	}
	if u1, err := svc.MarkNotificationRead(ctx, alice.ID, notes.Items[0].ID); err != nil || u1 != 1 {
		t.Fatalf("MarkNotificationRead 异常: unread=%d err=%v", u1, err)
	}
	if upd, err := svc.MarkAllNotificationsRead(ctx, alice.ID); err != nil || upd != 1 {
		t.Fatalf("MarkAllNotificationsRead 异常: updated=%d err=%v", upd, err)
	}
	if uDel, err := svc.DeleteNotification(ctx, alice.ID, notes.Items[0].ID); err != nil || uDel != 0 {
		t.Fatalf("DeleteNotification 异常: unread=%d err=%v", uDel, err)
	}

	// 4. 评论记录与删除。
	cmts, err := svc.ListUserComments(ctx, domain.UserCommentFilter{UserID: alice.ID, Status: domain.CommentStatusApproved, Page: 1, PageSize: 10})
	if err != nil || cmts.Total != 1 {
		t.Fatalf("ListUserComments 异常: %+v err=%v", cmts, err)
	}
	if delCnt, err := svc.DeleteOwnComment(ctx, alice.ID, cmt.ID); err != nil || delCnt != 1 {
		t.Fatalf("DeleteOwnComment 异常: del=%d err=%v", delCnt, err)
	}

	// 5. 点赞列表合并实时 Stats 阅读量，且幂等 UnlikePost 同步反馈实时计数。
	likedList, err := svc.ListLikedPosts(ctx, alice.ID, 1, 10)
	if err != nil || likedList.Total != 1 || likedList.Items[0].Views != 1 || likedList.Items[0].Likes != 1 {
		t.Fatalf("ListLikedPosts 应合并实时 views=1, likes=1，实际: %+v err=%v", likedList, err)
	}
	c1, r1, err := svc.UnlikePost(ctx, alice.ID, pubPost.ID)
	if err != nil || !r1 || c1.Likes != 0 || c1.Views != 1 {
		t.Fatalf("UnlikePost 结果异常: counts=%+v removed=%v err=%v", c1, r1, err)
	}
	c2, r2, err := svc.UnlikePost(ctx, alice.ID, pubPost.ID)
	if err != nil || r2 || c2.Likes != 0 || c2.Views != 1 {
		t.Fatalf("重复 UnlikePost 应保持幂等: counts=%+v removed=%v err=%v", c2, r2, err)
	}
}

func TestSendCodeAntiEnumerationAndConcurrentVerifyLock(t *testing.T) {
	ctx := context.Background()
	st, sender, _, svc := newTestUserEnv(t)

	// 1. 已存在邮箱调 SendRegisterCode：返回相同冷却秒数（无 409），不发邮件且计入冷却限流。
	if err := st.CreateUser(ctx, &domain.User{
		Username:     "exist_u",
		Email:        "exist@example.com",
		Nickname:     "Exist",
		PasswordHash: "$argon2id$exist",
		Status:       domain.UserStatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	cooldown, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "exist@example.com",
		ClientIP: "198.51.100.77",
	})
	if err != nil || cooldown != 60 {
		t.Fatalf("已存在邮箱 SendRegisterCode 应返回统一冷却响应而非错误，实际 cooldown=%d err=%v", cooldown, err)
	}
	sender.mu.Lock()
	sentCount := len(sender.sent)
	sender.mu.Unlock()
	if sentCount != 0 {
		t.Fatalf("已存在邮箱不应真正发送邮件，实际发送 %d 封", sentCount)
	}
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "exist@example.com",
		ClientIP: "198.51.100.78",
	}); !errors.Is(err, domain.ErrRateLimited) {
		t.Fatalf("已存在邮箱再次发码应受 60s 冷却限流保护，实际: %v", err)
	}

	// 1b. SendRegisterCode + Register 组合不得通过错误信息区分已注册与未注册邮箱。
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "fresh_probe@example.com",
		ClientIP: "198.51.100.80",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitPendingEmails(ctx); err != nil {
		t.Fatal(err)
	}
	_, _, _, errExistReg := svc.Register(ctx, domain.UserRegisterInput{
		Username: "probe_exist",
		Email:    "exist@example.com",
		Code:     "000000",
		Password: "Password123!",
	})
	_, _, _, errFreshReg := svc.Register(ctx, domain.UserRegisterInput{
		Username: "probe_fresh",
		Email:    "fresh_probe@example.com",
		Code:     "000000",
		Password: "Password123!",
	})
	if errExistReg == nil || errFreshReg == nil || errExistReg.Error() != errFreshReg.Error() {
		t.Fatalf("已注册与未注册邮箱调用 Register 应返回完全一致错误，exist=%v fresh=%v", errExistReg, errFreshReg)
	}

	// 2. 并发猜验证码：10 个并发错误提交后，累计 attempts 必须精确停在 5 次且后续正确码也被作废。
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "race@example.com",
		ClientIP: "198.51.100.79",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitPendingEmails(ctx); err != nil {
		t.Fatal(err)
	}
	realCode := sender.lastCode(t)

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _, _ = svc.Register(ctx, domain.UserRegisterInput{
				Username: "race_user",
				Email:    "race@example.com",
				Code:     "000000",
				Password: "Password123",
			})
		}()
	}
	wg.Wait()

	rec, err := st.GetLatestEmailVerificationCode(ctx, "race@example.com", verificationPurposeRegister)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Attempts != maxVerificationAttempts {
		t.Fatalf("并发错误验证后 attempts 应严格等于 %d，实际 %d", maxVerificationAttempts, rec.Attempts)
	}
	if _, _, _, err := svc.Register(ctx, domain.UserRegisterInput{
		Username: "race_user",
		Email:    "race@example.com",
		Code:     realCode,
		Password: "Password123",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("达到 5 次上限后即使输入正确验证码也应作废，实际: %v", err)
	}
}

func TestPasswordChangeRateLimitHMACAndDraftUnlikeLeakGuard(t *testing.T) {
	ctx := context.Background()
	st, sender, _, svc := newTestUserEnv(t)

	// 1. 发码并校验验证码采用 HMAC-SHA256 存库（与无密钥 hashVerificationCode 结果不同）。
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "hmac@example.com",
		ClientIP: "198.51.100.88",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitPendingEmails(ctx); err != nil {
		t.Fatal(err)
	}
	code := sender.lastCode(t)
	rec, err := st.GetLatestEmailVerificationCode(ctx, "hmac@example.com", verificationPurposeRegister)
	if err != nil {
		t.Fatal(err)
	}
	unkeyedSvc := &Service{}
	if rec.CodeHash == unkeyedSvc.hashVerificationCode("hmac@example.com", verificationPurposeRegister, code) {
		t.Fatalf("配置 CodeHashKey 后验证码哈希不得退化为无密钥 SHA-256")
	}

	pubUser, _, _, err := svc.Register(ctx, domain.UserRegisterInput{
		Username: "hmac_user",
		Email:    "hmac@example.com",
		Code:     code,
		Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("注册失败: %v", err)
	}

	// 2. 连续 5 次输错当前密码后第 6 次触发 ErrRateLimited。
	for i := 0; i < 5; i++ {
		_, _, err := svc.ChangePassword(ctx, pubUser.ID, domain.UserPasswordInput{
			CurrentPassword: "WrongPassword!",
			NewPassword:     "NewPassword123!",
		})
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("第 %d 次错误密码期望 ErrValidation，实际 %v", i+1, err)
		}
	}
	if _, _, err := svc.ChangePassword(ctx, pubUser.ID, domain.UserPasswordInput{
		CurrentPassword: "Password123!",
		NewPassword:     "NewPassword123!",
	}); !errors.Is(err, domain.ErrRateLimited) {
		t.Fatalf("连续 5 次失败后修改密码应被锁定为 ErrRateLimited，实际 %v", err)
	}

	// 2.5. 并发改密防竞态测试：12 并发错误请求同时打向另一用户，至多允许 5 次密码校验失败，其余全部被限流拦截。
	raceHash, err := auth.HashPassword("Password123!")
	if err != nil {
		t.Fatal(err)
	}
	raceUser := &domain.User{
		Username:     "pwd_race_user",
		Email:        "pwd_race@example.com",
		Nickname:     "Race",
		PasswordHash: raceHash,
		Status:       domain.UserStatusActive,
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}
	if err := st.CreateUser(ctx, raceUser); err != nil {
		t.Fatal(err)
	}
	var (
		raceWG      sync.WaitGroup
		raceMu      sync.Mutex
		valFailures int
		rateLimited int
	)
	for i := 0; i < 12; i++ {
		raceWG.Add(1)
		go func() {
			defer raceWG.Done()
			_, _, cErr := svc.ChangePassword(ctx, raceUser.ID, domain.UserPasswordInput{
				CurrentPassword: "WrongPassword!",
				NewPassword:     "NewPassword123!",
			})
			raceMu.Lock()
			defer raceMu.Unlock()
			switch {
			case errors.Is(cErr, domain.ErrRateLimited):
				rateLimited++
			case errors.Is(cErr, domain.ErrValidation):
				valFailures++
			default:
				t.Errorf("并发改密出现非预期错误: %v", cErr)
			}
		}()
	}
	raceWG.Wait()
	if valFailures != 5 || rateLimited != 7 {
		t.Fatalf("并发改密限流计数竞争失败: valFailures=%d rateLimited=%d（期望 5/7）", valFailures, rateLimited)
	}

	// 3. 对草稿文章调用 UnlikePost 不得泄露草稿 views/likes。
	draft := &domain.Post{
		Slug:        "secret-draft-post",
		Title:       "未发布草稿",
		ContentMD:   "正文",
		ContentHTML: "<p>正文</p>",
		Status:      domain.StatusDraft,
		Views:       999,
		Likes:       88,
	}
	if err := st.CreatePost(ctx, draft, nil); err != nil {
		t.Fatal(err)
	}
	counts, removed, err := st.UnlikePost(ctx, pubUser.ID, draft.ID)
	if !errors.Is(err, domain.ErrNotFound) || removed || counts.Views != 0 || counts.Likes != 0 {
		t.Fatalf("草稿 UnlikePost 不得泄露统计信息，实际 counts=%+v removed=%v err=%v", counts, removed, err)
	}
}

func TestSendRegisterCodeTimingFloor(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "zblog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.CreateUser(ctx, &domain.User{
		Username:     "timing_user",
		Email:        "timing@example.com",
		Nickname:     "Timing",
		PasswordHash: "$argon2id$exist",
		Status:       domain.UserStatusActive,
	}); err != nil {
		t.Fatal(err)
	}

	svc := New(Options{
		Store:               st,
		EmailSender:         &fakeEmailSender{active: true},
		MinSendCodeDuration: 60 * time.Millisecond,
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	start := time.Now()
	cooldown, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "timing@example.com",
		ClientIP: "198.51.100.99",
	})
	elapsed := time.Since(start)
	if err != nil || cooldown != 60 {
		t.Fatalf("期望返回统一冷却时间，实际 cooldown=%d err=%v", cooldown, err)
	}
	if elapsed < 55*time.Millisecond {
		t.Fatalf("已注册邮箱发码路径耗时过短 (%v)，未对齐最小响应时间窗口", elapsed)
	}
}

func TestSendRegisterCodeAsyncTimingIsolationAndFailureRollback(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "zblog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	sender := &fakeEmailSender{active: true, delay: 320 * time.Millisecond}
	svc := New(Options{
		Store:               st,
		EmailSender:         sender,
		MinSendCodeDuration: 50 * time.Millisecond,
		Now:                 func() time.Time { return now },
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	// 1. SMTP 人为慢速 320ms 时，SendRegisterCode 必须异步入队并按时间窗口返回（远小于 320ms）。
	start := time.Now()
	cooldown, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "async@example.com",
		ClientIP: "198.51.100.201",
	})
	elapsed := time.Since(start)
	if err != nil || cooldown != 60 {
		t.Fatalf("异步发码返回失败: cooldown=%d err=%v", cooldown, err)
	}
	if elapsed >= 220*time.Millisecond {
		t.Fatalf("SendRegisterCode 不应阻塞等待外部 SMTP（耗时 %v >= 220ms）", elapsed)
	}
	if err := svc.WaitPendingEmails(ctx); err != nil {
		t.Fatalf("WaitPendingEmails 失败: %v", err)
	}
	if code := sender.lastCode(t); len(code) != 6 {
		t.Fatalf("异步 worker 投递后应收到 6 位验证码，实际 %q", code)
	}

	// 2. 异步投递失败时，应自动释放邮箱冷却并作废对应验证码。
	sender.mu.Lock()
	sender.delay = 0
	sender.failErr = errors.New("smtp connection refused")
	sender.mu.Unlock()

	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "failback@example.com",
		ClientIP: "198.51.100.202",
	}); err != nil {
		t.Fatalf("入队不应提前失败: %v", err)
	}
	if err := svc.WaitPendingEmails(ctx); err != nil {
		t.Fatalf("WaitPendingEmails 失败: %v", err)
	}
	rec, err := st.GetLatestEmailVerificationCode(ctx, "failback@example.com", verificationPurposeRegister)
	if err != nil || rec.UsedAt == nil {
		t.Fatalf("异步发信失败后应立即作废验证码记录: rec=%+v err=%v", rec, err)
	}
	sender.mu.Lock()
	sender.failErr = nil
	sender.mu.Unlock()
	if _, err := svc.SendRegisterCode(ctx, domain.UserSendCodeInput{
		Email:    "failback@example.com",
		ClientIP: "198.51.100.202",
	}); err != nil {
		t.Fatalf("异步发信失败释放冷却后，同邮箱应允许立即重发，实际 err=%v", err)
	}
}

func TestEnsureAuthorUserFromAdminAndSync(t *testing.T) {
	ctx := context.Background()
	st, _, now, _ := newTestUserEnv(t)

	// 关闭开放注册且无 SMTP 时，仍可自动生成博主前台账号并同步站点设置。
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingUserRegistrationEnabled: "false",
		domain.SettingAuthorName:              "初始博主昵称",
		domain.SettingAuthorAvatar:            "/uploads/init.webp",
		domain.SettingAuthorBio:               "个人技术博客",
	}); err != nil {
		t.Fatal(err)
	}
	svcDomain := New(Options{
		Store:       st,
		EmailSender: &fakeEmailSender{active: false},
		SiteURL:     "https://blog.example.com",
		Now:         func() time.Time { return *now },
	})
	autoUser, err := svcDomain.EnsureAuthorUserFromAdmin(ctx, "admin")
	if err != nil {
		t.Fatalf("EnsureAuthorUserFromAdmin 失败: %v", err)
	}
	if autoUser == nil || !autoUser.IsAuthor || autoUser.Username != "admin" || autoUser.Nickname != "初始博主昵称" || autoUser.Email != "admin@blog.example.com" || autoUser.Website != "https://blog.example.com" {
		t.Fatalf("自动生成博主账号字段不符合预期: %+v", autoUser)
	}

	// 验证博主前台账号与后台管理员凭据隔离：管理员密码不得用于前台登录。
	if _, _, _, err := svcDomain.Login(ctx, domain.UserLoginInput{Account: "admin", Password: "AdminInitPass123!"}); err == nil {
		t.Fatalf("博主前台账号不得复用后台管理员密码登录")
	}

	// 管理员为其设置独立前台密码后可登录，并持有会话与 IsAuthor 标识。
	if err := svcDomain.ResetUserPassword(ctx, autoUser.ID, "AuthorFrontPass123!"); err != nil {
		t.Fatalf("ResetUserPassword 失败: %v", err)
	}
	loginUser, token, _, err := svcDomain.Login(ctx, domain.UserLoginInput{Account: "admin", Password: "AuthorFrontPass123!"})
	if err != nil || !loginUser.IsAuthor {
		t.Fatalf("使用独立前台密码登录博主账号失败: user=%+v err=%v", loginUser, err)
	}
	if authUser, err := svcDomain.Authenticate(ctx, token); err != nil || !authUser.IsAuthor {
		t.Fatalf("Authenticate 应返回 IsAuthor=true，实际 user=%+v err=%v", authUser, err)
	}

	// 再次调用应幂等返回同一用户。
	again, err := svcDomain.EnsureAuthorUserFromAdmin(ctx, "other")
	if err != nil || again == nil || again.ID != autoUser.ID {
		t.Fatalf("EnsureAuthorUserFromAdmin 幂等校验失败: again=%+v err=%v", again, err)
	}

	// 站点设置修改博主资料（昵称/头像/简介）时，SyncAuthorFromSiteSettings 全量同步至博主前台账号。
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingAuthorName:   "改名后的博主",
		domain.SettingAuthorAvatar: "/uploads/new-avatar.webp",
		domain.SettingAuthorBio:    "最新站点简介",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svcDomain.SyncAuthorFromSiteSettings(ctx); err != nil {
		t.Fatalf("SyncAuthorFromSiteSettings 失败: %v", err)
	}
	afterSync, err := svcDomain.GetAuthorUser(ctx)
	if err != nil || afterSync.Nickname != "改名后的博主" || afterSync.Avatar != "/uploads/new-avatar.webp" || afterSync.Bio != "最新站点简介" || afterSync.Website != "https://blog.example.com" {
		t.Fatalf("SyncAuthorFromSiteSettings 未正确同步站点设置: %+v err=%v", afterSync, err)
	}

	// 管理员改密时，RevokeAuthorSessions 仅吊销既有前台会话，绝不将管理员新密码复制到博主前台账号。
	if err := svcDomain.RevokeAuthorSessions(ctx); err != nil {
		t.Fatalf("RevokeAuthorSessions 失败: %v", err)
	}
	if _, err := svcDomain.Authenticate(ctx, token); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("吊销会话后旧前台会话应失效，实际 err=%v", err)
	}
	if _, _, _, err := svcDomain.Login(ctx, domain.UserLoginInput{Account: "admin", Password: "AdminChangedPass456!"}); err == nil {
		t.Fatalf("管理员新密码不得可登录前台")
	}
	if _, _, _, err := svcDomain.Login(ctx, domain.UserLoginInput{Account: "admin", Password: "AuthorFrontPass123!"}); err != nil {
		t.Fatalf("既有独立前台密码在吊销会话后仍应有效: %v", err)
	}

	// ListUsers 应标出博主用户，且删除博主用户后清空绑定并保留 author_user_auto_seeded=1 避免重启复活。
	paged, _, err := svcDomain.ListUsers(ctx, domain.UserFilter{Page: 1, PageSize: 20})
	if err != nil || len(paged.Items) != 1 || !paged.Items[0].IsAuthor {
		t.Fatalf("ListUsers 应仅标出博主用户: err=%v paged=%+v", err, paged)
	}
	if _, err := svcDomain.DeleteUser(ctx, autoUser.ID); err != nil {
		t.Fatalf("DeleteUser 失败: %v", err)
	}
	if afterDel, err := svcDomain.GetAuthorUser(ctx); err != nil || afterDel != nil {
		t.Fatalf("删除博主用户后 GetAuthorUser 应返回 nil，实际 user=%+v err=%v", afterDel, err)
	}
	if autoSeeded, _ := st.GetSetting(ctx, domain.SettingAuthorUserAutoSeeded); autoSeeded != "1" {
		t.Fatalf("删除博主用户后应保留 author_user_auto_seeded=1 避免重启复活，实际 %q", autoSeeded)
	}

	// 场景 B：本地 IP 站点 (http://127.0.0.1:28080) 自动回退使用 @zblog.local 邮箱。
	stIP, _, nowIP, _ := newTestUserEnv(t)
	svcIP := New(Options{
		Store:   stIP,
		SiteURL: "http://127.0.0.1:28080",
		Now:     func() time.Time { return *nowIP },
	})
	ipUser, err := svcIP.EnsureAuthorUserFromAdmin(ctx, "root")
	if err != nil {
		t.Fatalf("本地 IP 站点自动建号失败: %v", err)
	}
	if ipUser == nil || ipUser.Username != "root" || ipUser.Email != "root@zblog.local" || ipUser.Nickname != "博主" {
		t.Fatalf("本地 IP 站点自动生成结果不符合预期: %+v", ipUser)
	}
}

func TestLoginAccountRateLimitAcrossIPs(t *testing.T) {
	ctx := context.Background()
	st, _, _, svc := newTestUserEnv(t)

	hash, err := auth.HashPassword("RightPass123!")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{
		Username:     "victim",
		Email:        "victim@example.com",
		Nickname:     "Victim",
		PasswordHash: hash,
		Status:       domain.UserStatusActive,
	}); err != nil {
		t.Fatal(err)
	}

	for i := 1; i <= 5; i++ {
		_, _, _, lErr := svc.Login(ctx, domain.UserLoginInput{
			Account:  "victim@example.com",
			Password: "WrongPass123!",
			ClientIP: fmt.Sprintf("203.0.113.%d", i),
		})
		if !errors.Is(lErr, domain.ErrUnauthorized) {
			t.Fatalf("第 %d 次错误登录期望 ErrUnauthorized，实际 %v", i, lErr)
		}
	}

	// 第 6 次即使切换全新 IP 且输入正确密码，也应因单账号维度锁定返回 ErrRateLimited。
	if _, _, _, lErr := svc.Login(ctx, domain.UserLoginInput{
		Account:  "VICTIM@example.com",
		Password: "RightPass123!",
		ClientIP: "203.0.113.99",
	}); !errors.Is(lErr, domain.ErrRateLimited) {
		t.Fatalf("期望单账号维度跨 IP 触发 ErrRateLimited，实际 %v", lErr)
	}
}
