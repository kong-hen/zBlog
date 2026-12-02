package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"zblog/internal/config"
	"zblog/internal/domain"
	"zblog/internal/owo"
	"zblog/internal/renderer"
)

// Dependencies 定义 Web 服务器组装所需的最小只读与交互依赖集合。
type Dependencies struct {
	Config       *config.Config
	Store        domain.Store
	SSG          domain.SSGEngine
	Stats        domain.StatsCollector
	Traffic      domain.TrafficCollector // 可选：用于采集真人访问、搜索蜘蛛与 AI 爬虫流量统计
	Comments     domain.CommentService   // 可选：未注入时公开评论接口返回 503 提示未启用
	Users        domain.UserService    // 可选：未注入时前台认证及须登录交互接口返回 503
	AdminHandler http.Handler
	Logger       *slog.Logger
}

// Server 实现 zBlog 全局中间件链与 9 级互斥短路静态直出路由。
type Server struct {
	cfg          *config.Config
	store        domain.Store
	ssg          domain.SSGEngine
	adminHandler http.Handler
	apiHandler   *apiHandler
	logger       *slog.Logger

	draining       atomic.Bool
	realIPHeader   atomic.Pointer[string]
	trustedProxies atomic.Pointer[[]netip.Prefix]
	publicCSP      atomic.Pointer[string]
	handler        http.Handler
}

// NewServer 构造并装配含 4 层前置中间件的 HTTP 服务器核心处理器。
func NewServer(deps Dependencies) *Server {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg:          deps.Config,
		store:        deps.Store,
		ssg:          deps.SSG,
		adminHandler: deps.AdminHandler,
		apiHandler:   newAPIHandler(deps.Config, deps.Store, deps.Stats, deps.Traffic, deps.Comments, deps.Users, logger),
		logger:       logger,
	}
	initialHeader := resolveInitialRealIPHeader(deps.Config, deps.Store)
	s.realIPHeader.Store(&initialHeader)
	initialProxies := resolveInitialTrustedProxies(deps.Config, deps.Store)
	s.trustedProxies.Store(&initialProxies)
	siteURL := ""
	if deps.Config != nil {
		siteURL = deps.Config.SiteURL
	}
	initialCSP := resolveInitialPublicCSP(deps.Store, siteURL)
	s.publicCSP.Store(&initialCSP)

	// 全局中间件链（自外向内）：TrustedProxyRealIP -> TrafficObserve -> AccessLog -> Recovery -> SecurityHeaders -> 9 级路由核心。
	h := http.Handler(http.HandlerFunc(s.dispatch))
	h = SecurityHeadersMiddlewareWithConfig(deps.Config)(h)
	h = RecoveryMiddleware(logger)(h)
	h = AccessLogMiddleware(logger)(h)
	h = TrafficObserveMiddleware(deps.Traffic)(h)
	h = TrustedProxyRealIPMiddlewareWithResolvers(deps.Config, s.RealIPHeader, s.TrustedProxies)(h)
	s.handler = h
	return s
}

func resolveInitialRealIPHeader(cfg *config.Config, store domain.Store) string {
	if cfg != nil && strings.TrimSpace(cfg.RealIPHeader) != "" {
		return domain.NormalizeRealIPHeader(cfg.RealIPHeader)
	}
	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if v, err := store.GetSetting(ctx, domain.SettingRealIPHeader); err == nil && strings.TrimSpace(v) != "" {
			return domain.NormalizeRealIPHeader(v)
		}
	}
	return domain.DefaultRealIPHeader
}

// RealIPHeader 返回当前中间件优先提取的用户真实 IP 请求头名称。
func (s *Server) RealIPHeader() string {
	if s == nil {
		return domain.DefaultRealIPHeader
	}
	if ptr := s.realIPHeader.Load(); ptr != nil && *ptr != "" {
		return *ptr
	}
	return domain.DefaultRealIPHeader
}

// SetRealIPHeader 热更新用户真实 IP 请求头名称（若环境变量 ZBLOG_REAL_IP_HEADER 已显式锁定则保留环境变量值）。
func (s *Server) SetRealIPHeader(header string) {
	if s == nil {
		return
	}
	if s.cfg != nil && strings.TrimSpace(s.cfg.RealIPHeader) != "" {
		locked := domain.NormalizeRealIPHeader(s.cfg.RealIPHeader)
		s.realIPHeader.Store(&locked)
		return
	}
	normalized := domain.NormalizeRealIPHeader(header)
	s.realIPHeader.Store(&normalized)
}

