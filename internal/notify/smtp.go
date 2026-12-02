package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"zblog/internal/domain"
	"zblog/internal/netutil"
)

func (s *Service) sendSMTP(ctx context.Context, cfg domain.SMTPConfig, payload domain.NotifyEventPayload) error {
	if err := validateSMTPConfig(cfg); err != nil {
		return err
	}

	fromAddr, err := mail.ParseAddress(cfg.From)
	if err != nil {
		return fmt.Errorf("发件人地址非法: %w", err)
	}
	toAddrs, err := mail.ParseAddressList(cfg.To)
	if err != nil || len(toAddrs) == 0 {
		return fmt.Errorf("收件人地址非法: %w", err)
	}

	rawMsg := buildRFC5322Message(fromAddr, toAddrs, payload)
	return s.sendSMTPRaw(ctx, cfg, fromAddr, toAddrs, rawMsg)
}

func (s *Service) sendPlainEmail(ctx context.Context, cfg domain.SMTPConfig, toAddr *mail.Address, subject, textBody string) error {
	if err := validateSMTPCoreConfig(cfg); err != nil {
		return err
	}
	fromAddr, err := mail.ParseAddress(cfg.From)
	if err != nil {
		return fmt.Errorf("发件人地址非法: %w", err)
	}
	toAddrs := []*mail.Address{toAddr}
	rawMsg := assembleRFC5322Message(fromAddr, toAddrs, subject, textBody, time.Now().UTC())
	return s.sendSMTPRaw(ctx, cfg, fromAddr, toAddrs, rawMsg)
}

func (s *Service) sendSMTPRaw(ctx context.Context, cfg domain.SMTPConfig, fromAddr *mail.Address, toAddrs []*mail.Address, rawMsg []byte) error {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	tlsCfg := s.smtpTLSConfig(cfg.Host)

	conn, implicitTLS, err := s.dialSMTP(ctx, addr, cfg, tlsCfg)
	if err != nil {
		return err
	}
	// 受 ctx 截止时间约束，防止慢速或半开 SMTP 服务器无限挂起。
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	client, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("建立 SMTP 会话失败: %w", err)
	}
	defer func() { _ = client.Close() }()

	if !implicitTLS && resolveSMTPTLSMode(cfg) != "none" {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return errors.New("SMTP 服务器不支持 STARTTLS 加密")
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("SMTP STARTTLS 握手失败: %w", err)
		}
	}

	if cfg.Username != "" || cfg.Password != "" {
		auth, err := selectSMTPAuth(client, cfg)
		if err != nil {
			return err
		}
		if auth != nil {
			if err := client.Auth(auth); err != nil {
				return fmt.Errorf("SMTP 身份认证失败: %w", err)
			}
		}
	}

	if err := client.Mail(fromAddr.Address); err != nil {
		return fmt.Errorf("SMTP MAIL FROM 失败: %w", err)
	}
	for _, rcpt := range toAddrs {
		if err := client.Rcpt(rcpt.Address); err != nil {
			return fmt.Errorf("SMTP RCPT TO (%s) 失败: %w", rcpt.Address, err)
		}
	}

	wc, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA 命令失败: %w", err)
	}

	if _, err := wc.Write(rawMsg); err != nil {
		_ = wc.Close()
		return fmt.Errorf("写入邮件正文失败: %w", err)
	}
	if err := wc.Close(); err != nil {
		return fmt.Errorf("提交邮件正文失败: %w", err)
	}

	// Quit 失败不影响已成功提交的邮件投递。
	_ = client.Quit()
	return nil
}

func (s *Service) smtpTLSConfig(host string) *tls.Config {
	if s.tlsConfig != nil {
		cloned := s.tlsConfig.Clone()
		if cloned.ServerName == "" {
			cloned.ServerName = host
		}
		return cloned
	}
	return &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
	}
}

