package admin

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"zblog/internal/auth"
	"zblog/internal/config"
	"zblog/internal/domain"
	adminassets "zblog/web/admin"
)

const (
	// SessionCookieName 是管理后台管理员会话 Cookie 名称。
	SessionCookieName = "zblog_session"
	// CSRFHeaderName 是受管写接口强制校验的防跨站自定义请求头名。
	CSRFHeaderName = "X-Requested-With"
	// CSRFHeaderValue 是管理后台前端发送的防跨站请求头默认值。
	CSRFHeaderValue = "zblog-admin"

	defaultBuildWaitTimeout = 2 * time.Second
	defaultAIRequestTimeout = 20 * time.Second
	defaultAIRateLimitMax   = 10
	defaultAIRateLimitWin   = time.Minute
)

type ctxKeyAdminUser struct{}

// Dependencies 注入管理后台运行所需的全部领域接口与配置，严格解耦具体实现包。
type Dependencies struct {
	Config           *config.Config
	Store            domain.Store
	Auth             domain.AuthManager
	Markdown         domain.MarkdownRenderer
	Media            domain.MediaManager
	SSG              domain.SSGEngine
	Renderer         domain.ThemeRenderer
	AI               domain.AISuggester
	Cipher           domain.SecretCipher
	Comments         domain.CommentService
	Notifier         domain.NotificationService
	Users            domain.UserService
	EmailSender      domain.EmailSender
	Traffic          domain.TrafficCollector
	Logger           *slog.Logger
	RealIP           func(*http.Request) string
	BuildWaitTimeout time.Duration
	Now              func() time.Time
}

// Handler 封装管理后台完整 HTTP 路由、安全防线、REST API、草稿预览与静态界面服务。
type Handler struct {
	cfg         *config.Config
	store       domain.Store
	auth        domain.AuthManager
	markdown    domain.MarkdownRenderer
	media       domain.MediaManager
	ssg         domain.SSGEngine
	renderer    domain.ThemeRenderer
	ai          domain.AISuggester
	cipher      domain.SecretCipher
	comments    domain.CommentService
	notifier    domain.NotificationService
	users       domain.UserService
	emailSender domain.EmailSender
	traffic     domain.TrafficCollector
	logger                 *slog.Logger
	realIPFn               func(*http.Request) string
	onRealIPHeaderChange   func(string)
	onTrustedProxiesChange func(string)
	onSiteSettingsChange   func(domain.SiteConfig)
	buildWait              time.Duration
	nowFn       func() time.Time
	adminPath   string
	indexTmpl   string
	assetFS     fs.FS
	cop         *http.CrossOriginProtection
	aiLimiter   *slidingWindowLimiter
	pwdLimiter  *auth.LoginRateLimiter
	pwdMu       sync.Mutex
	mux         *http.ServeMux
}