func resolveInitialTrustedProxies(cfg *config.Config, store domain.Store) []netip.Prefix {
	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if v, err := store.GetSetting(ctx, domain.SettingTrustedProxies); err == nil && strings.TrimSpace(v) != "" {
			if parsed, parseErr := domain.ParseTrustedProxies(v); parseErr == nil && len(parsed) > 0 {
				return parsed
			}
		}
	}
	return fallbackTrustedProxies(cfg)
}

func fallbackTrustedProxies(cfg *config.Config) []netip.Prefix {
	if cfg != nil && len(cfg.TrustedProxies) > 0 {
		out := make([]netip.Prefix, len(cfg.TrustedProxies))
		copy(out, cfg.TrustedProxies)
		return out
	}
	def, _ := domain.ParseTrustedProxies(domain.DefaultTrustedProxies)
	return def
}

// TrustedProxies 返回当前中间件生效的信任反代 CIDR 白名单列表。
func (s *Server) TrustedProxies() []netip.Prefix {
	if s == nil {
		return nil
	}
	if ptr := s.trustedProxies.Load(); ptr != nil {
		return *ptr
	}
	return fallbackTrustedProxies(s.cfg)
}

// SetTrustedProxies 热更新当前生效的信任反代 CIDR 列表；传空串时回退环境变量或系统默认值。
func (s *Server) SetTrustedProxies(raw string) {
	if s == nil {
		return
	}
	if strings.TrimSpace(raw) == "" {
		fb := fallbackTrustedProxies(s.cfg)
		s.trustedProxies.Store(&fb)
		return
	}
	parsed, err := domain.ParseTrustedProxies(raw)
	if err != nil || len(parsed) == 0 {
		return
	}
	s.trustedProxies.Store(&parsed)
}

// PublicCSP 返回当前前台公开 HTML 页面的 Content-Security-Policy 头值。
func (s *Server) PublicCSP() string {
	if s == nil {
		return ""
	}
	if ptr := s.publicCSP.Load(); ptr != nil {
		return *ptr
	}
	return ""
}

// SetPublicCSP 根据最新站点配置热更新前台公开 HTML 页面的 Content-Security-Policy 头。
func (s *Server) SetPublicCSP(siteCfg domain.SiteConfig) {
	if s == nil {
		return
	}
	csp := BuildPublicCSP(siteCfg, renderer.ThemeInitScriptSHA256())
	s.publicCSP.Store(&csp)
}

// Handler 返回完整包裹全局中间件链的顶层 http.Handler。
func (s *Server) Handler() http.Handler {
	return s.handler
}

