package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"zblog/internal/domain"
)

type weComMarkdownRequest struct {
	MsgType  string `json:"msgtype"`
	Markdown struct {
		Content string `json:"content"`
	} `json:"markdown"`
}

type weComResponse struct {
	ErrCode *int   `json:"errcode"`
	ErrMsg  string `json:"errmsg"`
}

func (s *Service) sendWeCom(ctx context.Context, cfg domain.WeComConfig, payload domain.NotifyEventPayload) error {
	var bodyObj weComMarkdownRequest
	bodyObj.MsgType = "markdown"
	bodyObj.Markdown.Content = formatWeComMarkdown(payload)

	reqBody, err := json.Marshal(bodyObj)
	if err != nil {
		return fmt.Errorf("编码企业微信消息失败: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.WebhookURL, bytes.NewReader(reqBody))
	if err != nil {
		return sanitizeWeComErr("构造企业微信请求失败", err, cfg.WebhookURL)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return sanitizeWeComErr("请求企业微信机器人失败", err, cfg.WebhookURL)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseReadBytes))
	if err != nil {
		return fmt.Errorf("读取企业微信响应失败: %w", err)
	}

	var parsed weComResponse
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.ErrCode != nil {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && *parsed.ErrCode == 0 {
			return nil
		}
		return fmt.Errorf("企业微信推送失败（errcode=%d）: %s", *parsed.ErrCode, strings.TrimSpace(parsed.ErrMsg))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("企业微信推送返回异常状态码 HTTP %d", resp.StatusCode)
	}
	return fmt.Errorf("企业微信返回无法解析的响应内容")
}

func formatWeComMarkdown(payload domain.NotifyEventPayload) string {
	var b strings.Builder
	b.WriteString("### ")
	b.WriteString(eventLabel(payload.Event))
	b.WriteString("\n> **标题**：")
	b.WriteString(escapeWeComInline(payload.Title))

	if author := strings.TrimSpace(payload.Author); author != "" {
		b.WriteString("\n> **作者**：")
		b.WriteString(escapeWeComInline(author))
	}
	if len(payload.Meta) > 0 {
		for _, k := range sortedMapKeys(payload.Meta) {
			v := strings.TrimSpace(payload.Meta[k])
			if v == "" {
				continue
			}
			b.WriteString("\n> **")
			b.WriteString(escapeWeComInline(k))
			b.WriteString("**：")
			b.WriteString(escapeWeComInline(v))
		}
	}
	if summary := strings.TrimSpace(payload.Summary); summary != "" {
		b.WriteString("\n\n")
		b.WriteString(escapeWeComBody(summary))
	}
	if link := strings.TrimSpace(payload.URL); link != "" {
		b.WriteString("\n\n[查看详情](")
		b.WriteString(escapeWeComLink(link))
		b.WriteByte(')')
	}
	if !payload.OccurredAt.IsZero() {
		b.WriteString("\n\n<font color=\"comment\">")
		b.WriteString(payload.OccurredAt.Local().Format(time.DateTime))
		b.WriteString("</font>")
	}
	return b.String()
}

var wecomMarkdownReplacer = strings.NewReplacer(
	`[`, `\[`,
	`]`, `\]`,
	`<`, `&lt;`,
	`>`, `&gt;`,
	"`", "\\`",
)

func escapeWeComInline(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return wecomMarkdownReplacer.Replace(strings.TrimSpace(s))
}

func escapeWeComBody(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return wecomMarkdownReplacer.Replace(strings.TrimSpace(s))
}

func escapeWeComLink(s string) string {
	return strings.NewReplacer("\r", "", "\n", "", "(", "%28", ")", "%29", " ", "%20").Replace(strings.TrimSpace(s))
}

func sanitizeWeComErr(prefix string, err error, webhookURL string) error {
	msg := err.Error()
	if webhookURL != "" {
		msg = strings.ReplaceAll(msg, webhookURL, "***")
		if u, parseErr := url.Parse(webhookURL); parseErr == nil {
			u.Scheme = strings.ToLower(u.Scheme)
			u.Host = strings.ToLower(u.Host)
			u.Fragment = ""
			msg = strings.ReplaceAll(msg, u.String(), "***")
			if key := u.Query().Get("key"); key != "" {
				msg = strings.ReplaceAll(msg, key, "***")
				msg = strings.ReplaceAll(msg, url.QueryEscape(key), "***")
			}
		}
	}
	return fmt.Errorf("%s: %s", prefix, msg)
}
