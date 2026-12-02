package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"zblog/internal/domain"
)

const maxJSONBodyBytes = 2 << 20 // 2 MiB

// buildFeedback 封装写操作后的静态化构建状态反馈。
type buildFeedback struct {
	Triggered bool                `json:"triggered"`
	Kind      domain.BuildKind    `json:"kind,omitempty"`
	Synced    bool                `json:"synced"`
	Message   string              `json:"message"`
	Error     string              `json:"error,omitempty"`
	Status    *domain.BuildStatus `json:"status,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error": msg,
	})
}

func writeFieldError(w http.ResponseWriter, status int, field, msg string) {
	payload := map[string]any{
		"error": msg,
	}
	if field != "" {
		payload["field"] = field
	}
	writeJSON(w, status, payload)
}

// writeDomainError 将领域层哨兵错误与校验错误统一映射为准确 HTTP 状态码与中文提示。
func writeDomainError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	var valErr *domain.ValidationError
	if errors.As(err, &valErr) {
		writeFieldError(w, http.StatusBadRequest, valErr.Field, valErr.Message)
		return
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "请求体体积超过上限")
		return
	}
	switch {
	case errors.Is(err, domain.ErrReservedSlug):
		writeFieldError(w, http.StatusBadRequest, "slug", err.Error())
	case errors.Is(err, domain.ErrValidation):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, "请求的资源不存在")
	case errors.Is(err, domain.ErrForbidden):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, domain.ErrConflict):
		writeError(w, http.StatusConflict, "数据发生唯一性冲突（名称或 Slug 已被占用）")
	case errors.Is(err, domain.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, domain.ErrRateLimited):
		writeError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, domain.ErrSetupCompleted):
		writeError(w, http.StatusNotFound, "系统已完成初始化")
	case errors.Is(err, domain.ErrAINotConfigured):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, domain.ErrImageTooLarge):
		writeError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, domain.ErrInvalidMedia):
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "服务器内部错误，请稍后重试")
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	body := http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(body)
	if err := dec.Decode(dst); err != nil {
		var valErr *domain.ValidationError
		if errors.As(err, &valErr) {
			return valErr
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return maxErr
		}
		if errors.Is(err, io.EOF) {
			return domain.NewValidationError("body", "请求体不能为空")
		}
		return domain.NewValidationError("body", "JSON 格式非法")
	}
	return nil
}

func parseIDParam(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(r.PathValue(name))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, domain.NewValidationError(name, "无效的资源 ID")
	}
	return id, nil
}

func parseIntQuery(r *http.Request, key string, fallback, minVal, maxVal int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	if v < minVal {
		return minVal
	}
	if maxVal > 0 && v > maxVal {
		return maxVal
	}
	return v
}

// triggerBuildWithFeedback 投递 SSG 构建事件并最多同步等待 2 秒，超时则转入后台异步继续执行而不阻塞保存结果。
func (h *Handler) triggerBuildWithFeedback(ctx context.Context, ev domain.BuildEvent) buildFeedback {
	if ev.RequestedAt.IsZero() {
		ev.RequestedAt = h.nowFn().UTC()
	}
	err := h.ssg.Trigger(ctx, ev, h.buildWait)
	st := h.ssg.Status()
	fb := buildFeedback{
		Triggered: true,
		Kind:      ev.Kind,
		Status:    &st,
	}
	if err == nil {
		fb.Synced = true
		if ev.Kind == domain.BuildKindPatch {
			fb.Message = fmt.Sprintf("已保存并增量静态化完成（%d ms）", st.LastDurationMS)
		} else {
			fb.Message = fmt.Sprintf("已保存并全量静态化完成（%d ms）", st.LastDurationMS)
		}
		return fb
	}
	if errors.Is(err, context.DeadlineExceeded) {
		fb.Synced = false
		fb.Message = "已保存，静态化构建正在后台异步执行"
		return fb
	}
	h.logger.Warn("静态化触发返回错误", "kind", ev.Kind, "reason", ev.Reason, "err", err)
	fb.Error = err.Error()
	fb.Message = "数据已保存，但静态化构建出现告警，请前往概览页查看并重试"
	return fb
}

// generateDeterministicSlug 将任意名称安全转为满足 domain.ValidateSlug 的短路径；含非 ASCII 字符时附加确定性短哈希防冲突。
func generateDeterministicSlug(name, prefix string) string {
	trimmed := strings.TrimSpace(name)
	var b strings.Builder
	hasNonASCII := false
	prevDash := false

	for _, r := range strings.ToLower(trimmed) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r > unicode.MaxASCII:
			hasNonASCII = true
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		default:
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	asciiPart := strings.Trim(b.String(), "-")
	if !hasNonASCII && asciiPart != "" {
		if len(asciiPart) > 120 {
			asciiPart = strings.TrimRight(asciiPart[:120], "-")
		}
		if domain.ValidateSlug(asciiPart) == nil {
			return asciiPart
		}
	}

	sum := sha256.Sum256([]byte(strings.ToLower(trimmed)))
	hash8 := hex.EncodeToString(sum[:4])
	if asciiPart != "" {
		if len(asciiPart) > 100 {
			asciiPart = strings.TrimRight(asciiPart[:100], "-")
		}
		return asciiPart + "-" + hash8
	}
	if prefix == "" {
		prefix = "item"
	}
	return prefix + "-" + hash8
}

// validateHTTPURL 复用 domain.ValidateHTTPURL 校验外部 http(s) 网址，并拒绝可能破坏 CSP 的 host 特殊字符或 IPv6 Zone。
func validateHTTPURL(field, raw string, allowEmpty bool) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		if allowEmpty {
			return nil
		}
		return domain.NewValidationError(field, "网址不能为空")
	}
	if err := domain.ValidateHTTPURL(field, s); err != nil {
		return err
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return domain.NewValidationError(field, "网址格式非法")
	}
	if strings.ContainsAny(u.Host, ";,% \t\r\n\"'") {
		return domain.NewValidationError(field, "网址主机名包含非法分隔或空白字符")
	}
	return nil
}

// validateAssetURL 校验图片或图标路径，允许留空、站内相对路径 /... 或 http(s):// 外链。
func validateAssetURL(field, raw string) error {
	return domain.ValidateMediaOrHTTPURL(field, raw)
}