// NewHTTPServer 构造带安全超时参数的生产级 *http.Server。
func (s *Server) NewHTTPServer() *http.Server {
	addr := ":8080"
	if s.cfg != nil && s.cfg.Addr != "" {
		addr = s.cfg.Addr
	}
	return &http.Server{
		Addr:              addr,
		Handler:           s.handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

// MarkDraining 标记服务进入优雅停机排空状态，使 /healthz 立即切换返回 503。
func (s *Server) MarkDraining() {
	s.draining.Store(true)
}

// dispatch 按设计规范 3.3.2 严格执行 9 级互斥短路路由分派。
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Path

	// Level 1: GET/HEAD /healthz
	if rawPath == "/healthz" {
		s.handleHealthz(w, r)
		return
	}

	// Level 2: {ZBLOG_ADMIN_PATH}/*
	if s.matchesAdminPath(rawPath) {
		s.handleAdmin(w, r)
		return
	}

	// Level 3: /api/v1/*
	if strings.HasPrefix(rawPath, "/api/v1/") {
		s.apiHandler.ServeHTTP(w, r)
		return
	}

	// Level 4: /uploads/*
	if rawPath == "/uploads" || strings.HasPrefix(rawPath, "/uploads/") {
		s.handleUploads(w, r)
		return
	}

	// Level 5: /assets/*
	if rawPath == "/assets" || strings.HasPrefix(rawPath, "/assets/") {
		s.handleAssets(w, r)
		return
	}

	// 仅允许 GET/HEAD 访问前台静态页面与重定向。
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}

	// 单次读取并锁定本次请求使用的活跃物理 release 目录（防并发切换半路径漂移）。
	activeRoot := ""
	if s.ssg != nil {
		activeRoot = s.ssg.ActiveReleaseRoot()
	}
	if activeRoot == "" {
		http.Error(w, "站点静态文件正在初始化，请稍后刷新", http.StatusServiceUnavailable)
		return
	}
	root, err := os.OpenRoot(activeRoot)
	if err != nil {
		s.logger.Error("打开活跃静态根目录失败", "root", activeRoot, "err", err)
		http.Error(w, "站点静态资源暂不可用", http.StatusServiceUnavailable)
		return
	}
	defer root.Close()

	staticExists := func(urlPath string) bool {
		_, ok := resolveStaticFile(root, urlPath)
		return ok
	}
	lookupRedirect := func(urlPath string) (string, int, bool) {
		if s.ssg == nil {
			return "", 0, false
		}
		return s.ssg.LookupRedirectRule(urlPath)
	}

	// Level 6: 单跳规范化或重定向规则跳转（合并多斜杠、/index.html、/page/1/、大写、尾斜杠并与 redirects 合并为单跳）
	if loc, code, ok := resolveCanonicalRedirect(rawPath, r.URL.RawQuery, staticExists, lookupRedirect); ok {
		w.Header().Set("Cache-Control", cacheControlRedirect)
		http.Redirect(w, r, loc, code)
		return
	}

	// Level 7: www/current 纯静态直出（含 br > gzip > raw、ModTime 双检、区分编码 ETag/304、Vary）
	if relFile, ok := resolveStaticFile(root, rawPath); ok {
		lowerRel := strings.ToLower(relFile)
		if strings.HasSuffix(lowerRel, ".html") {
			if csp := s.PublicCSP(); csp != "" {
				w.Header().Set("Content-Security-Policy", csp)
			}
		} else if strings.HasPrefix(relFile, "posts/") && strings.HasSuffix(lowerRel, ".md") {
			slug := strings.TrimPrefix(relFile, "posts/")
			if len(slug) > 3 {
				htmlSlug := slug[:len(slug)-3] + ".html"
				canonicalHTMLURL := "/posts/" + htmlSlug
				if s.cfg != nil && strings.TrimSpace(s.cfg.SiteURL) != "" {
					canonicalHTMLURL = strings.TrimRight(strings.TrimSpace(s.cfg.SiteURL), "/") + "/posts/" + htmlSlug
				}
				w.Header().Set("Link", fmt.Sprintf("<%s>; rel=\"canonical\"", canonicalHTMLURL))
			}
		}
		served, err := servePrecompressedFile(root, relFile, w, r, cacheControlHTML, http.StatusOK)
		if err != nil {
			s.logger.Warn("直出静态文件异常", "file", relFile, "err", err)
		}
		if served {
			return
		}
	}

	// Level 8: 内存 redirects 表 O(1) 兜底跳转（保留 301/308 并防自环）
	if target, code, ok := lookupRedirect(rawPath); ok && target != rawPath && isSafeRedirectTarget(target) {
		if code != http.StatusPermanentRedirect {
			code = http.StatusMovedPermanently
		}
		loc := target
		if r.URL.RawQuery != "" {
			loc += "?" + r.URL.RawQuery
		}
		w.Header().Set("Cache-Control", cacheControlRedirect)
		http.Redirect(w, r, loc, code)
		return
	}

	// Level 9: 静态 404.html 兜底（强制返回 HTTP 404 状态码）
	s.serveStaticNotFound(root, w, r)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	if s.draining.Load() {
		s.writeHealthStatus(w, r, http.StatusServiceUnavailable, "draining")
		return
	}

	if s.store != nil {
		pingCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		err := s.store.Ping(pingCtx)
		cancel()
		if err != nil {
			s.writeHealthStatus(w, r, http.StatusServiceUnavailable, "database_unreachable")
			return
		}
	}

	activeRoot := ""
	if s.ssg != nil {
		activeRoot = s.ssg.ActiveReleaseRoot()
	}
	if activeRoot == "" {
		s.writeHealthStatus(w, r, http.StatusServiceUnavailable, "static_not_ready")
		return
	}
	root, err := os.OpenRoot(activeRoot)
	if err != nil {
		s.writeHealthStatus(w, r, http.StatusServiceUnavailable, "static_root_unreadable")
		return
	}
	defer root.Close()

	info, err := root.Stat("index.html")
	if err != nil || info.IsDir() || info.Size() == 0 {
		s.writeHealthStatus(w, r, http.StatusServiceUnavailable, "index_unreadable")
		return
	}

	s.writeHealthStatus(w, r, http.StatusOK, "ok")
}

