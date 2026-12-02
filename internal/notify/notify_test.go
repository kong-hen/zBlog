package notify

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/smtp"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zblog/internal/auth"
	"zblog/internal/domain"
	"zblog/internal/storage/sqlite"
)

func newTestNotifyEnv(t *testing.T) (*sqlite.Store, domain.SecretCipher) {
	t.Helper()
	tmp := t.TempDir()
	st, err := sqlite.Open(context.Background(), filepath.Join(tmp, "zblog.db"))
	if err != nil {
		t.Fatalf("打开测试 SQLite 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cipher, err := auth.LoadOrCreateCipher(filepath.Join(tmp, "secret.key"))
	if err != nil {
		t.Fatalf("创建测试加密器失败: %v", err)
	}
	return st, cipher
}

// fakeSMTPServer 实现轻量本地伪 TCP SMTP 服务端，捕获 AUTH、信封与原始 DATA 字节。
type fakeSMTPServer struct {
	ln       net.Listener
	mu       sync.Mutex
	mailFrom string
	rcptTo   []string
	authLine string
	rawData  string
	doneCh   chan struct{}
}

func startFakeSMTPServer(t *testing.T) *fakeSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("启动伪 SMTP 监听失败: %v", err)
	}
	srv := &fakeSMTPServer{
		ln:     ln,
		doneCh: make(chan struct{}),
	}
	go srv.serve()
	t.Cleanup(func() {
		_ = ln.Close()
		<-srv.doneCh
	})
	return srv
}

func (s *fakeSMTPServer) hostPort() (string, int) {
	addr := s.ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func (s *fakeSMTPServer) serve() {
	defer close(s.doneCh)
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *fakeSMTPServer) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	writeLine := func(line string) {
		_, _ = io.WriteString(conn, line+"\r\n")
	}
	writeLine("220 localhost fake-smtp ready")

	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		trimmed := strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(trimmed)

		switch {
		case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
			writeLine("250-localhost")
			writeLine("250 AUTH PLAIN LOGIN")
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			s.mu.Lock()
			s.authLine = trimmed
			s.mu.Unlock()
			writeLine("235 2.7.0 Authentication successful")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			s.mu.Lock()
			s.mailFrom = strings.TrimSpace(trimmed[len("MAIL FROM:"):])
			s.mu.Unlock()
			writeLine("250 OK")
		case strings.HasPrefix(upper, "RCPT TO:"):
			s.mu.Lock()
			s.rcptTo = append(s.rcptTo, strings.TrimSpace(trimmed[len("RCPT TO:"):]))
			s.mu.Unlock()
			writeLine("250 OK")
		case upper == "DATA":
			writeLine("354 End data with <CR><LF>.<CR><LF>")
			var dataBuf strings.Builder
			for {
				dl, derr := r.ReadString('\n')
				if derr != nil {
					return
				}
				if strings.TrimRight(dl, "\r\n") == "." {
					break
				}
				dataBuf.WriteString(dl)
			}
			s.mu.Lock()
			s.rawData = dataBuf.String()
			s.mu.Unlock()
			writeLine("250 OK queued")
		case upper == "QUIT":
			writeLine("221 Bye")
			return
		default:
			writeLine("250 OK")
		}
	}
}

