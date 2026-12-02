package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"zblog/internal/domain"
)

const (
	// UserSessionCookieName 是前台注册用户的服务端会话 Cookie 名称（严格与后台 zblog_session 隔离）。
	UserSessionCookieName = "zblog_user_session"
	// UserHintCookieName 是供静态页首屏闲时按需加载用户脚本的非敏感提示 Cookie。
	UserHintCookieName = "zblog_user_hint"
	// UserCSRFHeaderName 是前台受管写接口强制校验的防跨站自定义请求头名。
	UserCSRFHeaderName = "X-Requested-With"
	// UserCSRFHeaderValue 是前台脚本发送的防跨站请求头默认值。
	UserCSRFHeaderValue = "zblog-web"

	maxAuthBodyBytes  = 16 << 10
	maxUserAgentRunes = 256
)

func (h *apiHandler) withUserCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if h.cop != nil {
				if err := h.cop.Check(r); err != nil {
					if h.logger != nil {
						h.logger.Warn("拦截前台跨站伪造写请求", "method", r.Method, "path", r.URL.Path, "origin", r.Header.Get("Origin"), "err", err)
					}
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "跨站请求已被安全策略拦截"})
					return
				}
			}
			if strings.TrimSpace(r.Header.Get(UserCSRFHeaderName)) == "" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "缺少必要的防跨站请求头"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (h *apiHandler) handleAuth(w http.ResponseWriter, r *http.Request, action string) {
	switch action {
	case "me":
		h.handleAuthMe(w, r)
	case "send-code":
		h.handleAuthSendCode(w, r)
	case "register":
		h.handleAuthRegister(w, r)
	case "login":
		h.handleAuthLogin(w, r)
	case "logout":
		h.handleAuthLogout(w, r)
	case "profile":
		h.handleAuthProfile(w, r)
	case "password":
		h.handleAuthPassword(w, r)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "接口不存在"})
	}
}

func (h *apiHandler) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 GET 请求"})
		return
	}
	clientIP := RealIPFromContext(r.Context())
	if !h.authReadLimiter.Allow("auth_me|" + clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
		return
	}
	if h.users == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "用户服务未启用"})
		return
	}

	rawToken := readUserSessionCookie(r)
	res, err := h.users.AuthStatus(r.Context(), rawToken)
	if err != nil {
		h.writeUserError(w, err, "获取当前登录状态失败")
		return
	}
	if !res.Authenticated && hasAnyUserCookie(r) {
		h.clearUserAuthCookies(w)
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *apiHandler) prepareAuthWrite(w http.ResponseWriter, r *http.Request, method string) (string, bool) {
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 " + method + " 请求"})
		return "", false
	}
	clientIP := RealIPFromContext(r.Context())
	if !h.authWriteLimiter.Allow("auth_write|" + clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
		return "", false
	}
	if h.users == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "用户服务未启用"})
		return "", false
	}
	return clientIP, true
}

func (h *apiHandler) handleAuthSendCode(w http.ResponseWriter, r *http.Request) {
	clientIP, ok := h.prepareAuthWrite(w, r, http.MethodPost)
	if !ok {
		return
	}

	var req struct {
		Email string `json:"email"`
	}
	if !decodeStrictJSON(w, r, maxAuthBodyBytes, &req) {
		return
	}

	cooldown, err := h.users.SendRegisterCode(r.Context(), domain.UserSendCodeInput{
		Email:    req.Email,
		ClientIP: clientIP,
	})
	if err != nil {
		h.writeUserError(w, err, "发送验证码失败，请稍后再试")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"sent":             true,
		"cooldown_seconds": cooldown,
		"message":          "验证码已发送至邮箱，10 分钟内有效",
	})
}

func (h *apiHandler) handleAuthRegister(w http.ResponseWriter, r *http.Request) {
	clientIP, ok := h.prepareAuthWrite(w, r, http.MethodPost)
	if !ok {
		return
	}

	var req struct {
		Username string `json:"username"`
		Email    string `json:"email"`
		Code     string `json:"code"`
		Password string `json:"password"`
		Nickname string `json:"nickname"`
	}
	if !decodeStrictJSON(w, r, maxAuthBodyBytes, &req) {
		return
	}

	u, rawToken, expiresAt, err := h.users.Register(r.Context(), domain.UserRegisterInput{
		Username:  req.Username,
		Email:     req.Email,
		Code:      req.Code,
		Password:  req.Password,
		Nickname:  req.Nickname,
		ClientIP:  clientIP,
		UserAgent: truncateRunesExact(strings.TrimSpace(r.UserAgent()), maxUserAgentRunes),
	})
	if err != nil {
		h.writeUserError(w, err, "用户注册失败，请稍后再试")
		return
	}

	h.setUserAuthCookies(w, rawToken, expiresAt)
	writeJSON(w, http.StatusCreated, map[string]any{
		"authenticated": true,
		"user":          u,
	})
}