func (s *Server) writeHealthStatus(w http.ResponseWriter, r *http.Request, code int, status string) {
	w.WriteHeader(code)
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
}

func (s *Server) matchesAdminPath(rawPath string) bool {
	if s.cfg == nil || s.cfg.AdminPath == "" {
		return false
	}
	prefix := s.cfg.AdminPath
	return rawPath == prefix || strings.HasPrefix(rawPath, prefix+"/")
}

func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")

	if s.adminHandler == nil {
		http.NotFound(w, r)
		return
	}
	s.adminHandler.ServeHTTP(w, r)
}

func (s *Server) handleUploads(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}

	// 裸路径 /uploads 直接短路返回 404，避免向 os.OpenRoot 传入前导斜杠路径。
	if !strings.HasPrefix(r.URL.Path, "/uploads/") {
		s.serveNotFoundFallback(w, r)
		return
	}

	rel := strings.TrimPrefix(r.URL.Path, "/uploads/")
	// 严格拒绝空路径、目录访问及任何包含 "." 开头路径段的请求（含 /uploads/.tmp/...、/uploads/.. 等）。
	if rel == "" || strings.HasSuffix(rel, "/") || hasHiddenSegment(rel) {
		s.serveNotFoundFallback(w, r)
		return
	}

	if s.cfg == nil {
		s.serveNotFoundFallback(w, r)
		return
	}

	root, err := os.OpenRoot(s.cfg.UploadsDir())
	if err != nil {
		s.serveNotFoundFallback(w, r)
		return
	}
	defer root.Close()

	// 先 Open 再 f.Stat()（inode 级 fstat），杜绝 Stat/Open TOCTOU。
	f, err := root.Open(rel)
	if err != nil {
		s.serveNotFoundFallback(w, r)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		s.serveNotFoundFallback(w, r)
		return
	}

	// 按文件体积以 64 KiB/s 下限计算有界写超时（限制在 30s 到 10m 之间），兼顾大文件点播与防慢速连接耗尽。
	secs := info.Size() / (64 * 1024)
	if secs > 600 {
		secs = 600
	}
	writeBudget := max(30*time.Second, time.Duration(secs)*time.Second)
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(writeBudget))

	etag := fmt.Sprintf("\"%x-%x\"", info.Size(), info.ModTime().UnixNano())
	ct := detectContentType(rel)
	forceDownload := r.URL.Query().Get("download") == "1" || !isSafeInlineUploadMIME(ct)

	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Cache-Control", cacheControlImmutable)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("ETag", etag)

	if forceDownload {
		dispName := path.Base(rel)
		if s.store != nil {
			if mMap, lookupErr := s.store.GetMediaByStoragePaths(r.Context(), []string{rel}); lookupErr == nil {
				if rec, ok := mMap[rel]; ok && strings.TrimSpace(rec.Filename) != "" {
					dispName = rec.Filename
				}
			}
		}
		dispName = sanitizeDownloadFilename(dispName, path.Base(rel))
		if disp := mime.FormatMediaType("attachment", map[string]string{"filename": dispName}); disp != "" {
			h.Set("Content-Disposition", disp)
		} else {
			h.Set("Content-Disposition", "attachment")
		}
	}

	if matchIfNoneMatch(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	http.ServeContent(w, r, path.Base(rel), info.ModTime(), f)
}

func (s *Server) handleAssets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}

	// 裸路径 /assets 直接短路返回 404，避免向 os.OpenRoot 传入带前导斜杠的路径。
	if !strings.HasPrefix(r.URL.Path, "/assets/") {
		s.serveNotFoundFallback(w, r)
		return
	}

	rel := strings.TrimPrefix(r.URL.Path, "/assets/")
	if rel == "" || strings.HasSuffix(rel, "/") || hasHiddenSegment(rel) || isInternalCompanionExt(rel) {
		s.serveNotFoundFallback(w, r)
		return
	}

	if rel == "owo/owo.json" {
		s.serveEmbeddedAssetBytes(w, r, owo.ManifestJSON(), "application/json; charset=utf-8", "public, max-age=3600")
		return
	}
	if strings.HasPrefix(rel, "owo/") {
		if !owo.IsValidAssetPath(rel) {
			s.serveNotFoundFallback(w, r)
			return
		}
		data, err := owo.OpenAsset(rel)
		if err != nil {
			s.serveNotFoundFallback(w, r)
			return
		}
		s.serveEmbeddedAssetBytes(w, r, data, "image/png", cacheControlImmutable)
		return
	}

	activeRoot := ""
	if s.ssg != nil {
		activeRoot = s.ssg.ActiveReleaseRoot()
	}
	if activeRoot == "" {
		s.serveNotFoundFallback(w, r)
		return
	}

	root, err := os.OpenRoot(activeRoot)
	if err != nil {
		s.serveNotFoundFallback(w, r)
		return
	}
	defer root.Close()

	served, err := servePrecompressedFile(root, "assets/"+rel, w, r, cacheControlImmutable, http.StatusOK)
	if err != nil {
		s.logger.Warn("直出主题资产异常", "asset", rel, "err", err)
	}
	if !served {
		s.serveStaticNotFound(root, w, r)
	}
}