func resolveSMTPTLSMode(cfg domain.SMTPConfig) string {
	switch strings.ToLower(strings.TrimSpace(cfg.TLSMode)) {
	case "ssl", "starttls", "none":
		return strings.ToLower(strings.TrimSpace(cfg.TLSMode))
	default:
		if !cfg.UseTLS {
			return "none"
		}
		if cfg.Port == 465 {
			return "ssl"
		}
		return "starttls"
	}
}

func (s *Service) dialSMTP(ctx context.Context, addr string, cfg domain.SMTPConfig, tlsCfg *tls.Config) (net.Conn, bool, error) {
	netDialer := netutil.NewSafeDialer(s.sendTimeout, s.allowPrivateOutbound)
	mode := resolveSMTPTLSMode(cfg)
	// ssl（或 auto 下端口 465）走隐式 TLS，其余非 none 模式先建 TCP 再协商 STARTTLS。
	if mode == "ssl" {
		tlsDialer := &tls.Dialer{
			NetDialer: netDialer,
			Config:    tlsCfg,
		}
		conn, err := tlsDialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return nil, false, fmt.Errorf("连接 SMTPS (%s) 失败: %w", addr, err)
		}
		return conn, true, nil
	}

	conn, err := netDialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, false, fmt.Errorf("连接 SMTP (%s) 失败: %w", addr, err)
	}
	return conn, false, nil
}

func selectSMTPAuth(client *smtp.Client, cfg domain.SMTPConfig) (smtp.Auth, error) {
	ok, mechs := client.Extension("AUTH")
	if !ok {
		if strings.TrimSpace(cfg.Username) != "" || strings.TrimSpace(cfg.Password) != "" {
			return nil, errors.New("SMTP 服务器不支持 AUTH 认证，无法使用已配置的账号凭据")
		}
		return nil, nil
	}
	hasPlain := false
	hasLogin := false
	for _, token := range strings.Fields(strings.ToUpper(mechs)) {
		switch token {
		case "PLAIN":
			hasPlain = true
		case "LOGIN":
			hasLogin = true
		}
	}
	allowRaw := resolveSMTPTLSMode(cfg) == "none"
	if hasPlain {
		return &flexiblePlainAuth{
			username: cfg.Username,
			password: cfg.Password,
			host:     cfg.Host,
			allowRaw: allowRaw,
		}, nil
	}
	if hasLogin {
		return &loginAuth{
			username: cfg.Username,
			password: cfg.Password,
			host:     cfg.Host,
			allowRaw: allowRaw,
		}, nil
	}
	return nil, fmt.Errorf("SMTP 服务器不支持 PLAIN 或 LOGIN 认证（支持列表: %s）", strings.TrimSpace(mechs))
}

// flexiblePlainAuth 兼容 TLS 与显式关闭 TLS 的内网中继场景下的 SMTP AUTH PLAIN。
type flexiblePlainAuth struct {
	username string
	password string
	host     string
	allowRaw bool
}

func (a *flexiblePlainAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !a.allowRaw && !isLoopbackHost(server.Name) {
		return "", nil, errors.New("拒绝在未加密连接上发送 SMTP 凭据")
	}
	if server.Name != a.host {
		return "", nil, errors.New("SMTP 主机名不匹配")
	}
	resp := []byte("\x00" + a.username + "\x00" + a.password)
	return "PLAIN", resp, nil
}

func (a *flexiblePlainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("SMTP PLAIN 认证收到意外质询")
	}
	return nil, nil
}

// loginAuth 实现国内常见邮件服务商（如 QQ/163/企业邮）支持的 SMTP AUTH LOGIN。
type loginAuth struct {
	username string
	password string
	host     string
	allowRaw bool
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !a.allowRaw && !isLoopbackHost(server.Name) {
		return "", nil, errors.New("拒绝在未加密连接上发送 SMTP 凭据")
	}
	if server.Name != a.host {
		return "", nil, errors.New("SMTP 主机名不匹配")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(prompt, "user"):
		return []byte(a.username), nil
	case strings.Contains(prompt, "pass"):
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("未知的 SMTP LOGIN 质询: %s", prompt)
	}
}