func (h *apiHandler) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	clientIP, ok := h.prepareAuthWrite(w, r, http.MethodPost)
	if !ok {
		return
	}

	var req struct {
		Account  string `json:"account"`
		Password string `json:"password"`
	}
	if !decodeStrictJSON(w, r, maxAuthBodyBytes, &req) {
		return
	}

	u, rawToken, expiresAt, err := h.users.Login(r.Context(), domain.UserLoginInput{
		Account:   req.Account,
		Password:  req.Password,
		ClientIP:  clientIP,
		UserAgent: truncateRunesExact(strings.TrimSpace(r.UserAgent()), maxUserAgentRunes),
	})
	if err != nil {
		if errors.Is(err, domain.ErrUnauthorized) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "用户名/邮箱或密码错误"})
			return
		}
		if errors.Is(err, domain.ErrForbidden) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "该账号已被禁用，请联系管理员"})
			return
		}
		h.writeUserError(w, err, "登录失败，请稍后再试")
		return
	}

	h.setUserAuthCookies(w, rawToken, expiresAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"user":          u,
	})
}

func (h *apiHandler) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.prepareAuthWrite(w, r, http.MethodPost); !ok {
		return
	}

	if rawToken := readUserSessionCookie(r); rawToken != "" {
		if err := h.users.Logout(r.Context(), rawToken); err != nil && h.logger != nil {
			h.logger.Warn("注销前台用户会话失败", "err", err)
		}
	}
	h.clearUserAuthCookies(w)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": false,
	})
}

func (h *apiHandler) handleAuthProfile(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.prepareAuthWrite(w, r, http.MethodPut); !ok {
		return
	}

	u, ok := h.requireAuthenticatedUser(w, r, "请先登录")
	if !ok {
		return
	}

	var req domain.UserProfileInput
	if !decodeStrictJSON(w, r, maxAuthBodyBytes, &req) {
		return
	}

	updated, err := h.users.UpdateProfile(r.Context(), u.ID, req)
	if err != nil {
		h.handleAuthenticatedUserErr(w, r, err, "更新个人资料失败")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user": updated,
	})
}

func (h *apiHandler) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	clientIP, ok := h.prepareAuthWrite(w, r, http.MethodPut)
	if !ok {
		return
	}

	u, ok := h.requireAuthenticatedUser(w, r, "请先登录")
	if !ok {
		return
	}

	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !decodeStrictJSON(w, r, maxAuthBodyBytes, &req) {
		return
	}

	newToken, expiresAt, err := h.users.ChangePassword(r.Context(), u.ID, domain.UserPasswordInput{
		CurrentPassword: req.CurrentPassword,
		NewPassword:     req.NewPassword,
		UserAgent:       truncateRunesExact(strings.TrimSpace(r.UserAgent()), maxUserAgentRunes),
		ClientIP:        clientIP,
	})
	if err != nil {
		h.handleAuthenticatedUserErr(w, r, err, "修改密码失败")
		return
	}

	h.setUserAuthCookies(w, newToken, expiresAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"updated": true,
		"message": "密码已更新",
	})
}

func (h *apiHandler) handleAuthenticatedUserErr(w http.ResponseWriter, r *http.Request, err error, fallbackMsg string) {
	if errors.Is(err, domain.ErrForbidden) {
		h.clearUserAuthCookies(w)
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "账号已被禁用，请联系管理员",
			"code":  "AUTH_REQUIRED",
		})
		return
	}
	if errors.Is(err, domain.ErrUnauthorized) {
		if hasAnyUserCookie(r) {
			h.clearUserAuthCookies(w)
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "请先登录",
			"code":  "AUTH_REQUIRED",
		})
		return
	}
	h.writeUserError(w, err, fallbackMsg)
}