func (s *Server) serveEmbeddedAssetBytes(w http.ResponseWriter, r *http.Request, data []byte, contentType, cacheControl string) {
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`

	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", cacheControl)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", etag)

	if matchIfNoneMatch(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// resolveStaticFile 将规范后的前台 URL 映射为活跃 release 目录内的相对静态文件路径。
func resolveStaticFile(root *os.Root, urlPath string) (string, bool) {
	if urlPath == "" || !strings.HasPrefix(urlPath, "/") {
		return "", false
	}
	if urlPath == "/" {
		info, err := root.Stat("index.html")
		if err != nil || info.IsDir() {
			return "", false
		}
		return "index.html", true
	}

	// 拒绝把内部 404 页面当作 200 正常页面直出，强制走 Level 9 返回真实 404 状态码。
	if strings.EqualFold(urlPath, "/404.html") {
		return "", false
	}

	// 目录型 URL：映射至 {dir}/index.html。
	if strings.HasSuffix(urlPath, "/") {
		trimmed := strings.Trim(urlPath, "/")
		if hasHiddenSegment(trimmed) {
			return "", false
		}
		rel := trimmed + "/index.html"
		info, err := root.Stat(rel)
		if err != nil || info.IsDir() {
			return "", false
		}
		return rel, true
	}

	// 文章 .html / .md 文件：仅放行单级 /posts/{slug}.html 与 /posts/{slug}.md，拒绝子路径、隐藏段、空名与内部伴生后缀。
	if strings.HasPrefix(urlPath, "/posts/") && (strings.HasSuffix(urlPath, ".html") || strings.HasSuffix(urlPath, ".md")) {
		trimmedPost := strings.TrimPrefix(urlPath, "/")
		postFile := strings.TrimPrefix(trimmedPost, "posts/")
		if postFile != "" && postFile != "index.html" && postFile != ".html" && postFile != ".md" && !strings.ContainsRune(postFile, '/') && !hasHiddenSegment(trimmedPost) && !isInternalCompanionExt(trimmedPost) {
			info, err := root.Stat(trimmedPost)
			if err != nil || info.IsDir() {
				return "", false
			}
			return trimmedPost, true
		}
	}

	// 非目录型 URL（如 /robots.txt、/sitemap.xml、/rss.xml、/atom.xml、/search-index.json、/{key}.txt）：仅允许根级常规文件。
	trimmed := strings.TrimPrefix(urlPath, "/")
	if strings.ContainsRune(trimmed, '/') || hasHiddenSegment(trimmed) || isInternalCompanionExt(trimmed) {
		return "", false
	}
	info, err := root.Stat(trimmed)
	if err != nil || info.IsDir() {
		return "", false
	}
	return trimmed, true
}

func (s *Server) serveStaticNotFound(root *os.Root, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	if csp := s.PublicCSP(); csp != "" {
		w.Header().Set("Content-Security-Policy", csp)
	}
	if root != nil {
		if served, _ := servePrecompressedFile(root, "404.html", w, r, "no-cache", http.StatusNotFound); served {
			return
		}
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte("404 页面未找到\n"))
	}
}

func (s *Server) serveNotFoundFallback(w http.ResponseWriter, r *http.Request) {
	var root *os.Root
	if s.ssg != nil {
		if active := s.ssg.ActiveReleaseRoot(); active != "" {
			if opened, err := os.OpenRoot(active); err == nil {
				root = opened
				defer root.Close()
			}
		}
	}
	s.serveStaticNotFound(root, w, r)
}
