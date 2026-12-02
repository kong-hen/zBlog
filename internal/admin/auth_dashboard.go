package admin

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"zblog/internal/domain"
)

func (h *Handler) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	hasAdmin, err := h.store.HasAdminUser(r.Context())
	if err != nil {
		h.logger.Error("检查管理员初始化状态失败", "err", err)
		writeError(w, http.StatusInternalServerError, "无法读取初始化状态")
		return
	}

	user, authenticated := h.authenticateRequest(r)
	username := ""
	if authenticated && user != nil {
		username = user.Username
	}

	kv, err := h.store.GetSettings(r.Context())
	if err != nil {
		kv = map[string]string{}
	}
	siteCfg := domain.ParseSiteConfig(kv, h.cfg.SiteURL)

	aiConfigured := false
	if authenticated {
		aiView := h.resolveAISettingsView(r.Context(), kv)
		aiConfigured = aiView.Enabled
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"setup_required": !hasAdmin,
		"authenticated":  authenticated,
		"username":       username,
		"insecure_http":  !h.cfg.IsHTTPS(),
		"ai_configured":  aiConfigured,
		"site_url":       h.cfg.SiteURL,
		"admin_path":     h.adminPath,
		"max_upload_mb":  h.cfg.MaxUploadMB,
		"theme_color":    siteCfg.ThemeColor,
		"theme_palette":  domain.DeriveThemePalette(siteCfg.ThemeColor),
	})
}

type setupRequest struct {
	Username     string `json:"username"`
	Password     string `json:"password"`
	SiteTitle    string `json:"site_title"`
	SiteSubtitle string `json:"site_subtitle"`
	AuthorName   string `json:"author_name"`
}

func (h *Handler) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	hasAdmin, err := h.store.HasAdminUser(r.Context())
	if err != nil {
		h.logger.Error("检查初始化状态失败", "err", err)
		writeError(w, http.StatusInternalServerError, "系统状态读取失败")
		return
	}
	// 建号完成后该接口永久关闭并返回 404（设计规范 7.4）。
	if hasAdmin {
		writeError(w, http.StatusNotFound, "系统已完成初始化")
		return
	}

	var req setupRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}

	username := strings.TrimSpace(req.Username)
	if l := utf8.RuneCountInString(username); l < 3 || l > 32 || strings.ContainsAny(username, " \t\r\n") {
		writeFieldError(w, http.StatusBadRequest, "username", "用户名须为 3–32 位不含空白的字符")
		return
	}
	if l := len(req.Password); l < 8 || l > 128 {
		writeFieldError(w, http.StatusBadRequest, "password", "密码长度须在 8–128 位之间")
		return
	}

	hash, err := h.auth.HashPassword(req.Password)
	if err != nil {
		h.logger.Error("初始化哈希管理员密码失败", "err", err)
		writeError(w, http.StatusInternalServerError, "密码加密处理失败")
		return
	}

	user, err := h.store.CreateAdminUser(r.Context(), username, hash)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	// 若向导附带基础站点信息，顺带写入配置并触发 L2 静态化刷新。
	initSettings := make(map[string]string)
	if t := strings.TrimSpace(req.SiteTitle); t != "" {
		initSettings[domain.SettingSiteTitle] = t
	}
	if sub := strings.TrimSpace(req.SiteSubtitle); sub != "" {
		initSettings[domain.SettingSiteSubtitle] = sub
	}
	if author := strings.TrimSpace(req.AuthorName); author != "" {
		initSettings[domain.SettingAuthorName] = author
	}
	if len(initSettings) > 0 {
		if err := h.store.SetSettings(r.Context(), initSettings); err != nil {
			h.logger.Warn("初始化写入站点基础设置失败", "err", err)
		} else {
			_ = h.ssg.Trigger(r.Context(), domain.BuildEvent{
				Kind:        domain.BuildKindFull,
				Reason:      "首次初始化向导更新站点信息",
				RequestedAt: h.nowFn().UTC(),
			}, h.buildWait)
		}
	}
	if h.users != nil {
		if _, err := h.users.EnsureAuthorUserFromAdmin(r.Context(), user.Username); err != nil {
			h.logger.Warn("初始化向导自动创建博主前台账号失败", "err", err)
		}
	}

	clientIP := h.realIPFn(r)
	rawToken, expiresAt, err := h.auth.Login(r.Context(), user.Username, req.Password, r.UserAgent(), clientIP)
	if err != nil {
		h.logger.Error("初始化自动登录失败", "err", err)
		writeJSON(w, http.StatusCreated, map[string]any{
			"username":      user.Username,
			"authenticated": false,
		})
		return
	}
	h.setSessionCookie(w, rawToken, expiresAt)
	writeJSON(w, http.StatusCreated, map[string]any{
		"username":      user.Username,
		"authenticated": true,
		"expires_at":    expiresAt.UTC().Format(time.RFC3339),
	})
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (h *Handler) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	hasAdmin, err := h.store.HasAdminUser(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "无法检查管理员状态")
		return
	}
	if !hasAdmin {
		writeError(w, http.StatusConflict, "系统尚未初始化，请先完成首次初始化向导")
		return
	}

	var req loginRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, "请输入用户名和密码")
		return
	}

	clientIP := h.realIPFn(r)
	rawToken, expiresAt, err := h.auth.Login(r.Context(), username, req.Password, r.UserAgent(), clientIP)
	if err != nil {
		if errors.Is(err, domain.ErrUnauthorized) {
			writeError(w, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		writeDomainError(w, err)
		return
	}

	h.setSessionCookie(w, rawToken, expiresAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"username":      username,
		"authenticated": true,
		"expires_at":    expiresAt.UTC().Format(time.RFC3339),
	})
}