func (h *apiHandler) requireAuthenticatedUser(w http.ResponseWriter, r *http.Request, unauthMsg string) (*domain.PublicUser, bool) {
	if h.users == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "用户服务未启用"})
		return nil, false
	}

	rawToken := readUserSessionCookie(r)
	if rawToken == "" {
		if hasAnyUserCookie(r) {
			h.clearUserAuthCookies(w)
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error": unauthMsg,
			"code":  "AUTH_REQUIRED",
		})
		return nil, false
	}

	u, err := h.users.Authenticate(r.Context(), rawToken)
	if err != nil {
		if errors.Is(err, domain.ErrForbidden) {
			h.clearUserAuthCookies(w)
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error": "账号已被禁用，请联系管理员",
				"code":  "AUTH_REQUIRED",
			})
			return nil, false
		}
		if errors.Is(err, domain.ErrUnauthorized) {
			if hasAnyUserCookie(r) {
				h.clearUserAuthCookies(w)
			}
			writeJSON(w, http.StatusUnauthorized, map[string]string{
				"error": unauthMsg,
				"code":  "AUTH_REQUIRED",
			})
			return nil, false
		}
		if h.logger != nil {
			h.logger.Error("验证前台用户会话失败", "err", err)
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "验证登录状态失败"})
		return nil, false
	}

	if u == nil {
		if hasAnyUserCookie(r) {
			h.clearUserAuthCookies(w)
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error": unauthMsg,
			"code":  "AUTH_REQUIRED",
		})
		return nil, false
	}
	return u, true
}

func (h *apiHandler) writeUserError(w http.ResponseWriter, err error, fallbackMsg string) {
	var valErr *domain.ValidationError
	if errors.As(err, &valErr) {
		payload := map[string]string{"error": valErr.Message}
		if valErr.Field != "" {
			payload["field"] = valErr.Field
		}
		writeJSON(w, http.StatusBadRequest, payload)
		return
	}
	switch {
	case errors.Is(err, domain.ErrRegistrationClosed):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
	case errors.Is(err, domain.ErrSMTPNotConfigured):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	case errors.Is(err, domain.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": trimSentinelPrefix(err, domain.ErrConflict)})
	case errors.Is(err, domain.ErrRateLimited):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": trimSentinelPrefix(err, domain.ErrRateLimited)})
	case errors.Is(err, domain.ErrValidation):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, domain.ErrUnauthorized):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error(), "code": "AUTH_REQUIRED"})
	case errors.Is(err, domain.ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error(), "code": "AUTH_REQUIRED"})
	case errors.Is(err, domain.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	default:
		if h.logger != nil {
			h.logger.Error("前台用户接口处理失败", "err", err)
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fallbackMsg})
	}
}

func trimSentinelPrefix(err, sentinel error) string {
	msg := err.Error()
	prefix := sentinel.Error() + ": "
	if strings.HasPrefix(msg, prefix) {
		return strings.TrimPrefix(msg, prefix)
	}
	return msg
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "请求体体积过大"})
			return false
		}
		if errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不能为空"})
			return false
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求 JSON 格式非法"})
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体包含多余内容"})
		return false
	}
	return true
}

func readUserSessionCookie(r *http.Request) string {
	cookie, err := r.Cookie(UserSessionCookieName)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cookie.Value)
}

func hasAnyUserCookie(r *http.Request) bool {
	if _, err := r.Cookie(UserSessionCookieName); err == nil {
		return true
	}
	if _, err := r.Cookie(UserHintCookieName); err == nil {
		return true
	}
	return false
}

func (h *apiHandler) isHTTPSCookie() bool {
	return h.cfg != nil && h.cfg.IsHTTPS()
}

func (h *apiHandler) setUserAuthCookies(w http.ResponseWriter, rawToken string, expiresAt time.Time) {
	maxAge := int(time.Until(expiresAt.UTC()).Seconds())
	if maxAge < 0 {
		maxAge = 0
	}
	secure := h.isHTTPSCookie()
	http.SetCookie(w, &http.Cookie{
		Name:     UserSessionCookieName,
		Value:    rawToken,
		Path:     "/",
		Expires:  expiresAt.UTC(),
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     UserHintCookieName,
		Value:    "1",
		Path:     "/",
		Expires:  expiresAt.UTC(),
		MaxAge:   maxAge,
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *apiHandler) clearUserAuthCookies(w http.ResponseWriter) {
	secure := h.isHTTPSCookie()
	http.SetCookie(w, &http.Cookie{
		Name:     UserSessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     UserHintCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}
