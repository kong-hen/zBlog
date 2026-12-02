package admin

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"zblog/internal/domain"
)

const defaultNotifyTestTimeout = 15 * time.Second

func (h *Handler) ensureNotifierEnabled(w http.ResponseWriter) bool {
	if h.notifier == nil {
		writeError(w, http.StatusServiceUnavailable, "通知服务尚未启用")
		return false
	}
	return true
}

// smtpInputPayload 严格兼容 domain.SMTPConfig 标准字段，同时支持发件人名称/邮箱与加密模式友好入参。
type smtpInputPayload struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	From      string `json:"from"`
	FromEmail string `json:"from_email"`
	FromName  string `json:"from_name"`
	To        string `json:"to"`
	ToEmail   string `json:"to_email"`
	UseTLS    *bool  `json:"use_tls"`
	TLSMode   string `json:"tls_mode"`
}

type notificationChannelRequest struct {
	Name     string                   `json:"name"`
	Type     domain.NotifyChannelType `json:"type"`
	Enabled  *bool                    `json:"enabled"`
	Events   []domain.NotifyEventType `json:"events"`
	Telegram *domain.TelegramConfig   `json:"telegram,omitempty"`
	WeCom    *domain.WeComConfig      `json:"wecom,omitempty"`
	SMTP     *smtpInputPayload        `json:"smtp,omitempty"`
}

func (r notificationChannelRequest) toDomainInput() (domain.NotificationChannelInput, error) {
	chType := domain.NotifyChannelType(strings.TrimSpace(string(r.Type)))
	if err := domain.ValidateNotifyChannelType(chType); err != nil {
		return domain.NotificationChannelInput{}, err
	}
	if err := domain.ValidateNotifyEvents(r.Events); err != nil {
		return domain.NotificationChannelInput{}, err
	}

	enabled := true
	if r.Enabled != nil {
		enabled = *r.Enabled
	}

	input := domain.NotificationChannelInput{
		Name:    strings.TrimSpace(r.Name),
		Type:    chType,
		Enabled: enabled,
		Events:  r.Events,
	}

	switch chType {
	case domain.NotifyChannelTelegram:
		if r.Telegram != nil {
			tg := *r.Telegram
			tg.BotToken = strings.TrimSpace(tg.BotToken)
			tg.ChatID = strings.TrimSpace(tg.ChatID)
			tg.APIBaseURL = strings.TrimSpace(tg.APIBaseURL)
			input.Telegram = &tg
		}
	case domain.NotifyChannelWeCom:
		if r.WeCom != nil {
			wc := *r.WeCom
			wc.WebhookURL = strings.TrimSpace(wc.WebhookURL)
			input.WeCom = &wc
		}
	case domain.NotifyChannelSMTP:
		if r.SMTP != nil {
			from := strings.TrimSpace(r.SMTP.From)
			fromEmail := strings.TrimSpace(r.SMTP.FromEmail)
			fromName := domain.DecodeMailDisplayName(r.SMTP.FromName)
			if fromEmail != "" {
				if fromName != "" {
					from = (&mail.Address{Name: fromName, Address: fromEmail}).String()
				} else {
					from = fromEmail
				}
			}
			to := strings.TrimSpace(r.SMTP.To)
			if to == "" {
				to = strings.TrimSpace(r.SMTP.ToEmail)
			}
			port := r.SMTP.Port
			if port <= 0 {
				port = 465
			}
			tlsMode := strings.ToLower(strings.TrimSpace(r.SMTP.TLSMode))
			switch tlsMode {
			case "":
				if r.SMTP.UseTLS != nil && !*r.SMTP.UseTLS {
					tlsMode = "none"
				} else {
					tlsMode = "auto"
				}
			case "auto", "ssl", "starttls", "none":
			default:
				return domain.NotificationChannelInput{}, domain.NewValidationError("tls_mode", "SMTP 加密模式仅支持 auto、ssl、starttls 或 none")
			}
			useTLS := tlsMode != "none"
			if r.SMTP.UseTLS != nil && r.SMTP.TLSMode == "" {
				useTLS = *r.SMTP.UseTLS
			}
			input.SMTP = &domain.SMTPConfig{
				Host:     strings.TrimSpace(r.SMTP.Host),
				Port:     port,
				Username: strings.TrimSpace(r.SMTP.Username),
				Password: r.SMTP.Password,
				From:     from,
				To:       to,
				UseTLS:   useTLS,
				TLSMode:  tlsMode,
			}
		}
	}

	return input, nil
}

func (h *Handler) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	if !h.ensureNotifierEnabled(w) {
		return
	}
	views, err := h.notifier.ListViews(r.Context())
	if err != nil {
		h.logger.Error("读取通知渠道列表失败", "err", err)
		writeError(w, http.StatusInternalServerError, "读取通知渠道失败")
		return
	}
	if views == nil {
		views = []domain.NotificationChannelView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": views,
	})
}

func (h *Handler) handleCreateNotification(w http.ResponseWriter, r *http.Request) {
	if !h.ensureNotifierEnabled(w) {
		return
	}
	var req notificationChannelRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	input, err := req.toDomainInput()
	if err != nil {
		writeDomainError(w, err)
		return
	}

	view, err := h.notifier.Create(r.Context(), input)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"channel": view,
	})
}

func (h *Handler) handleUpdateNotification(w http.ResponseWriter, r *http.Request) {
	if !h.ensureNotifierEnabled(w) {
		return
	}
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	var req notificationChannelRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	input, err := req.toDomainInput()
	if err != nil {
		writeDomainError(w, err)
		return
	}

	view, err := h.notifier.Update(r.Context(), id, input)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"channel": view,
	})
}

func (h *Handler) handleDeleteNotification(w http.ResponseWriter, r *http.Request) {
	if !h.ensureNotifierEnabled(w) {
		return
	}
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	if err := h.notifier.Delete(r.Context(), id); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true,
	})
}

func (h *Handler) handleTestNotification(w http.ResponseWriter, r *http.Request) {
	if !h.ensureNotifierEnabled(w) {
		return
	}
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), defaultNotifyTestTimeout)
	defer cancel()

	if err := h.notifier.TestChannel(ctx, id); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeDomainError(w, err)
			return
		}
		var valErr *domain.ValidationError
		if errors.As(err, &valErr) {
			writeDomainError(w, err)
			return
		}
		msg := strings.TrimSpace(err.Error())
		if msg == "" {
			msg = "测试通知发送失败，请检查渠道凭据与网络连通性"
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":    false,
			"error": msg,
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "测试通知已发送成功",
	})
}