// NewHandler 构造并校验管理后台 HTTP Handler。
// 该 Handler 同时兼容外层原样透传 {ZBLOG_ADMIN_PATH}/* 或经 http.StripPrefix 剥离前缀后的路径。
func NewHandler(deps Dependencies) (*Handler, error) {
	if deps.Config == nil {
		return nil, errors.New("admin: 缺少运行配置 Config")
	}
	if deps.Store == nil {
		return nil, errors.New("admin: 缺少存储依赖 Store")
	}
	if deps.Auth == nil {
		return nil, errors.New("admin: 缺少认证依赖 AuthManager")
	}
	if deps.Markdown == nil {
		return nil, errors.New("admin: 缺少 Markdown 渲染器依赖")
	}
	if deps.Media == nil {
		return nil, errors.New("admin: 缺少媒体管理器依赖")
	}
	if deps.SSG == nil {
		return nil, errors.New("admin: 缺少静态化引擎依赖 SSGEngine")
	}
	if deps.Renderer == nil {
		return nil, errors.New("admin: 缺少主题渲染器依赖 ThemeRenderer")
	}

	adminPath, err := domain.NormalizeAdminPath(deps.Config.AdminPath)
	if err != nil {
		return nil, fmt.Errorf("admin: 非法后台路径: %w", err)
	}

	indexBytes, err := fs.ReadFile(adminassets.FS, "index.html")
	if err != nil {
		return nil, fmt.Errorf("admin: 读取嵌入式 index.html 失败: %w", err)
	}
	subAssets, err := fs.Sub(adminassets.FS, "assets")
	if err != nil {
		return nil, fmt.Errorf("admin: 初始化嵌入式静态资源失败: %w", err)
	}

	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	waitTimeout := deps.BuildWaitTimeout
	if waitTimeout <= 0 {
		waitTimeout = defaultBuildWaitTimeout
	}
	realIPFn := deps.RealIP
	if realIPFn == nil {
		cfgCopy := deps.Config
		realIPFn = func(r *http.Request) string {
			return extractRealIP(cfgCopy, r)
		}
	}

	var trustedOrigins []string
	if deps.Config != nil && strings.TrimSpace(deps.Config.SiteURL) != "" {
		trustedOrigins = append(trustedOrigins, deps.Config.SiteURL)
	}
	cop, copErr := auth.NewCrossOriginProtection(auth.CSRFOptions{
		TrustedOrigins: trustedOrigins,
	})
	if copErr != nil {
		logger.Warn("初始化后台 CSRF 可信源保护失败，回退默认同源策略", "err", copErr)
		cop = http.NewCrossOriginProtection()
	}

	h := &Handler{
		cfg:         deps.Config,
		store:       deps.Store,
		auth:        deps.Auth,
		markdown:    deps.Markdown,
		media:       deps.Media,
		ssg:         deps.SSG,
		renderer:    deps.Renderer,
		ai:          deps.AI,
		cipher:      deps.Cipher,
		comments:    deps.Comments,
		notifier:    deps.Notifier,
		users:       deps.Users,
		emailSender: deps.EmailSender,
		traffic:     deps.Traffic,
		logger:      logger,
		realIPFn:    realIPFn,
		buildWait:   waitTimeout,
		nowFn:       nowFn,
		adminPath:   adminPath,
		indexTmpl:   string(indexBytes),
		assetFS:     subAssets,
		cop:         cop,
		aiLimiter:   newSlidingWindowLimiter(defaultAIRateLimitMax, defaultAIRateLimitWin, nowFn),
		pwdLimiter:  auth.NewLoginRateLimiter(auth.RateLimitOptions{Now: nowFn, Logger: logger}),
		mux:         http.NewServeMux(),
	}

	h.registerRoutes()
	return h, nil
}

// SetOnRealIPHeaderChange 注册用户真实 IP 请求头变更回调，用于在保存系统设置后通知前端服务器热更新。
func (h *Handler) SetOnRealIPHeaderChange(fn func(string)) {
	if h == nil {
		return
	}
	h.onRealIPHeaderChange = fn
}

// SetOnTrustedProxiesChange 注册信任反代 CIDR 变更回调，用于在保存系统设置后通知前端服务器热更新。
func (h *Handler) SetOnTrustedProxiesChange(fn func(string)) {
	if h == nil {
		return
	}
	h.onTrustedProxiesChange = fn
}

// SetOnSiteSettingsChange 注册站点配置更新回调，用于在保存站点设置后通知前端服务器热更新 CSP 策略等配置。
func (h *Handler) SetOnSiteSettingsChange(fn func(domain.SiteConfig)) {
	if h == nil {
		return
	}
	h.onSiteSettingsChange = fn
}

// ServeHTTP 实现 http.Handler，统一注入后台安全头、规范前缀并分发至内部路由。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 全局后台安全响应头：禁止被搜索引擎索引、禁止缓存、禁止被 iframe 嵌入。
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "same-origin")

	subPath := h.stripAdminPrefix(r.URL.Path)
	// 前置拦截任何路径穿越片段，防止 ServeMux 自动清理重定向逸出后台前缀。
	if strings.Contains(subPath, "..") || strings.Contains(subPath, "\\") || strings.Contains(r.URL.RawPath, "..") {
		http.NotFound(w, r)
		return
	}

	// 克隆请求并替换为内部相对路径，避免污染外层访问日志记录的原始 URL。
	req := r.Clone(r.Context())
	req.URL.Path = subPath
	if req.URL.RawPath != "" {
		req.URL.RawPath = ""
	}

	h.mux.ServeHTTP(w, req)
}