func TestChannelCRUD_SecretRetentionAndZeroPlaintextLeak(t *testing.T) {
	st, cipher := newTestNotifyEnv(t)
	svc := New(Options{Store: st, Cipher: cipher})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	const rawToken = "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"
	const rawWebhook = "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=wecom-super-secret-9876"
	const rawSMTPPass = "smtp-secret-pass-5566"

	// 1. 创建 Telegram 渠道。
	tgView, err := svc.Create(context.Background(), domain.NotificationChannelInput{
		Name:    "我的 Telegram",
		Type:    domain.NotifyChannelTelegram,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		Telegram: &domain.TelegramConfig{
			BotToken: rawToken,
			ChatID:   "987654321",
		},
	})
	if err != nil {
		t.Fatalf("创建 Telegram 渠道失败: %v", err)
	}
	if !tgView.SecretConfigured || tgView.SecretMasked != "****ew11" {
		t.Fatalf("Telegram 脱敏视图异常: %+v", tgView)
	}

	// 2. 更新 Telegram 渠道时留空 BotToken 必须保留原密文凭据。
	tgUpdated, err := svc.Update(context.Background(), tgView.ID, domain.NotificationChannelInput{
		Name:    "我的 Telegram-已改名",
		Type:    domain.NotifyChannelTelegram,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated, domain.NotifyEventPostPublished},
		Telegram: &domain.TelegramConfig{
			BotToken: "", // 留空保留原密钥
			ChatID:   "111222333",
		},
	})
	if err != nil {
		t.Fatalf("留空密钥更新 Telegram 渠道失败: %v", err)
	}
	if !tgUpdated.SecretConfigured || tgUpdated.SecretMasked != "****ew11" {
		t.Fatalf("更新留空后未保留原 BotToken: %+v", tgUpdated)
	}
	if tgUpdated.ConfigSummary["chat_id"] != "111222333" {
		t.Fatalf("ChatID 未更新: %+v", tgUpdated.ConfigSummary)
	}

	// 3. 创建企业微信（非环回 http:// 必须被拦截，https:// 放行）。
	_, err = svc.Create(context.Background(), domain.NotificationChannelInput{
		Name:    "非法明文企微",
		Type:    domain.NotifyChannelWeCom,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		WeCom:   &domain.WeComConfig{WebhookURL: "http://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=abc"},
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("非环回 HTTP 企微 Webhook 应被拦截，实际: %v", err)
	}

	wecomView, err := svc.Create(context.Background(), domain.NotificationChannelInput{
		Name:    "企微告警群",
		Type:    domain.NotifyChannelWeCom,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentReplied},
		WeCom:   &domain.WeComConfig{WebhookURL: rawWebhook},
	})
	if err != nil {
		t.Fatalf("创建企业微信渠道失败: %v", err)
	}
	if !wecomView.SecretConfigured || wecomView.SecretMasked != "****9876" {
		t.Fatalf("企业微信脱敏视图异常: %+v", wecomView)
	}

	// 4. 创建 SMTP 渠道，验证留空密码更新保留原密码。
	smtpView, err := svc.Create(context.Background(), domain.NotificationChannelInput{
		Name:    "站长邮箱",
		Type:    domain.NotifyChannelSMTP,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		SMTP: &domain.SMTPConfig{
			Host:     "smtp.example.com",
			Port:     465,
			Username: "bot@example.com",
			Password: rawSMTPPass,
			From:     "zBlog <bot@example.com>",
			To:       "owner@example.com",
			UseTLS:   true,
		},
	})
	if err != nil {
		t.Fatalf("创建 SMTP 渠道失败: %v", err)
	}
	if !smtpView.SecretConfigured || smtpView.SecretMasked != "****5566" {
		t.Fatalf("SMTP 脱敏视图异常: %+v", smtpView)
	}

	smtpUpdated, err := svc.Update(context.Background(), smtpView.ID, domain.NotificationChannelInput{
		Name:    "站长邮箱",
		Type:    domain.NotifyChannelSMTP,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		SMTP: &domain.SMTPConfig{
			Host:     "smtp.example.com",
			Port:     587,
			Username: "bot@example.com",
			Password: "", // 留空保留原密码
			From:     "zBlog <bot@example.com>",
			To:       "owner@example.com",
			UseTLS:   true,
		},
	})
	if err != nil {
		t.Fatalf("SMTP 留空密码更新失败: %v", err)
	}
	if !smtpUpdated.SecretConfigured || smtpUpdated.SecretMasked != "****5566" {
		t.Fatalf("SMTP 留空密码更新后未保留原密码: %+v", smtpUpdated)
	}

	// 5. 全量 ListViews 序列化为 JSON，严格断言绝无任何明文凭据泄露。
	views, err := svc.ListViews(context.Background())
	if err != nil {
		t.Fatalf("ListViews 失败: %v", err)
	}
	if len(views) != 3 {
		t.Fatalf("期望 3 个渠道，实际 %d", len(views))
	}
	jsonBytes, _ := json.Marshal(views)
	serialized := string(jsonBytes)
	for _, secret := range []string{rawToken, rawWebhook, "wecom-super-secret-9876", rawSMTPPass} {
		if strings.Contains(serialized, secret) {
			t.Fatalf("脱敏视图 JSON 严禁泄露明文凭据 %q:\n%s", secret, serialized)
		}
	}

	// 6. 删除渠道。
	if err := svc.Delete(context.Background(), wecomView.ID); err != nil {
		t.Fatalf("删除渠道失败: %v", err)
	}
	afterViews, err := svc.ListViews(context.Background())
	if err != nil {
		t.Fatalf("删除后 ListViews 失败: %v", err)
	}
	if len(afterViews) != 2 {
		t.Fatalf("删除后期望剩余 2 个渠道，实际 %d", len(afterViews))
	}
	for _, v := range afterViews {
		if v.ID == wecomView.ID {
			t.Fatalf("已删除渠道 ID=%d 不应仍出现在 ListViews 中", wecomView.ID)
		}
	}
}