// buildRFC5322Message 构造事件通知的 RFC 5322 UTF-8 Base64 邮件。
func buildRFC5322Message(from *mail.Address, to []*mail.Address, payload domain.NotifyEventPayload) []byte {
	subjectRaw := fmt.Sprintf("[%s] %s", eventLabel(payload.Event), sanitizeHeaderValue(payload.Title))

	now := payload.OccurredAt
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var body strings.Builder
	body.WriteString(eventLabel(payload.Event))
	body.WriteString("\r\n标题：")
	body.WriteString(strings.TrimSpace(payload.Title))
	if author := strings.TrimSpace(payload.Author); author != "" {
		body.WriteString("\r\n作者：")
		body.WriteString(author)
	}
	if len(payload.Meta) > 0 {
		for _, k := range sortedMapKeys(payload.Meta) {
			v := strings.TrimSpace(payload.Meta[k])
			if v == "" {
				continue
			}
			body.WriteString("\r\n")
			body.WriteString(k)
			body.WriteString("：")
			body.WriteString(v)
		}
	}
	if summary := strings.TrimSpace(payload.Summary); summary != "" {
		body.WriteString("\r\n\r\n")
		body.WriteString(summary)
	}
	if link := strings.TrimSpace(payload.URL); link != "" {
		body.WriteString("\r\n\r\n链接：")
		body.WriteString(link)
	}
	body.WriteString("\r\n时间：")
	body.WriteString(now.Local().Format(time.DateTime))
	body.WriteString("\r\n")

	return assembleRFC5322Message(from, to, subjectRaw, body.String(), now)
}

// assembleRFC5322Message 统一组装严格防 CRLF 头注入的 RFC 5322 UTF-8 Base64 纯文本邮件。
func assembleRFC5322Message(from *mail.Address, to []*mail.Address, subject, textBody string, now time.Time) []byte {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	encodedSubject := mime.BEncoding.Encode("UTF-8", sanitizeHeaderValue(subject))
	fromHeader := formatMailAddressHeader(from)
	toParts := make([]string, 0, len(to))
	for _, a := range to {
		toParts = append(toParts, formatMailAddressHeader(a))
	}

	var msg bytes.Buffer
	writeSafeHeader(&msg, "From", fromHeader)
	writeSafeHeader(&msg, "To", strings.Join(toParts, ", "))
	writeSafeHeader(&msg, "Subject", encodedSubject)
	writeSafeHeader(&msg, "Date", now.Format(time.RFC1123Z))
	writeSafeHeader(&msg, "MIME-Version", "1.0")
	writeSafeHeader(&msg, "Content-Type", `text/plain; charset="UTF-8"`)
	writeSafeHeader(&msg, "Content-Transfer-Encoding", "base64")
	msg.WriteString("\r\n")
	writeBase64Wrapped(&msg, []byte(textBody))
	return msg.Bytes()
}

func formatMailAddressHeader(a *mail.Address) string {
	addr := sanitizeHeaderValue(a.Address)
	name := sanitizeHeaderValue(domain.DecodeMailDisplayName(a.Name))
	if name == "" {
		return "<" + addr + ">"
	}
	return mime.BEncoding.Encode("UTF-8", name) + " <" + addr + ">"
}

func writeSafeHeader(buf *bytes.Buffer, key, value string) {
	buf.WriteString(sanitizeHeaderValue(key))
	buf.WriteString(": ")
	buf.WriteString(sanitizeHeaderValue(value))
	buf.WriteString("\r\n")
}

// sanitizeHeaderValue 彻底清除任何 \r / \n / \x00 控制字符，杜绝 SMTP Header CRLF 注入。
func sanitizeHeaderValue(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.TrimSpace(s)
}

func writeBase64Wrapped(buf *bytes.Buffer, data []byte) {
	encoded := base64.StdEncoding.EncodeToString(data)
	const lineLen = 76
	for i := 0; i < len(encoded); i += lineLen {
		end := i + lineLen
		if end > len(encoded) {
			end = len(encoded)
		}
		buf.WriteString(encoded[i:end])
		buf.WriteString("\r\n")
	}
}