func (h *Handler) stripAdminPrefix(rawPath string) string {
	if rawPath == "" || rawPath == "/" || rawPath == h.adminPath || rawPath == h.adminPath+"/" {
		return "/"
	}
	prefix := h.adminPath + "/"
	if strings.HasPrefix(rawPath, prefix) {
		trimmed := strings.TrimPrefix(rawPath, h.adminPath)
		if trimmed == "" {
			return "/"
		}
		return trimmed
	}
	if !strings.HasPrefix(rawPath, "/") {
		return "/" + rawPath
	}
	return rawPath
}

func (h *Handler) registerRoutes() {
	// 1. 静态资产与后台 SPA 壳页面（Go 1.22+ ServeMux 中 GET 自动匹配 HEAD）。
	h.mux.HandleFunc("GET /assets/theme-sprite.svg", h.handleThemeSprite)
	h.mux.HandleFunc("GET /assets/{file...}", h.handleStaticAsset)

	// 2. 公开认证与首次初始化接口（写接口受 CSRF 防护）。
	h.mux.HandleFunc("GET /api/auth/status", h.handleAuthStatus)
	h.mux.Handle("POST /api/auth/setup", h.withCSRF(http.HandlerFunc(h.handleAuthSetup)))
	h.mux.Handle("POST /api/auth/login", h.withCSRF(http.HandlerFunc(h.handleAuthLogin)))

	// 3. 受强鉴权保护的认证操作。
	h.mux.Handle("POST /api/auth/logout", h.withAuthAndCSRF(http.HandlerFunc(h.handleAuthLogout)))
	h.mux.Handle("POST /api/auth/password", h.withAuthAndCSRF(http.HandlerFunc(h.handleAuthPassword)))

	// 4. 概览、流量分析与手动静态化重建。
	h.mux.Handle("GET /api/dashboard", h.withAuth(http.HandlerFunc(h.handleDashboard)))
	h.mux.Handle("GET /api/analytics/overview", h.withAuth(http.HandlerFunc(h.handleAnalyticsOverview)))
	h.mux.Handle("GET /api/analytics/events", h.withAuth(http.HandlerFunc(h.handleAnalyticsEvents)))
	h.mux.Handle("POST /api/analytics/cleanup", h.withAuthAndCSRF(http.HandlerFunc(h.handleAnalyticsCleanup)))
	h.mux.Handle("POST /api/ssg/rebuild", h.withAuthAndCSRF(http.HandlerFunc(h.handleSSGRebuild)))

	// 5. 文章管理、实时 Markdown 预览与导入导出。
	h.mux.Handle("GET /api/posts", h.withAuth(http.HandlerFunc(h.handleListPosts)))
	h.mux.Handle("POST /api/posts", h.withAuthAndCSRF(http.HandlerFunc(h.handleCreatePost)))
	h.mux.Handle("GET /api/posts/export", h.withAuth(http.HandlerFunc(h.handleExportMarkdown)))
	h.mux.Handle("GET /api/export/markdown", h.withAuth(http.HandlerFunc(h.handleExportMarkdown)))
	h.mux.Handle("POST /api/posts/import", h.withAuthAndCSRF(http.HandlerFunc(h.handleImportMarkdown)))
	h.mux.Handle("POST /api/import/markdown", h.withAuthAndCSRF(http.HandlerFunc(h.handleImportMarkdown)))
	h.mux.Handle("GET /api/posts/{id}", h.withAuth(http.HandlerFunc(h.handleGetPost)))
	h.mux.Handle("PUT /api/posts/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdatePost)))
	h.mux.Handle("PUT /api/posts/{id}/flags", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdatePostFlags)))
	h.mux.Handle("DELETE /api/posts/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleDeletePost)))
	h.mux.Handle("POST /api/markdown/preview", h.withAuthAndCSRF(http.HandlerFunc(h.handleMarkdownPreview)))

	// 6. 受鉴权草稿实时预览（复用 Joe 主题模板，不落盘）。
	h.mux.Handle("GET /preview/posts/{id}", h.withAuth(http.HandlerFunc(h.handlePreviewPost)))
	h.mux.Handle("GET /preview/pages/{id}", h.withAuth(http.HandlerFunc(h.handlePreviewPage)))

	// 7. 可选 AI SEO 写作辅助（独立 10 次/分限流）。
	h.mux.Handle("POST /api/ai/seo-suggest", h.withAuthAndCSRF(http.HandlerFunc(h.handleAISuggestSEO)))

	// 8. 独立页面与友情链接。
	h.mux.Handle("GET /api/pages", h.withAuth(http.HandlerFunc(h.handleListPages)))
	h.mux.Handle("POST /api/pages", h.withAuthAndCSRF(http.HandlerFunc(h.handleCreatePage)))
	h.mux.Handle("GET /api/pages/{id}", h.withAuth(http.HandlerFunc(h.handleGetPage)))
	h.mux.Handle("PUT /api/pages/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdatePage)))
	h.mux.Handle("DELETE /api/pages/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleDeletePage)))

	h.mux.Handle("GET /api/links", h.withAuth(http.HandlerFunc(h.handleListLinks)))
	h.mux.Handle("POST /api/links", h.withAuthAndCSRF(http.HandlerFunc(h.handleCreateLink)))
	h.mux.Handle("PUT /api/links/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdateLink)))
	h.mux.Handle("DELETE /api/links/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleDeleteLink)))

	// 9. 分类与标签。
	h.mux.Handle("GET /api/categories", h.withAuth(http.HandlerFunc(h.handleListCategories)))
	h.mux.Handle("POST /api/categories", h.withAuthAndCSRF(http.HandlerFunc(h.handleCreateCategory)))
	h.mux.Handle("PUT /api/categories/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdateCategory)))
	h.mux.Handle("DELETE /api/categories/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleDeleteCategory)))

	h.mux.Handle("GET /api/tags", h.withAuth(http.HandlerFunc(h.handleListTags)))
	h.mux.Handle("POST /api/tags", h.withAuthAndCSRF(http.HandlerFunc(h.handleCreateTag)))
	h.mux.Handle("POST /api/tags/clean", h.withAuthAndCSRF(http.HandlerFunc(h.handleCleanUnusedTags)))
	h.mux.Handle("DELETE /api/tags/unused", h.withAuthAndCSRF(http.HandlerFunc(h.handleCleanUnusedTags)))
	h.mux.Handle("PUT /api/tags/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdateTag)))
	h.mux.Handle("DELETE /api/tags/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleDeleteTag)))

	// 10. 媒体库。
	h.mux.Handle("GET /api/media", h.withAuth(http.HandlerFunc(h.handleListMedia)))
	h.mux.Handle("POST /api/media", h.withAuthAndCSRF(http.HandlerFunc(h.handleUploadMedia)))
	h.mux.Handle("DELETE /api/media/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleDeleteMedia)))

	// 11. 内置评论管理。
	h.mux.Handle("GET /api/comments", h.withAuth(http.HandlerFunc(h.handleListComments)))
	h.mux.Handle("PUT /api/comments/{id}/status", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdateCommentStatus)))
	h.mux.Handle("POST /api/comments/{id}/reply", h.withAuthAndCSRF(http.HandlerFunc(h.handleReplyComment)))
	h.mux.Handle("DELETE /api/comments/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleDeleteComment)))

	// 11.5. 前台注册用户管理与站内通知投递。
	h.mux.Handle("GET /api/users", h.withAuth(http.HandlerFunc(h.handleListUsers)))
	h.mux.Handle("POST /api/users/notifications", h.withAuthAndCSRF(http.HandlerFunc(h.handleSendUserNotification)))
	h.mux.Handle("PUT /api/users/{id}/status", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdateUserStatus)))
	h.mux.Handle("POST /api/users/{id}/password", h.withAuthAndCSRF(http.HandlerFunc(h.handleResetUserPassword)))
	h.mux.Handle("DELETE /api/users/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleDeleteUser)))

	// 12. 多渠道通知管理。
	h.mux.Handle("GET /api/notifications", h.withAuth(http.HandlerFunc(h.handleListNotifications)))
	h.mux.Handle("POST /api/notifications", h.withAuthAndCSRF(http.HandlerFunc(h.handleCreateNotification)))
	h.mux.Handle("PUT /api/notifications/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdateNotification)))
	h.mux.Handle("DELETE /api/notifications/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleDeleteNotification)))
	h.mux.Handle("POST /api/notifications/{id}/test", h.withAuthAndCSRF(http.HandlerFunc(h.handleTestNotification)))

	// 13. 顶部导航、站点设置与重定向列表。
	h.mux.Handle("GET /api/nav", h.withAuth(http.HandlerFunc(h.handleGetNav)))
	h.mux.Handle("PUT /api/nav", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdateNav)))
	h.mux.Handle("GET /api/settings", h.withAuth(http.HandlerFunc(h.handleGetSettings)))
	h.mux.Handle("PUT /api/settings", h.withAuthAndCSRF(http.HandlerFunc(h.handleUpdateSettings)))
	h.mux.Handle("GET /api/redirects", h.withAuth(http.HandlerFunc(h.handleListRedirects)))
	h.mux.Handle("DELETE /api/redirects/{id}", h.withAuthAndCSRF(http.HandlerFunc(h.handleDeleteRedirect)))

	// 14. 未知 API 路径显式返回 JSON 404，防止被 SPA 兜底吞没。
	h.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "接口不存在")
	})

	// 15. SPA 入口页面与兜底路由（与 /api/ 同为无方法前缀模式，避免 ServeMux 冲突）。
	h.mux.HandleFunc("/", h.handleSPAFallback)
}

func (h *Handler) handleSPAFallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/preview/") || strings.HasPrefix(r.URL.Path, "/assets/") {
		http.NotFound(w, r)
		return
	}
	h.handleSPAIndex(w, r)
}

func (h *Handler) handleSPAIndex(w http.ResponseWriter, r *http.Request) {
	nonce := generateCSPNonce()
	baseJSON, _ := json.Marshal(h.adminPath)
	baseAttr := html.EscapeString(h.adminPath)

	rendered := strings.NewReplacer(
		"__CSP_NONCE__", nonce,
		"__ADMIN_BASE_JSON__", string(baseJSON),
		"__ADMIN_BASE_ATTR__", baseAttr,
	).Replace(h.indexTmpl)

	csp := fmt.Sprintf(
		"default-src 'self'; script-src 'self' 'nonce-%s'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https: http:; media-src 'self' https: http:; object-src 'none'; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'",
		nonce,
	)
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(rendered))
	}
}