func TestTelegramAndWeCom_TestChannelAndAsyncDispatch(t *testing.T) {
	st, cipher := newTestNotifyEnv(t)

	var (
		mu       sync.Mutex
		tgReqs   []telegramSendRequest
		tgPaths  []string
		weReqs   []weComMarkdownRequest
		tgFailOn bool
	)

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body telegramSendRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		tgPaths = append(tgPaths, r.URL.Path)
		tgReqs = append(tgReqs, body)
		fail := tgFailOn
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer tgSrv.Close()

	weSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body weComMarkdownRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		weReqs = append(weReqs, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer weSrv.Close()

	svc := New(Options{
		Store:                st,
		Cipher:               cipher,
		HTTPClient:           tgSrv.Client(),
		AllowPrivateOutbound: true,
		SendTimeout:          5 * time.Second,
		SiteTitle:            "zBlog",
	})

	tgCh, err := svc.Create(context.Background(), domain.NotificationChannelInput{
		Name:    "TG 通道",
		Type:    domain.NotifyChannelTelegram,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		Telegram: &domain.TelegramConfig{
			BotToken:   "999:test-secret-token",
			ChatID:     "-100123",
			APIBaseURL: tgSrv.URL,
		},
	})
	if err != nil {
		t.Fatalf("创建 TG 失败: %v", err)
	}

	weCh, err := svc.Create(context.Background(), domain.NotificationChannelInput{
		Name:    "企微通道",
		Type:    domain.NotifyChannelWeCom,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventPostPublished},
		WeCom: &domain.WeComConfig{
			WebhookURL: weSrv.URL + "/cgi-bin/webhook/send?key=local-test-key",
		},
	})
	if err != nil {
		t.Fatalf("创建企微失败: %v", err)
	}

	// 1. 同步测试投递成功。
	if err := svc.TestChannel(context.Background(), tgCh.ID); err != nil {
		t.Fatalf("TG TestChannel 失败: %v", err)
	}
	if err := svc.TestChannel(context.Background(), weCh.ID); err != nil {
		t.Fatalf("企微 TestChannel 失败: %v", err)
	}

	// 2. 异步派发 comment.created（仅 TG 订阅，且含 HTML 特殊字符验证转义）。
	svc.NotifyAsync(domain.NotifyEventPayload{
		Event:   domain.NotifyEventCommentCreated,
		Title:   "深入 <Go> & SQLite",
		Author:  "<script>alert(1)</script>",
		Summary: "评论正文 <b>粗体</b> & 测试",
		URL:     "https://blog.example.com/posts/go/",
	})

	// 3. 关闭等待队列优雅排空。
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown 失败: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(tgReqs) != 2 {
		t.Fatalf("期望 TG 共收到 2 次请求（1 测试 + 1 异步），实际 %d", len(tgReqs))
	}
	if tgPaths[0] != "/bot999:test-secret-token/sendMessage" {
		t.Fatalf("TG 请求路径异常: %s", tgPaths[0])
	}
	asyncText := tgReqs[1].Text
	if strings.Contains(asyncText, "<script>") || !strings.Contains(asyncText, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("TG HTML 转义失败:\n%s", asyncText)
	}
	if len(weReqs) != 1 {
		t.Fatalf("企微未订阅 comment.created，期望仅收到 1 次测试请求，实际 %d", len(weReqs))
	}

	// 4. 失败响应返回清晰中文错误。
	tgFailOn = true
	mu.Unlock()
	err = svc.TestChannel(context.Background(), tgCh.ID)
	mu.Lock()
	if err == nil || !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("TG 失败应透传清晰错误原因，实际: %v", err)
	}
}