func (h *Handler) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(SessionCookieName); err == nil && strings.TrimSpace(cookie.Value) != "" {
		if err := h.auth.Logout(r.Context(), cookie.Value); err != nil {
			h.logger.Warn("注销服务端会话失败", "err", err)
		}
	}
	h.clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": false,
	})
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

func (h *Handler) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	user := currentAdminUser(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "未授权访问")
		return
	}

	var req changePasswordRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	if req.CurrentPassword == "" {
		writeFieldError(w, http.StatusBadRequest, "current_password", "请输入当前密码")
		return
	}
	if l := len(req.NewPassword); l < 8 || l > 128 {
		writeFieldError(w, http.StatusBadRequest, "new_password", "新密码长度须在 8–128 位之间")
		return
	}

	h.pwdMu.Lock()
	defer h.pwdMu.Unlock()

	// 纯账号维度锁定，防止被盗管理员会话从多 IP 并发爆破当前密码。
	rateKey := fmt.Sprintf("admin-pwd:%d", user.ID)
	if err := h.pwdLimiter.Check(rateKey); err != nil {
		writeDomainError(w, err)
		return
	}

	stored, err := h.store.GetAdminByID(r.Context(), user.ID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	ok, err := h.auth.VerifyPassword(req.CurrentPassword, stored.PasswordHash)
	if err != nil || !ok {
		h.pwdLimiter.RecordFailure(rateKey)
		writeFieldError(w, http.StatusBadRequest, "current_password", "当前密码不正确")
		return
	}
	h.pwdLimiter.Clear(rateKey)

	newHash, err := h.auth.HashPassword(req.NewPassword)
	if err != nil {
		h.logger.Error("加密新密码失败", "err", err)
		writeError(w, http.StatusInternalServerError, "新密码处理失败")
		return
	}
	// UpdateAdminPassword 在同一事务内吊销全部既有会话。
	if err := h.store.UpdateAdminPassword(r.Context(), user.ID, newHash); err != nil {
		writeDomainError(w, err)
		return
	}
	if h.users != nil {
		if err := h.users.RevokeAuthorSessions(r.Context()); err != nil {
			h.logger.Warn("吊销博主前台账号会话失败", "err", err)
		}
	}
	h.clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{
		"relogin_required": true,
		"message":          "密码已修改并注销全部会话，请重新登录",
	})
}

func (h *Handler) handleDashboard(w http.ResponseWriter, r *http.Request) {
	stats, err := h.store.GetDashboardStats(r.Context())
	if err != nil {
		h.logger.Error("读取概览统计失败", "err", err)
		writeError(w, http.StatusInternalServerError, "读取概览统计失败")
		return
	}

	recentPage, err := h.store.ListPosts(r.Context(), domain.PostFilter{
		Page:     1,
		PageSize: 5,
	})
	if err != nil {
		h.logger.Error("读取最近文章失败", "err", err)
		writeError(w, http.StatusInternalServerError, "读取最近文章失败")
		return
	}
	recent := recentPage.Items
	if recent == nil {
		recent = []domain.Post{}
	}

	aiView := h.resolveAISettingsView(r.Context(), nil)
	buildStatus := h.ssg.Status()

	h.flushTrafficBestEffort(r.Context())
	todayDay := h.nowFn().In(h.analyticsLocation()).Format("2006-01-02")
	trafficToday, trafficErr := h.store.GetTrafficTodaySummary(r.Context(), todayDay)
	if trafficErr != nil {
		h.logger.Warn("读取今日流量摘要失败", "err", trafficErr)
		trafficToday = domain.TrafficTodaySummary{Day: todayDay}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"stats":         stats,
		"traffic_today": trafficToday,
		"build":         buildStatus,
		"recent_posts":  recent,
		"site_url":      h.cfg.SiteURL,
		"ai_configured": aiView.Enabled,
	})
}

func (h *Handler) handleSSGRebuild(w http.ResponseWriter, r *http.Request) {
	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "后台手动全量重新生成",
		RequestedAt: h.nowFn().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"build": fb,
	})
}