func (h *Handler) handleStaticAsset(w http.ResponseWriter, r *http.Request) {
	file := strings.TrimPrefix(r.PathValue("file"), "/")
	if file == "" || strings.Contains(file, "..") || strings.Contains(file, "\\") {
		http.NotFound(w, r)
		return
	}
	cleaned := path.Clean(file)
	if cleaned == "." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "..") {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(h.assetFS, cleaned)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if ct := mime.TypeByExtension(path.Ext(cleaned)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// withCSRF 执行 Go 1.25 CrossOriginProtection 与受管写接口自定义请求头双重防跨站校验。
func (h *Handler) withCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if err := h.cop.Check(r); err != nil {
				h.logger.Warn("拦截跨站伪造写请求", "method", r.Method, "path", r.URL.Path, "origin", r.Header.Get("Origin"), "err", err)
				writeError(w, http.StatusForbidden, "跨站请求已被安全策略拦截")
				return
			}
			if strings.TrimSpace(r.Header.Get(CSRFHeaderName)) == "" {
				writeError(w, http.StatusForbidden, "缺少必要的防跨站请求头")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// withAuth 强制校验管理后台有效会话 Cookie，并将当前管理员实体写入上下文。
func (h *Handler) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := h.authenticateRequest(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "未登录或会话已失效，请重新登录")
			return
		}
		ctx := context.WithValue(r.Context(), ctxKeyAdminUser{}, user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (h *Handler) withAuthAndCSRF(next http.Handler) http.Handler {
	return h.withCSRF(h.withAuth(next))
}

func (h *Handler) authenticateRequest(r *http.Request) (*domain.AdminUser, bool) {
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return nil, false
	}
	user, err := h.auth.Authenticate(r.Context(), cookie.Value)
	if err != nil || user == nil {
		return nil, false
	}
	return user, true
}

func currentAdminUser(ctx context.Context) *domain.AdminUser {
	u, _ := ctx.Value(ctxKeyAdminUser{}).(*domain.AdminUser)
	return u
}

func (h *Handler) setSessionCookie(w http.ResponseWriter, rawToken string, expiresAt time.Time) {
	maxAge := int(expiresAt.Sub(h.nowFn().UTC()).Seconds())
	if maxAge < 0 {
		maxAge = 0
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    rawToken,
		Path:     h.adminPath,
		Expires:  expiresAt.UTC(),
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   h.cfg.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *Handler) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     h.adminPath,
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   h.cfg.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
	})
}

func generateCSPNonce() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	return base64.RawStdEncoding.EncodeToString(buf[:])
}