func TestSMTP_FakeServerDeliveryAndCRLFInjectionDefense(t *testing.T) {
	st, cipher := newTestNotifyEnv(t)
	smtpSrv := startFakeSMTPServer(t)
	host, port := smtpSrv.hostPort()

	svc := New(Options{
		Store:                st,
		Cipher:               cipher,
		AllowPrivateOutbound: true,
		SendTimeout:          5 * time.Second,
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	// 配置含 CRLF 注入的发件人/收件人必须在入库校验期即被拦截。
	_, err := svc.Create(context.Background(), domain.NotificationChannelInput{
		Name:    "恶意 SMTP",
		Type:    domain.NotifyChannelSMTP,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		SMTP: &domain.SMTPConfig{
			Host:   host,
			Port:   port,
			From:   "bot@example.com\r\nBcc: evil@attacker.com",
			To:     "owner@example.com",
			UseTLS: false,
		},
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("含 CRLF 的 SMTP From 必须被拦截，实际: %v", err)
	}

	ch, err := svc.Create(context.Background(), domain.NotificationChannelInput{
		Name:    "本地伪 SMTP",
		Type:    domain.NotifyChannelSMTP,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		SMTP: &domain.SMTPConfig{
			Host:     host,
			Port:     port,
			Username: "mailer@example.com",
			Password: "smtp-pass-9999",
			From:     "zBlog 博客通知 <mailer@example.com>",
			To:       "admin@example.com",
			UseTLS:   false,
		},
	})
	if err != nil {
		t.Fatalf("创建 SMTP 渠道失败: %v", err)
	}

	// 直接投递包含 CRLF 注入载荷的事件，验证邮件头严格过滤 \r/\n。
	rawCh, err := st.GetNotificationChannelByID(context.Background(), ch.ID)
	if err != nil {
		t.Fatalf("读取渠道记录失败: %v", err)
	}
	err = svc.deliverToChannel(context.Background(), *rawCh, domain.NotifyEventPayload{
		Event:      domain.NotifyEventCommentCreated,
		Title:      "测试文章\r\nBcc: evil@attacker.com\nX-Injected: hacked",
		Author:     "访客\r\nCc: spy@attacker.com",
		Summary:    "这是一条中文评论正文内容。",
		URL:        "https://blog.example.com/posts/demo/",
		OccurredAt: time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("SMTP 投递失败: %v", err)
	}

	smtpSrv.mu.Lock()
	mailFrom := smtpSrv.mailFrom
	rcptTo := append([]string(nil), smtpSrv.rcptTo...)
	authLine := smtpSrv.authLine
	rawData := smtpSrv.rawData
	smtpSrv.mu.Unlock()

	if mailFrom != "<mailer@example.com>" {
		t.Fatalf("MAIL FROM 异常: %q", mailFrom)
	}
	if len(rcptTo) != 1 || rcptTo[0] != "<admin@example.com>" {
		t.Fatalf("RCPT TO 异常: %v", rcptTo)
	}
	if !strings.HasPrefix(strings.ToUpper(authLine), "AUTH PLAIN ") {
		t.Fatalf("未发送 AUTH PLAIN 认证: %q", authLine)
	}

	// 拆分邮件头与正文，断言邮件头中绝不存在注入的 Bcc / X-Injected / Cc 头。
	parts := strings.SplitN(rawData, "\r\n\r\n", 2)
	if len(parts) != 2 {
		t.Fatalf("RFC 5322 邮件格式异常:\n%s", rawData)
	}
	headers, bodyB64 := parts[0], parts[1]
	for _, line := range strings.Split(headers, "\r\n") {
		lower := strings.ToLower(strings.TrimSpace(line))
		if strings.HasPrefix(lower, "bcc:") || strings.HasPrefix(lower, "cc:") || strings.HasPrefix(lower, "x-injected:") {
			t.Fatalf("检测到 SMTP Header CRLF 注入漏洞: %q\n全部头:\n%s", line, headers)
		}
		if strings.HasPrefix(lower, "subject:") {
			dec := new(mime.WordDecoder)
			subj, derr := dec.DecodeHeader(strings.TrimSpace(line[len("Subject:"):]))
			if derr != nil {
				t.Fatalf("解码 Base64 Subject 失败: %v", derr)
			}
			if strings.ContainsAny(subj, "\r\n") {
				t.Fatalf("解码后的 Subject 仍含 CRLF: %q", subj)
			}
		}
	}

	decodedBody, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(bodyB64, "\r\n", ""))
	if err != nil {
		t.Fatalf("Base64 邮件正文解码失败: %v", err)
	}
	if !strings.Contains(string(decodedBody), "这是一条中文评论正文内容。") {
		t.Fatalf("邮件正文内容不完整: %s", string(decodedBody))
	}
}

func TestEmailSender_HasActiveSMTPAndSendEmail(t *testing.T) {
	st, cipher := newTestNotifyEnv(t)
	smtpSrv := startFakeSMTPServer(t)
	host, port := smtpSrv.hostPort()

	svc := New(Options{
		Store:                st,
		Cipher:               cipher,
		AllowPrivateOutbound: true,
		SendTimeout:          5 * time.Second,
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	// 1. 尚无 SMTP 渠道时 HasActiveSMTP 返回 false，SendEmail 返回 ErrSMTPNotConfigured。
	has, err := svc.HasActiveSMTP(context.Background())
	if err != nil || has {
		t.Fatalf("未配置 SMTP 时期望 false, nil，实际 has=%v err=%v", has, err)
	}
	if err := svc.SendEmail(context.Background(), "user@example.com", "测试主题", "测试正文"); !errors.Is(err, domain.ErrSMTPNotConfigured) {
		t.Fatalf("未配置 SMTP 时 SendEmail 期望 ErrSMTPNotConfigured，实际: %v", err)
	}

	// 2. 仅存在已禁用的 SMTP 渠道时仍视为未启用。
	disabledView, err := svc.Create(context.Background(), domain.NotificationChannelInput{
		Name:    "禁用 SMTP",
		Type:    domain.NotifyChannelSMTP,
		Enabled: false,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		SMTP: &domain.SMTPConfig{
			Host:     host,
			Port:     port,
			Username: "mailer@example.com",
			Password: "pass-disabled",
			From:     "zBlog <mailer@example.com>",
			To:       "admin@example.com",
			UseTLS:   false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	has, err = svc.HasActiveSMTP(context.Background())
	if err != nil || has {
		t.Fatalf("禁用状态的 SMTP 不应判定为可用: has=%v err=%v", has, err)
	}

	// 3. 启用 SMTP 渠道后 HasActiveSMTP 返回 true，SendEmail 发送给指定单收件人且防御 CRLF 注入。
	if _, err := svc.Update(context.Background(), disabledView.ID, domain.NotificationChannelInput{
		Name:    "可用 SMTP",
		Type:    domain.NotifyChannelSMTP,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		SMTP: &domain.SMTPConfig{
			Host:     host,
			Port:     port,
			Username: "mailer@example.com",
			Password: "",
			From:     "zBlog <mailer@example.com>",
			To:       "admin@example.com",
			UseTLS:   false,
		},
	}); err != nil {
		t.Fatal(err)
	}
	has, err = svc.HasActiveSMTP(context.Background())
	if err != nil || !has {
		t.Fatalf("启用 SMTP 后期望 HasActiveSMTP=true，实际 has=%v err=%v", has, err)
	}

	// 非法或多收件人 / CRLF 收件人必须被拦截。
	for _, badTo := range []string{
		"",
		"a@example.com, b@example.com",
		"user@example.com\r\nBcc: evil@example.com",
		"invalid-addr",
	} {
		if err := svc.SendEmail(context.Background(), badTo, "验证码", "123456"); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("非法收件人 %q 期望返回 ErrValidation，实际: %v", badTo, err)
		}
	}

	err = svc.SendEmail(
		context.Background(),
		"register-user@example.com",
		"[zBlog] 邮箱注册验证码\r\nBcc: attacker@evil.com",
		"您好，您的验证码是：482910\n有效期 10 分钟。",
	)
	if err != nil {
		t.Fatalf("SendEmail 发送失败: %v", err)
	}

	smtpSrv.mu.Lock()
	rcptTo := append([]string(nil), smtpSrv.rcptTo...)
	rawData := smtpSrv.rawData
	smtpSrv.mu.Unlock()

	if len(rcptTo) != 1 || rcptTo[0] != "<register-user@example.com>" {
		t.Fatalf("SendEmail 收件人应仅包含指定目标用户而非后台默认收件人，实际: %v", rcptTo)
	}
	parts := strings.SplitN(rawData, "\r\n\r\n", 2)
	if len(parts) != 2 {
		t.Fatalf("RFC 5322 格式异常:\n%s", rawData)
	}
	headers, bodyB64 := parts[0], parts[1]
	for _, line := range strings.Split(headers, "\r\n") {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "bcc:") {
			t.Fatalf("SendEmail Subject 存在 CRLF 注入漏洞:\n%s", headers)
		}
	}
	decodedBody, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(bodyB64, "\r\n", ""))
	if err != nil {
		t.Fatalf("解码邮件正文失败: %v", err)
	}
	if !strings.Contains(string(decodedBody), "482910") {
		t.Fatalf("邮件正文缺少验证码内容: %s", string(decodedBody))
	}
}

func TestSMTPViewDecodesUTF8FromNameAndTLSMode(t *testing.T) {
	ctx := context.Background()
	st, cipher := newTestNotifyEnv(t)
	svc := New(Options{Store: st, Cipher: cipher})
	defer func() { _ = svc.Shutdown(ctx) }()

	encodedFrom := (&mail.Address{Name: "测试博客通知", Address: "noreply@example.com"}).String()
	view, err := svc.Create(ctx, domain.NotificationChannelInput{
		Name:    "中文发件人渠道",
		Type:    domain.NotifyChannelSMTP,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		SMTP: &domain.SMTPConfig{
			Host:     "smtp.example.com",
			Port:     587,
			Username: "u",
			Password: "p",
			From:     encodedFrom,
			To:       "admin@example.com",
			UseTLS:   true,
			TLSMode:  "starttls",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.ConfigSummary["from_name"] != "测试博客通知" || view.ConfigSummary["from_email"] != "noreply@example.com" {
		t.Fatalf("SMTP 视图应解码中文发件人名称，实际: %+v", view.ConfigSummary)
	}
	if view.ConfigSummary["tls_mode"] != "starttls" {
		t.Fatalf("SMTP 视图 tls_mode 异常: %+v", view.ConfigSummary)
	}
}

func TestSMTPQuotedRFC2047FromNameHealing(t *testing.T) {
	ctx := context.Background()
	st, cipher := newTestNotifyEnv(t)
	svc := New(Options{Store: st, Cipher: cipher})
	defer func() { _ = svc.Shutdown(ctx) }()

	// 1. 标准中文发件人名称 "示例博客" 经过 mail.Address.String() 编码存储后，视图应还原为可读中文。
	encodedFrom := (&mail.Address{Name: "示例博客", Address: "noreply@example.com"}).String()
	view, err := svc.Create(ctx, domain.NotificationChannelInput{
		Name:    "示例博客通知",
		Type:    domain.NotifyChannelSMTP,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		SMTP: &domain.SMTPConfig{
			Host:     "smtp.example.com",
			Port:     465,
			Username: "u",
			Password: "p",
			From:     encodedFrom,
			To:       "admin@example.com",
			UseTLS:   true,
			TLSMode:  "ssl",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.ConfigSummary["from_name"] != "示例博客" || view.ConfigSummary["from"] != "示例博客 <noreply@example.com>" {
		t.Fatalf("期望还原中文发件人名称示例博客，实际: %+v", view.ConfigSummary)
	}

	// 2. 历史因二次保存被双引号包裹的编码串应自动清洗自愈，且发信头不再出现 =?utf-8?q? 字面量。
	dirtyFrom := `"=?utf-8?q?=E7=A4=BA=E4=BE=8B=E5=8D=9A=E5=AE=A2?=" <noreply@example.com>`
	healed, err := svc.Create(ctx, domain.NotificationChannelInput{
		Name:    "历史脏数据自愈",
		Type:    domain.NotifyChannelSMTP,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		SMTP: &domain.SMTPConfig{
			Host:     "smtp.example.com",
			Port:     465,
			Username: "u",
			Password: "p",
			From:     dirtyFrom,
			To:       "admin@example.com",
			UseTLS:   true,
			TLSMode:  "ssl",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if healed.ConfigSummary["from_name"] != "示例博客" || healed.ConfigSummary["from"] != "示例博客 <noreply@example.com>" {
		t.Fatalf("历史引号包裹编码串应自愈为中文，实际: %+v", healed.ConfigSummary)
	}

	// 3. 验证 formatMailAddressHeader 即使直接传入带编码串的 Address.Name 也能正确还原并统一用 B-Encoding 编码。
	header := formatMailAddressHeader(&mail.Address{
		Name:    "=?utf-8?q?=E7=A4=BA=E4=BE=8B=E5=8D=9A=E5=AE=A2?=",
		Address: "noreply@example.com",
	})
	if strings.Contains(header, "?q?") {
		t.Fatalf("发信头不应包含未解码的 Q-Encoding 字面量: %s", header)
	}
	dec := new(mime.WordDecoder)
	parsedHdr, err := (&mail.AddressParser{WordDecoder: dec}).Parse(header)
	if err != nil || parsedHdr.Name != "示例博客" {
		t.Fatalf("发信头解码后应为示例博客，实际 header=%q parsed=%+v err=%v", header, parsedHdr, err)
	}
}

func TestSSRFProtectionDefaultsAndValidation(t *testing.T) {
	ctx := context.Background()
	st, cipher := newTestNotifyEnv(t)

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer tgSrv.Close()

	smtpSrv := startFakeSMTPServer(t)
	host, port := smtpSrv.hostPort()

	// 默认 AllowPrivateOutbound=false：启用真实安全出站拨号器，拦截回环地址与非官方企微域名。
	svc := New(Options{
		Store:       st,
		Cipher:      cipher,
		SendTimeout: 2 * time.Second,
	})
	defer func() { _ = svc.Shutdown(ctx) }()

	// 1. 非法 Telegram BotToken（包含 ?、#、@、/）必须被校验拦截。
	for _, badTok := range []string{
		"123:abc?evil=1",
		"123:abc#frag",
		"123:abc@host",
		"123:abc/path",
		"short",
	} {
		if _, err := svc.Create(ctx, domain.NotificationChannelInput{
			Name:    "恶意 Token",
			Type:    domain.NotifyChannelTelegram,
			Enabled: true,
			Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
			Telegram: &domain.TelegramConfig{
				BotToken: badTok,
				ChatID:   "123",
			},
		}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("恶意 BotToken %q 期望被拦截，实际 err=%v", badTok, err)
		}
	}

	// 2. 非官方企业微信域名默认必须被拒绝。
	if _, err := svc.Create(ctx, domain.NotificationChannelInput{
		Name:    "非官方企微",
		Type:    domain.NotifyChannelWeCom,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		WeCom: &domain.WeComConfig{
			WebhookURL: "https://evil.example.com/cgi-bin/webhook/send?key=abc",
		},
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("非官方企微域名期望被拦截，实际 err=%v", err)
	}

	// 3. Telegram 指向本地回环测试服务在默认策略下应在拨号期被 SSRF 策略阻断。
	chTG, err := svc.Create(ctx, domain.NotificationChannelInput{
		Name:    "本地 TG 测试",
		Type:    domain.NotifyChannelTelegram,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		Telegram: &domain.TelegramConfig{
			BotToken:   "123456:ValidSecretToken_01",
			ChatID:     "1001",
			APIBaseURL: tgSrv.URL,
		},
	})
	if err != nil {
		t.Fatalf("创建本地 TG 记录失败: %v", err)
	}
	if err := svc.TestChannel(ctx, chTG.ID); err == nil || !strings.Contains(err.Error(), "安全策略拦截") {
		t.Fatalf("默认关闭 AllowPrivateOutbound 时应拦截本地 HTTP 出站，实际 err=%v", err)
	}

	// 4. SMTP 指向本地回环地址在默认策略下应在拨号期被 SSRF 策略阻断。
	chSMTP, err := svc.Create(ctx, domain.NotificationChannelInput{
		Name:    "本地 SMTP 测试",
		Type:    domain.NotifyChannelSMTP,
		Enabled: true,
		Events:  []domain.NotifyEventType{domain.NotifyEventCommentCreated},
		SMTP: &domain.SMTPConfig{
			Host:   host,
			Port:   port,
			From:   "bot@example.com",
			To:     "owner@example.com",
			UseTLS: false,
		},
	})
	if err != nil {
		t.Fatalf("创建本地 SMTP 记录失败: %v", err)
	}
	if err := svc.TestChannel(ctx, chSMTP.ID); err == nil || !strings.Contains(err.Error(), "安全策略拦截") {
		t.Fatalf("默认关闭 AllowPrivateOutbound 时应拦截本地 SMTP 出站，实际 err=%v", err)
	}
}

func TestSMTP_LoginAuthTLSAndHostChecks(t *testing.T) {
	a := &loginAuth{
		username: "bot@example.com",
		password: "secret",
		host:     "smtp.example.com",
		allowRaw: false,
	}
	if _, _, err := a.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: false}); err == nil || !strings.Contains(err.Error(), "未加密连接") {
		t.Fatalf("非回环且非 TLS 时应拒绝 AUTH LOGIN，实际 err=%v", err)
	}
	if _, _, err := a.Start(&smtp.ServerInfo{Name: "evil.example.com", TLS: true}); err == nil || !strings.Contains(err.Error(), "主机名不匹配") {
		t.Fatalf("主机名不匹配时应拒绝 AUTH LOGIN，实际 err=%v", err)
	}
	if mech, _, err := a.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: true}); err != nil || mech != "LOGIN" {
		t.Fatalf("合法 TLS + 同主机应允许 AUTH LOGIN，实际 mech=%q err=%v", mech, err)
	}
	loopbackAuth := &loginAuth{username: "u", password: "p", host: "127.0.0.1", allowRaw: false}
	if mech, _, err := loopbackAuth.Start(&smtp.ServerInfo{Name: "127.0.0.1", TLS: false}); err != nil || mech != "LOGIN" {
		t.Fatalf("回环主机应允许 AUTH LOGIN，实际 mech=%q err=%v", mech, err)
	}
	if resp, err := a.Next([]byte("User:"), true); err != nil || string(resp) != "bot@example.com" {
		t.Fatalf("AUTH LOGIN 应兼容 User: 质询，实际 resp=%q err=%v", string(resp), err)
	}
	if resp, err := a.Next([]byte("Pass:"), true); err != nil || string(resp) != "secret" {
		t.Fatalf("AUTH LOGIN 应兼容 Pass: 质询，实际 resp=%q err=%v", string(resp), err)
	}

	// 验证 selectSMTPAuth 对机制名的精确匹配与无 AUTH 宣称时的凭据保护。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("220 smtp.example.com ESMTP\r\n"))
		buf := make([]byte, 512)
		for {
			n, rErr := conn.Read(buf)
			if rErr != nil {
				return
			}
			line := strings.ToUpper(string(buf[:n]))
			if strings.HasPrefix(line, "EHLO") {
				_, _ = conn.Write([]byte("250-smtp.example.com\r\n250 AUTH XPLAIN CRAM-MD5\r\n"))
			} else if strings.HasPrefix(line, "QUIT") {
				_, _ = conn.Write([]byte("221 bye\r\n"))
				return
			}
		}
	}()
	c, err := smtp.Dial(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, authErr := selectSMTPAuth(c, domain.SMTPConfig{Host: "smtp.example.com", Username: "u", Password: "p"}); authErr == nil || !strings.Contains(authErr.Error(), "不支持 PLAIN 或 LOGIN") {
		t.Fatalf("不应将 XPLAIN 误匹配为 PLAIN，实际 err=%v", authErr)
	}
}

func TestSanitizeWeComErr_CaseInsensitiveSchemeAndKeyMasking(t *testing.T) {
	rawURL := "HTTPS://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=TOP-SECRET-KEY-123"
	loweredErr := errors.New(`Post "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=TOP-SECRET-KEY-123": dial tcp: connection refused`)
	sanitized := sanitizeWeComErr("请求企业微信机器人失败", loweredErr, rawURL)
	if strings.Contains(sanitized.Error(), "TOP-SECRET-KEY-123") {
		t.Fatalf("大小写协议差异不应导致企业微信 key 泄露: %s", sanitized.Error())
	}
}

func TestWeComRequiresErrCodeFieldAndTelegramValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	svc := New(Options{
		HTTPClient:         srv.Client(),
		AllowInsecureWeCom: true,
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	err := svc.sendWeCom(context.Background(), domain.WeComConfig{
		WebhookURL: srv.URL + "/cgi-bin/webhook/send?key=k1",
	}, domain.NotifyEventPayload{Event: domain.NotifyEventCommentCreated, Title: "t"})
	if err == nil {
		t.Fatal("缺少 errcode 字段的企业微信响应不应被判定为成功")
	}

	if vErr := validateTelegramConfig(domain.TelegramConfig{
		BotToken:   "123456:ABCDEF_ghijklm-nopqrs123456",
		ChatID:     "-100123",
		APIBaseURL: "https://user:pass@api.telegram.org",
	}); vErr == nil {
		t.Fatal("携带 userinfo 的 Telegram APIBaseURL 应被拒绝")
	}
}
