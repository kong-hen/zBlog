package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	stdhtml "html"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"zblog/internal/domain"
)

type telegramSendRequest struct {
	ChatID                string `json:"chat_id"`
	Text                  string `json:"text"`
	ParseMode             string `json:"parse_mode"`
	DisableWebPagePreview bool   `json:"disable_web_page_preview"`
}

type telegramSendResponse struct {
	OK          bool   `json:"ok"`
	ErrorCode   int    `json:"error_code"`
	Description string `json:"description"`
}

func (s *Service) sendTelegram(ctx context.Context, cfg domain.TelegramConfig, payload domain.NotifyEventPayload) error {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if base == "" {
		base = defaultTelegramBaseURL
	}
	endpoint := base + "/bot" + url.PathEscape(cfg.BotToken) + "/sendMessage"

	reqBody, err := json.Marshal(telegramSendRequest{
		ChatID:                cfg.ChatID,
		Text:                  formatTelegramHTML(payload),
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	})
	if err != nil {
		return fmt.Errorf("编码 Telegram 请求失败: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return errorsSanitizedTelegram("构造 Telegram 请求失败", err, cfg.BotToken)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return errorsSanitizedTelegram("请求 Telegram 接口失败", err, cfg.BotToken)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseReadBytes))
	if err != nil {
		return fmt.Errorf("读取 Telegram 响应失败: %w", err)
	}

	var parsed telegramSendResponse
	if json.Unmarshal(body, &parsed) == nil {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && parsed.OK {
			return nil
		}
		if strings.TrimSpace(parsed.Description) != "" {
			return fmt.Errorf("Telegram 推送失败（HTTP %d）: %s", resp.StatusCode, parsed.Description)
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Telegram 推送返回异常状态码 HTTP %d", resp.StatusCode)
	}
	return fmt.Errorf("Telegram 响应未返回 ok=true")
}

// formatTelegramHTML 以 HTML 模式安全转义拼装 Telegram 消息正文，防止访客评论破坏标签或注入。
func formatTelegramHTML(payload domain.NotifyEventPayload) string {
	var b strings.Builder
	b.WriteString("<b>[")
	b.WriteString(stdhtml.EscapeString(eventLabel(payload.Event)))
	b.WriteString("] ")
	b.WriteString(stdhtml.EscapeString(strings.TrimSpace(payload.Title)))
	b.WriteString("</b>")

	if author := strings.TrimSpace(payload.Author); author != "" {
		b.WriteString("\n<b>作者：</b>")
		b.WriteString(stdhtml.EscapeString(author))
	}
	if len(payload.Meta) > 0 {
		keys := sortedMapKeys(payload.Meta)
		for _, k := range keys {
			v := strings.TrimSpace(payload.Meta[k])
			if v == "" {
				continue
			}
			b.WriteString("\n<b>")
			b.WriteString(stdhtml.EscapeString(k))
			b.WriteString("：</b>")
			b.WriteString(stdhtml.EscapeString(v))
		}
	}
	if summary := strings.TrimSpace(payload.Summary); summary != "" {
		b.WriteString("\n\n")
		b.WriteString(stdhtml.EscapeString(summary))
	}
	if link := strings.TrimSpace(payload.URL); link != "" {
		b.WriteString("\n\n链接：")
		b.WriteString(stdhtml.EscapeString(link))
	}
	if !payload.OccurredAt.IsZero() {
		b.WriteString("\n时间：")
		b.WriteString(payload.OccurredAt.Local().Format(time.DateTime))
	}
	return b.String()
}

func errorsSanitizedTelegram(prefix string, err error, token string) error {
	msg := err.Error()
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "***")
	}
	return fmt.Errorf("%s: %s", prefix, msg)
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
