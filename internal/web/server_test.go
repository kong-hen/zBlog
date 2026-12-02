package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"

	"zblog/internal/auth"
	"zblog/internal/comment"
	"zblog/internal/config"
	"zblog/internal/domain"
	"zblog/internal/renderer"
	"zblog/internal/ssg"
	"zblog/internal/stats"
	"zblog/internal/storage/sqlite"
	"zblog/internal/user"
)

type stubRenderer struct {
	assets domain.AssetManifest
}

func newStubRenderer() *stubRenderer {
	return &stubRenderer{
		assets: domain.AssetManifest{
			StyleCSS: "/assets/style.a1b2c3d4.css",
			AppJS:    "/assets/app.11223344.js",
			Files: []domain.AssetFile{
				{
					Name:       "style.css",
					HashedName: "style.a1b2c3d4.css",
					URLPath:    "/assets/style.a1b2c3d4.css",
					Content:    []byte("body{background:#f5f6f7;color:#303133}" + strings.Repeat("/*pad*/", 16)),
				},
			},
		},
	}
}

func (r *stubRenderer) AssetManifest() domain.AssetManifest { return r.assets }
func (r *stubRenderer) TemplateVersion() string             { return "web-test-v1" }

func (r *stubRenderer) RenderHome(w io.Writer, d domain.HomePageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title></head><body>HOME-PAGE-%d</body></html>", d.Meta.Title, d.Pagination.CurrentPage)
	return err
}

func (r *stubRenderer) RenderPost(w io.Writer, d domain.PostPageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title></head><body>POST:%s:%s</body></html>", d.Meta.Title, d.Post.Slug, d.Post.ContentHTML)
	return err
}

func (r *stubRenderer) RenderList(w io.Writer, d domain.ListPageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title></head><body>LIST:%s:%s:%d</body></html>", d.Meta.Title, d.Kind, d.Slug, d.Pagination.CurrentPage)
	return err
}

func (r *stubRenderer) RenderArchives(w io.Writer, d domain.ArchivesPageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><body>ARCHIVES:%d</body></html>", d.TotalPosts)
	return err
}

func (r *stubRenderer) RenderPage(w io.Writer, d domain.StaticPageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><body>PAGE:%s</body></html>", d.Page.Slug)
	return err
}

func (r *stubRenderer) RenderLinks(w io.Writer, d domain.LinksPageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><body>LINKS:%d</body></html>", len(d.Links))
	return err
}

func (r *stubRenderer) RenderSearch(w io.Writer, _ domain.SearchPageData) error {
	_, err := io.WriteString(w, "<!doctype html><html><body>SEARCH</body></html>")
	return err
}

func (r *stubRenderer) RenderAccount(w io.Writer, d domain.AccountPageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><body>ACCOUNT:%s</body></html>", d.Section)
	return err
}

func (r *stubRenderer) RenderNotFound(w io.Writer, _ domain.NotFoundPageData) error {
	_, err := io.WriteString(w, "<!doctype html><html><head><meta name=\"robots\" content=\"noindex, nofollow\"></head><body>CUSTOM-404-PAGE</body></html>")
	return err
}

type stubStats struct {
	mu     sync.Mutex
	counts map[int64]domain.PostCounts
	lastIP string
}

func newStubStats() *stubStats {
	return &stubStats{
		counts: map[int64]domain.PostCounts{
			1: {PostID: 1, Views: 10, Likes: 2},
			2: {PostID: 2, Views: 20, Likes: 5},
		},
	}
}

func (s *stubStats) RecordView(_ context.Context, postID int64, clientIP string) (domain.PostCounts, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastIP = clientIP
	c, ok := s.counts[postID]
	if !ok {
		return domain.PostCounts{}, domain.ErrNotFound
	}
	c.Views++
	s.counts[postID] = c
	return c, nil
}

func (s *stubStats) GetCounts(_ context.Context, postIDs []int64) (map[int64]domain.PostCounts, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[int64]domain.PostCounts, len(postIDs))
	for _, id := range postIDs {
		if c, ok := s.counts[id]; ok {
			out[id] = c
		}
	}
	return out, nil
}

func (s *stubStats) Flush(context.Context) error    { return nil }
func (s *stubStats) Start(context.Context)          {}
func (s *stubStats) Shutdown(context.Context) error { return nil }

type fakeWebEmailSender struct {
	mu        sync.Mutex
	hasActive bool
	lastTo    string
	lastBody  string
}

func (f *fakeWebEmailSender) HasActiveSMTP(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hasActive, nil
}

func (f *fakeWebEmailSender) SendEmail(_ context.Context, to, _, textBody string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastTo = to
	f.lastBody = textBody
	return nil
}

func (f *fakeWebEmailSender) setActive(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hasActive = v
}

func (f *fakeWebEmailSender) lastCode() string {
	deadline := time.Now().Add(2 * time.Second)
	for {
		f.mu.Lock()
		body := f.lastBody
		f.mu.Unlock()
		for i := 0; i+6 <= len(body); i++ {
			seg := body[i : i+6]
			allDigits := true
			for j := 0; j < 6; j++ {
				if seg[j] < '0' || seg[j] > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				return seg
			}
		}
		if time.Now().After(deadline) {
			return ""
		}
		time.Sleep(2 * time.Millisecond)
	}
}

type testSuite struct {
	cfg         *config.Config
	store       *sqlite.Store
	engine      *ssg.Engine
	stats       *stubStats
	emailSender *fakeWebEmailSender
	users       *user.Service
	server      *Server
}

func setupWebSuite(t *testing.T, adminPath string) *testSuite {
	t.Helper()
	tmpDir := t.TempDir()
	cfg, err := config.LoadFromLookup(func(key string) (string, bool) {
		switch key {
		case "ZBLOG_SITE_URL":
			return "https://blog.example.com", true
		case "ZBLOG_DATA_DIR":
			return tmpDir, true
		case "ZBLOG_ADMIN_PATH":
			return adminPath, true
		case "ZBLOG_TRUSTED_PROXIES":
			return "127.0.0.1/32,172.17.0.0/16", true
		case "ZBLOG_INDEXNOW_KEY":
			return "IndexNowKey-AbCdEf12345678901234567890", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatalf("初始化数据目录失败: %v", err)
	}
	store, err := sqlite.Open(context.Background(), cfg.DBPath())
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	cat := &domain.Category{Name: "Go", Slug: "go"}
	if err := store.CreateCategory(ctx, cat); err != nil {
		t.Fatalf("创建分类失败: %v", err)
	}
	pub := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	catID := cat.ID
	p := &domain.Post{
		Slug:        "old-slug",
		Title:       "Hello World",
		ContentMD:   "正文内容",
		ContentHTML: "<p>INITIAL-BODY</p>",
		Summary:     "固定摘要",
		CategoryID:  &catID,
		Status:      domain.StatusPublished,
		PublishedAt: &pub,
	}
	if err := store.CreatePost(ctx, p, nil); err != nil {
		t.Fatalf("创建文章失败: %v", err)
	}
	// 通过真实生产改名链路自动生成 /posts/old-slug.html -> /posts/hello.html 的 301 重定向。
	p.Slug = "hello"
	if _, err := store.UpdatePost(ctx, p, nil); err != nil {
		t.Fatalf("文章改名生成 301 重定向失败: %v", err)
	}

	// 写入公开上传图片与禁止访问的隐藏文件。
	pubUploadDir := filepath.Join(cfg.UploadsDir(), "2026", "11")
	_ = os.MkdirAll(pubUploadDir, 0o750)
	_ = os.WriteFile(filepath.Join(pubUploadDir, "pic.webp"), []byte("RIFFxxxxWEBPVP8 "), 0o640)
	hiddenDir := filepath.Join(cfg.UploadsDir(), ".tmp")
	_ = os.MkdirAll(hiddenDir, 0o750)
	_ = os.WriteFile(filepath.Join(hiddenDir, "secret.in"), []byte("SECRET"), 0o640)

	quietLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := ssg.NewEngine(cfg, store, newStubRenderer(), nil, ssg.WithPruneDelay(15*time.Millisecond), ssg.WithLogger(quietLogger))
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	if err := eng.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("初始静态构建失败: %v", err)
	}

	adminStub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "ADMIN:%s:%s", r.URL.Path, RealIPFromContext(r.Context()))
	})
	st := newStubStats()
	emailSender := &fakeWebEmailSender{hasActive: true}
	userSvc := user.New(user.Options{
		Store:       store,
		EmailSender: emailSender,
		Stats:       st,
		SiteURL:     cfg.SiteURL,
		Logger:      quietLogger,
	})
	t.Cleanup(func() { _ = userSvc.Shutdown(context.Background()) })
	srv := NewServer(Dependencies{
		Config:       cfg,
		Store:        store,
		SSG:          eng,
		Stats:        st,
		Users:        userSvc,
		AdminHandler: adminStub,
		Logger:       quietLogger,
	})
	return &testSuite{
		cfg:         cfg,
		store:       store,
		engine:      eng,
		stats:       st,
		emailSender: emailSender,
		users:       userSvc,
		server:      srv,
	}
}

func (ts *testSuite) createUserAndLoginCookie(t *testing.T, username, email, nickname, website, avatar string) (*domain.User, *http.Cookie) {
	t.Helper()
	ctx := context.Background()
	hash, err := auth.HashPassword("UserPass123!")
	if err != nil {
		t.Fatalf("哈希测试用户密码失败: %v", err)
	}
	u := &domain.User{
		Username:     username,
		Email:        email,
		Nickname:     nickname,
		Website:      website,
		Avatar:       avatar,
		PasswordHash: hash,
		Status:       domain.UserStatusActive,
	}
	if err := ts.store.CreateUser(ctx, u); err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	_, rawToken, exp, err := ts.users.Login(ctx, domain.UserLoginInput{
		Account:  username,
		Password: "UserPass123!",
		ClientIP: "127.0.0.1",
	})
	if err != nil {
		t.Fatalf("测试用户登录失败: %v", err)
	}
	return u, &http.Cookie{
		Name:     UserSessionCookieName,
		Value:    rawToken,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

func doReqWithCookies(h http.Handler, method, target string, body string, headers map[string]string, cookies []*http.Cookie, remoteAddr string) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rdr)
	if body != "" && (headers == nil || headers["Content-Type"] == "") {
		req.Header.Set("Content-Type", "application/json")
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func doReq(h http.Handler, method, target string, headers map[string]string, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestNineTierRouting_AndCanonicalRedirects(t *testing.T) {
	ts := setupWebSuite(t, "/studio-x9k")
	h := ts.server.Handler()

	// Level 1: /healthz 正常 200 -> MarkDraining 后 503
	rec := doReq(h, http.MethodGet, "/healthz", nil, "127.0.0.1:1234")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("healthz 预期 200+no-store，实际 code=%d cc=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}

	// Level 2: 隐蔽后台路径精确匹配 + X-Robots-Tag + no-store + DENY
	rec = doReq(h, http.MethodGet, "/studio-x9k/dashboard", nil, "127.0.0.1:1234")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "ADMIN:/studio-x9k/dashboard:") {
		t.Fatalf("后台路由未正确挂载: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("后台安全头缺失: robots=%q xfo=%q", rec.Header().Get("X-Robots-Tag"), rec.Header().Get("X-Frame-Options"))
	}
	// 前缀相似但非后台路径不可误命中。
	rec = doReq(h, http.MethodGet, "/studio-x9k-fake/", nil, "127.0.0.1:1234")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("相似路径不应误命中后台，预期 404 实际 %d", rec.Code)
	}

	// Level 3: /api/v1/* 阅读量（公开免登录须带 CSRF 头）、点赞（需登录+CSRF）、批量计数（含 liked_ids）
	rec = doReq(h, http.MethodPost, "/api/v1/posts/1/view", nil, "203.0.113.5:9000")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 头上报阅读量应返回 403，实际 code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(h, http.MethodPost, "/api/v1/posts/1/view", map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
		"User-Agent":       "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36",
	}, "203.0.113.5:9000")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("view API 失败: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var viewResp domain.PostCounts
	if err := json.Unmarshal(rec.Body.Bytes(), &viewResp); err != nil || viewResp.Views != 11 {
		t.Fatalf("view 计数异常: %s", rec.Body.String())
	}

	// 缺少 CSRF 头应返回 403；带 CSRF 头但未登录应返回 401 + AUTH_REQUIRED。
	rec = doReq(h, http.MethodPost, "/api/v1/posts/1/like", nil, "203.0.113.5:9000")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 头点赞应返回 403，实际 code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(h, http.MethodPost, "/api/v1/posts/1/like", map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, "203.0.113.5:9000")
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"AUTH_REQUIRED"`) {
		t.Fatalf("未登录点赞应返回 401 AUTH_REQUIRED，实际 code=%d body=%s", rec.Code, rec.Body.String())
	}

	_, userCookie := ts.createUserAndLoginCookie(t, "tier_liker", "tier_liker@example.com", "点赞测试", "", "")
	rec = doReqWithCookies(h, http.MethodPost, "/api/v1/posts/1/like", "", map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{userCookie}, "203.0.113.5:9000")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"liked":true`) {
		t.Fatalf("like API 失败: code=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = doReqWithCookies(h, http.MethodGet, "/api/v1/posts/counts?ids=1,2", "", nil, []*http.Cookie{userCookie}, "203.0.113.5:9000")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"views":20`) || !strings.Contains(rec.Body.String(), `"liked_ids":[1]`) {
		t.Fatalf("counts API 失败: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Level 4: /uploads/* 正常放行与隐藏/遍历拦截
	rec = doReq(h, http.MethodGet, "/uploads/2026/11/pic.webp", nil, "127.0.0.1:1234")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != cacheControlImmutable ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("/uploads 正常文件响应头不达标: code=%d headers=%v", rec.Code, rec.Header())
	}
	for _, badUpload := range []string{
		"/uploads",
		"/uploads/",
		"/uploads/.tmp/secret.in",
		"/uploads/.hidden",
		"/uploads/../db/zblog.db",
		"/uploads/2026/..%2f.tmp/secret.in",
		"/assets",
		"/assets/",
	} {
		rec = doReq(h, http.MethodGet, badUpload, nil, "127.0.0.1:1234")
		if rec.Code != http.StatusNotFound {
			t.Errorf("非法上传/资产路径 %q 必须被拦截返回 404，实际 %d", badUpload, rec.Code)
		}
	}

	// Level 5: /assets/* 强缓存 + 预压缩
	rec = doReq(h, http.MethodGet, "/assets/style.a1b2c3d4.css", map[string]string{"Accept-Encoding": "br, gzip"}, "127.0.0.1:1234")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "br" ||
		rec.Header().Get("Cache-Control") != cacheControlImmutable ||
		rec.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("/assets 响应异常: code=%d headers=%v", rec.Code, rec.Header())
	}
	// 直访内部伴生后缀必须 404。
	rec = doReq(h, http.MethodGet, "/assets/style.a1b2c3d4.css.br", nil, "127.0.0.1:1234")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("直访 .br 伴生文件应返回 404，实际 %d", rec.Code)
	}

	// 内置泡泡/阿鲁表情 PNG 与 owo.json 直出、ETag 304 及越权拦截。
	rec = doReq(h, http.MethodGet, "/assets/owo/paopao/E591B5E591B5_2x.png", nil, "127.0.0.1:1234")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("Cache-Control") != cacheControlImmutable {
		t.Fatalf("表情图片直出异常: code=%d ct=%q cc=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
	}
	etag := rec.Header().Get("ETag")
	rec304 := doReq(h, http.MethodGet, "/assets/owo/paopao/E591B5E591B5_2x.png", map[string]string{"If-None-Match": etag}, "127.0.0.1:1234")
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("带匹配 ETag 请求表情图片应返回 304，实际 %d", rec304.Code)
	}
	recJSON := doReq(h, http.MethodGet, "/assets/owo/owo.json", nil, "127.0.0.1:1234")
	if recJSON.Code != http.StatusOK || !strings.Contains(recJSON.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("owo.json 直出异常: code=%d ct=%q", recJSON.Code, recJSON.Header().Get("Content-Type"))
	}
	for _, badOwo := range []string{"/assets/owo/QQ/0.gif", "/assets/owo/paopao/not_exists.png", "/assets/owo/../css/base.css"} {
		recBad := doReq(h, http.MethodGet, badOwo, nil, "127.0.0.1:1234")
		if recBad.Code != http.StatusNotFound {
			t.Errorf("非法表情路径 %q 必须返回 404，实际 %d", badOwo, recBad.Code)
		}
	}

	// Level 6: 单跳规范化 301 全组合（含大小写 + 多斜杠 + 尾斜杠 + 旧目录路径 + 历史 Slug 合并单跳）
	redirectCases := []struct {
		target string
		want   string
	}{
		{"/index.html", "/"},
		{"/posts/hello/Index.HTML?utm=1", "/posts/hello.html?utm=1"},
		{"//posts//hello/?a=b", "/posts/hello.html?a=b"},
		{"/page/1", "/"},
		{"/page/1/", "/"},
		{"/categories/go/page/1/", "/categories/go/"},
		{"/POSTS/HELLO", "/posts/hello.html"},
		{"/posts/hello/", "/posts/hello.html"},
		{"/POSTS/HELLO.HTML", "/posts/hello.html"},
		{"/posts/hello.html/", "/posts/hello.html"},
		// 关键测试：大写 + 多斜杠 + 缺尾斜杠 + 历史旧 Slug -> 一次单跳直接 301 到最终新地址！
		{"//POSTS//OLD-SLUG?ref=search", "/posts/hello.html?ref=search"},
		// Level 8: 直接访问历史旧 Slug（兼容旧目录形式与新 .html 形式）
		{"/posts/old-slug/", "/posts/hello.html"},
		{"/posts/old-slug.html", "/posts/hello.html"},
	}
	for _, tc := range redirectCases {
		rec = doReq(h, http.MethodGet, tc.target, nil, "127.0.0.1:1234")
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != tc.want {
			t.Errorf("路径 %q 期望单跳 301 -> %q，实际 code=%d loc=%q", tc.target, tc.want, rec.Code, rec.Header().Get("Location"))
		}
	}

	// 开放重定向防护：//evil.com/ 绝不能 301 跳转。
	rec = doReq(h, http.MethodGet, "//evil.com/", nil, "127.0.0.1:1234")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("//evil.com/ 必须返回 404 禁止开放重定向，实际 code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Level 7: 大小写敏感的 IndexNow Key 文件正常直出，隐藏 .template-version 拦截
	rec = doReq(h, http.MethodGet, "/IndexNowKey-AbCdEf12345678901234567890.txt", nil, "127.0.0.1:1234")
	if rec.Code != http.StatusOK || rec.Body.String() != "IndexNowKey-AbCdEf12345678901234567890" {
		t.Fatalf("IndexNow 密钥文件直出失败: code=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = doReq(h, http.MethodGet, "/.template-version", nil, "127.0.0.1:1234")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("隐藏文件 .template-version 不得暴露，实际 %d", rec.Code)
	}

	// Level 9: 未命中路径与直接请求 /404.html 均返回真实 HTTP 404 状态码与自定义 404 页内容
	for _, notFoundPath := range []string{"/no-such-page/", "/404.html"} {
		rec = doReq(h, http.MethodGet, notFoundPath, nil, "127.0.0.1:1234")
		if rec.Code != http.StatusNotFound {
			t.Errorf("路径 %q 必须强制返回 HTTP 404，实际 %d", notFoundPath, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "CUSTOM-404-PAGE") {
			t.Errorf("路径 %q 未返回静态 404.html 内容: %q", notFoundPath, rec.Body.String())
		}
		if rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
			t.Errorf("404 响应应带 X-Robots-Tag: noindex, nofollow")
		}
	}

	// Draining 切换后 /healthz 立即返回 503
	ts.server.MarkDraining()
	rec = doReq(h, http.MethodGet, "/healthz", nil, "127.0.0.1:1234")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("MarkDraining 后 /healthz 必须返回 503，实际 %d", rec.Code)
	}
}

func TestEncodingSpecificETag_304_AndModTimeDoubleCheck(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	h := ts.server.Handler()

	// 1. 同一 URL 分别以 br / gzip / identity 请求，验证 ETag 互不相同且 Vary 始终存在。
	recBr := doReq(h, http.MethodGet, "/posts/hello.html", map[string]string{"Accept-Encoding": "br, gzip"}, "127.0.0.1:1")
	recGz := doReq(h, http.MethodGet, "/posts/hello.html", map[string]string{"Accept-Encoding": "br;q=0, gzip;q=0.9"}, "127.0.0.1:1")
	recRaw := doReq(h, http.MethodGet, "/posts/hello.html", map[string]string{"Accept-Encoding": "identity"}, "127.0.0.1:1")

	if recBr.Header().Get("Content-Encoding") != "br" || recGz.Header().Get("Content-Encoding") != "gzip" || recRaw.Header().Get("Content-Encoding") != "" {
		t.Fatalf("编码协商失败: br=%q gz=%q raw=%q", recBr.Header().Get("Content-Encoding"), recGz.Header().Get("Content-Encoding"), recRaw.Header().Get("Content-Encoding"))
	}
	for name, r := range map[string]*httptest.ResponseRecorder{"br": recBr, "gz": recGz, "raw": recRaw} {
		if r.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s 响应缺失 Vary: Accept-Encoding", name)
		}
		if r.Header().Get("Cache-Control") != cacheControlHTML {
			t.Errorf("%s 响应 Cache-Control 不符: %q", name, r.Header().Get("Cache-Control"))
		}
	}

	etagBr := recBr.Header().Get("ETag")
	etagGz := recGz.Header().Get("ETag")
	etagRaw := recRaw.Header().Get("ETag")
	if etagBr == "" || etagGz == "" || etagRaw == "" || etagBr == etagGz || etagBr == etagRaw || etagGz == etagRaw {
		t.Fatalf("不同编码 ETag 必须严格区分: br=%q gz=%q raw=%q", etagBr, etagGz, etagRaw)
	}

	// 解压验证内容一致。
	unBr, err := io.ReadAll(brotli.NewReader(bytes.NewReader(recBr.Body.Bytes())))
	if err != nil || string(unBr) != recRaw.Body.String() {
		t.Fatalf("br 解压内容与原文不一致: err=%v", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(recGz.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip reader 失败: %v", err)
	}
	unGz, _ := io.ReadAll(zr)
	_ = zr.Close()
	if string(unGz) != recRaw.Body.String() {
		t.Fatal("gzip 解压内容与原文不一致")
	}

	// 2. 同编码 If-None-Match 命中 304；跨编码绝不误返 304。
	rec304 := doReq(h, http.MethodGet, "/posts/hello.html", map[string]string{
		"Accept-Encoding": "br",
		"If-None-Match":   etagBr,
	}, "127.0.0.1:1")
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("同编码 If-None-Match 预期 304 空体，实际 code=%d len=%d", rec304.Code, rec304.Body.Len())
	}

	recCross := doReq(h, http.MethodGet, "/posts/hello.html", map[string]string{
		"Accept-Encoding": "gzip",
		"If-None-Match":   etagBr, // 拿 br 的 ETag 去要 gzip
	}, "127.0.0.1:1")
	if recCross.Code != http.StatusOK || recCross.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("跨编码 ETag 绝不可误返 304，实际 code=%d enc=%q", recCross.Code, recCross.Header().Get("Content-Encoding"))
	}

	// 3. ModTime 双重校验：人为将 .br 时间拨早于原 .html，验证读侧拒绝陈旧 .br 并安全降级至 .gz。
	brPath := filepath.Join(ts.engine.ActiveReleaseRoot(), "posts", "hello.html.br")
	staleTime := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(brPath, staleTime, staleTime); err != nil {
		t.Fatalf("修改 .br 时间戳失败: %v", err)
	}
	recFallback := doReq(h, http.MethodGet, "/posts/hello.html", map[string]string{"Accept-Encoding": "br, gzip"}, "127.0.0.1:1")
	if recFallback.Code != http.StatusOK || recFallback.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("陈旧 .br 必须被 ModTime 双检跳过并降级至 gzip，实际 code=%d enc=%q", recFallback.Code, recFallback.Header().Get("Content-Encoding"))
	}
}

func TestTrustedProxyRealIP(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	h := ts.server.Handler()

	// 1. 非信任公网直连伪造所有代理头 -> 全部忽略，锁定直连 IP 与 http。
	rec := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"CF-Connecting-IP":  "8.8.8.8",
		"X-Forwarded-For":   "1.1.1.1",
		"X-Forwarded-Proto": "https",
	}, "203.0.113.99:5555")
	if got := rec.Body.String(); got != "ADMIN:/admin/check:203.0.113.99" {
		t.Fatalf("非信任来源不得采信代理头，实际 %q", got)
	}

	// 2. 普通 Nginx/Caddy（信任代理 172.17.0.1）透传客户端伪造的 CF-Connecting-IP 时，
	//    必须以 X-Forwarded-For 最右非信任真实跳为准，绝不被伪造的 CF-Connecting-IP 绕过限流。
	rec = doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"CF-Connecting-IP":  "8.8.8.8",
		"X-Forwarded-For":   "9.9.9.9, 198.51.100.7, 172.17.0.2",
		"X-Forwarded-Proto": "https",
	}, "172.17.0.1:4321")
	if got := rec.Body.String(); got != "ADMIN:/admin/check:198.51.100.7" {
		t.Fatalf("普通反代透传伪造 CF-Connecting-IP 时应取 XFF 右侧真实 IP 198.51.100.7，实际 %q", got)
	}

	// 3. 未显式配置 CF-Connecting-IP 时（默认 X-Forwarded-For），即使 XFF 无非信任跳也不得隐式采信伪造的 CF-Connecting-IP。
	rec = doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"CF-Connecting-IP":  "198.51.100.42",
		"X-Real-IP":         "198.51.100.43",
		"X-Forwarded-For":   "172.17.0.2",
		"X-Forwarded-Proto": "https",
	}, "127.0.0.1:4321")
	if got := rec.Body.String(); got != "ADMIN:/admin/check:172.17.0.2" {
		t.Fatalf("未配置请求头时不得隐式采信 CF-Connecting-IP/X-Real-IP，实际 %q", got)
	}

	// 显式启用 CF-Connecting-IP 后可正常提取 CF-Connecting-IP。
	ts.server.SetRealIPHeader("CF-Connecting-IP")
	recCF := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"CF-Connecting-IP":  "198.51.100.42",
		"X-Forwarded-For":   "172.17.0.2",
		"X-Forwarded-Proto": "https",
	}, "127.0.0.1:4321")
	if got := recCF.Body.String(); got != "ADMIN:/admin/check:198.51.100.42" {
		t.Fatalf("显式配置 CF-Connecting-IP 后解析错误，实际 %q", got)
	}
	ts.server.SetRealIPHeader(domain.DefaultRealIPHeader)

	// 4. 多行 X-Forwarded-For Header（客户端伪造首行，信任反代追加第二行真实客户端 IP）必须取最右真实跳。
	multiReq := httptest.NewRequest(http.MethodGet, "/admin/check", nil)
	multiReq.RemoteAddr = "127.0.0.1:4321"
	multiReq.Header.Add("X-Forwarded-For", "1.1.1.1")
	multiReq.Header.Add("X-Forwarded-For", "203.0.113.88, 172.17.0.2")
	multiReq.Header.Add("X-Forwarded-Proto", "http, https")
	multiRec := httptest.NewRecorder()
	h.ServeHTTP(multiRec, multiReq)
	if got := multiRec.Body.String(); got != "ADMIN:/admin/check:203.0.113.88" {
		t.Fatalf("多行 XFF 应采信最右非信任真实 IP 203.0.113.88，实际 %q", got)
	}
}

func TestTrustedProxyRealIP_CustomHeaderAndHotReload(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	h := ts.server.Handler()

	// 1. 默认 X-Forwarded-For 模式下应忽略未配置的 EO-Connecting-IP，取 XFF 最右非信任真实 IP。
	if got := ts.server.RealIPHeader(); got != domain.DefaultRealIPHeader {
		t.Fatalf("默认 RealIPHeader 应为 %q，实际 %q", domain.DefaultRealIPHeader, got)
	}
	recDefaultXFF := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"EO-Connecting-IP":  "8.8.8.8",
		"X-Forwarded-For":   "203.0.113.55, 172.17.0.2",
		"X-Forwarded-Proto": "https",
	}, "172.17.0.1:4321")
	if got := recDefaultXFF.Body.String(); got != "ADMIN:/admin/check:203.0.113.55" {
		t.Fatalf("默认应忽略伪造 EO-Connecting-IP 并提取 XFF 203.0.113.55，实际 %q", got)
	}

	// 显式配置 EO-Connecting-IP 后优先提取腾讯云 EO 请求头。
	ts.server.SetRealIPHeader("EO-Connecting-IP")
	recEO := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"EO-Connecting-IP":  "198.51.100.66",
		"X-Forwarded-For":   "203.0.113.55, 172.17.0.2",
		"X-Forwarded-Proto": "https",
	}, "172.17.0.1:4321")
	if got := recEO.Body.String(); got != "ADMIN:/admin/check:198.51.100.66" {
		t.Fatalf("显式配置 EO-Connecting-IP 后应优先提取，实际 %q", got)
	}

	// 2. 非信任直连伪造 EO-Connecting-IP 必须被强制忽略。
	recUntrusted := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"EO-Connecting-IP": "8.8.8.8",
		"X-Forwarded-For":  "1.1.1.1",
	}, "203.0.113.99:5555")
	if got := recUntrusted.Body.String(); got != "ADMIN:/admin/check:203.0.113.99" {
		t.Fatalf("非信任来源不得采信 EO-Connecting-IP，实际 %q", got)
	}

	// 3. 运行时热切换为自定义 CDN 请求头 Ali-CDN-Real-IP 立即生效。
	ts.server.SetRealIPHeader("Ali-CDN-Real-IP")
	recAli := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"Ali-CDN-Real-IP":  "198.51.100.77",
		"EO-Connecting-IP": "198.51.100.66",
		"X-Forwarded-For":  "203.0.113.55",
	}, "127.0.0.1:4321")
	if got := recAli.Body.String(); got != "ADMIN:/admin/check:198.51.100.77" {
		t.Fatalf("热切换真实 IP 请求头为 Ali-CDN-Real-IP 未立即生效，实际 %q", got)
	}

	// 4. 运行时切换回 X-Forwarded-For 时跳过 EO-Connecting-IP 直接按 XFF 最右非信任跳提取。
	ts.server.SetRealIPHeader("X-Forwarded-For")
	recXFF := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"EO-Connecting-IP": "198.51.100.66",
		"X-Forwarded-For":  "198.51.100.88, 172.17.0.2",
	}, "172.17.0.1:4321")
	if got := recXFF.Body.String(); got != "ADMIN:/admin/check:198.51.100.88" {
		t.Fatalf("切换为 X-Forwarded-For 模式时应提取 198.51.100.88，实际 %q", got)
	}

	// 5. 指定请求头缺失或内容非法时，仅安全回退至 X-Forwarded-For，不隐式采信未配置的 X-Real-IP。
	ts.server.SetRealIPHeader("EO-Connecting-IP")
	recFallback := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"EO-Connecting-IP": "not-an-ip",
		"X-Real-IP":        "198.51.100.91",
		"X-Forwarded-For":  "198.51.100.92, 172.17.0.2",
	}, "127.0.0.1:4321")
	if got := recFallback.Body.String(); got != "ADMIN:/admin/check:198.51.100.92" {
		t.Fatalf("EO-Connecting-IP 非法时应仅回退至 XFF 198.51.100.92，实际 %q", got)
	}
	recNoXFF := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"EO-Connecting-IP": "not-an-ip",
		"X-Real-IP":        "198.51.100.91",
	}, "127.0.0.1:4321")
	if got := recNoXFF.Body.String(); got != "ADMIN:/admin/check:127.0.0.1" {
		t.Fatalf("EO-Connecting-IP 非法且无 XFF 时应回退直连 IP 127.0.0.1，实际 %q", got)
	}
}

func TestTrustedProxyRealIP_TrustedProxiesHotReload(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	h := ts.server.Handler()

	// 1. 默认白名单下，CDN 节点公网直连不予信任，强制锁定为节点 IP。
	recDefault := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"X-Real-IP":       "64.120.94.154",
		"X-Forwarded-For": "64.120.94.154",
	}, "203.0.113.20:443")
	if got := recDefault.Body.String(); got != "ADMIN:/admin/check:203.0.113.20" {
		t.Fatalf("默认未信任 CDN 节点直连应锁定节点 IP 203.0.113.20，实际 %q", got)
	}

	// 2. 热更新信任反代列表加入 0.0.0.0/0（同时含内网/Docker 网段），立即生效。
	ts.server.SetTrustedProxies("127.0.0.1/32, ::1/128, 172.16.0.0/12, 192.168.0.0/16, 0.0.0.0/0")
	recCDNDirect := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"X-Forwarded-For":   "64.120.94.154",
		"X-Forwarded-Proto": "https",
	}, "203.0.113.20:443")
	if got := recCDNDirect.Body.String(); got != "ADMIN:/admin/check:64.120.94.154" {
		t.Fatalf("热更新加入 0.0.0.0/0 后应识别真实客户端 IP 64.120.94.154，实际 %q", got)
	}

	// 3. 含 0.0.0.0/0 时，跳过具体可信代理 172.17.0.2 并采信最右非具体代理跳 64.120.94.154，
	//    不被最左伪造 IPv4/IPv6 穿透覆盖。
	recViaNginx := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"X-Forwarded-For":   "1.2.3.4, 64.120.94.154, 172.17.0.2",
		"X-Forwarded-Proto": "https",
	}, "172.17.0.1:4321")
	if got := recViaNginx.Body.String(); got != "ADMIN:/admin/check:64.120.94.154" {
		t.Fatalf("含 0.0.0.0/0 时应提取最右非具体代理 IP 64.120.94.154，实际 %q", got)
	}
	recSpoofV6 := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"X-Forwarded-For":   "2001:db8::1, 64.120.94.154",
		"X-Forwarded-Proto": "https",
	}, "203.0.113.20:443")
	if got := recSpoofV6.Body.String(); got != "ADMIN:/admin/check:64.120.94.154" {
		t.Fatalf("含 0.0.0.0/0 时不应被最左 IPv6 伪造跳劫持，实际 %q", got)
	}

	// 4. 切换请求头为 X-Real-IP（含单跳与多跳场景），均取最右非具体代理跳 64.120.94.154。
	ts.server.SetRealIPHeader("X-Real-IP")
	recXRealSingle := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"X-Real-IP": "64.120.94.154",
	}, "203.0.113.20:443")
	if got := recXRealSingle.Body.String(); got != "ADMIN:/admin/check:64.120.94.154" {
		t.Fatalf("X-Real-IP 单跳解析异常，实际 %q", got)
	}
	recXRealMulti := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"X-Real-IP": "1.2.3.4, 64.120.94.154",
	}, "172.17.0.1:4321")
	if got := recXRealMulti.Body.String(); got != "ADMIN:/admin/check:64.120.94.154" {
		t.Fatalf("X-Real-IP 多跳含 0.0.0.0/0 时应取最右有效 IP 64.120.94.154，实际 %q", got)
	}

	// 5. 传入空串热回退默认白名单，公网 CDN 节点直连重新被锁定。
	ts.server.SetTrustedProxies("")
	recReset := doReq(h, http.MethodGet, "/admin/check", map[string]string{
		"X-Real-IP":       "64.120.94.154",
		"X-Forwarded-For": "64.120.94.154",
	}, "203.0.113.20:443")
	if got := recReset.Body.String(); got != "ADMIN:/admin/check:203.0.113.20" {
		t.Fatalf("清空热回退后应重新拒绝未信任节点直连，实际 %q", got)
	}
}

func TestConcurrentRead_DuringL1PatchAndL2Switch_Zero404ZeroCorrupt(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	h := ts.server.Handler()
	ctx := context.Background()

	var (
		stopFlag  atomic.Bool
		errCount  atomic.Int64
		readCount atomic.Int64
		firstErr  sync.Once
		errMsg    string
	)
	recordErr := func(msg string) {
		errCount.Add(1)
		firstErr.Do(func() { errMsg = msg })
	}

	// 启动 6 个并发读协程混合请求 br / gzip / identity 下的文章页、首页与静态资产。
	var readers sync.WaitGroup
	encodings := []string{"br, gzip", "gzip", "identity"}
	for i := 0; i < 6; i++ {
		readers.Add(1)
		enc := encodings[i%len(encodings)]
		go func(acceptEnc string) {
			defer readers.Done()
			for !stopFlag.Load() {
				// 读文章页并校验 Content-Length 与实际响应体一致、解压完整无半写
				rec := doReq(h, http.MethodGet, "/posts/hello.html", map[string]string{"Accept-Encoding": acceptEnc}, "127.0.0.1:1000")
				if rec.Code != http.StatusOK {
					recordErr(fmt.Sprintf("并发读文章页状态码非 200: %d", rec.Code))
					return
				}
				if cl := rec.Header().Get("Content-Length"); cl != fmt.Sprintf("%d", rec.Body.Len()) {
					recordErr(fmt.Sprintf("Content-Length 漂移: header=%s actual=%d", cl, rec.Body.Len()))
					return
				}
				body, err := decodeResponseBody(rec)
				if err != nil {
					recordErr(fmt.Sprintf("并发读解压失败(enc=%s): %v", rec.Header().Get("Content-Encoding"), err))
					return
				}
				if !strings.HasPrefix(body, "<!doctype html>") || !strings.HasSuffix(body, "</html>") || !strings.Contains(body, "POST:hello:") {
					recordErr(fmt.Sprintf("读到半写或错配 HTML: %q", body))
					return
				}

				// 读静态资产与首页确保 L2 软链切换期间零 404
				recHome := doReq(h, http.MethodGet, "/", map[string]string{"Accept-Encoding": acceptEnc}, "127.0.0.1:1000")
				if recHome.Code != http.StatusOK {
					recordErr(fmt.Sprintf("并发读首页状态码非 200: %d", recHome.Code))
					return
				}
				recAsset := doReq(h, http.MethodGet, "/assets/style.a1b2c3d4.css", map[string]string{"Accept-Encoding": acceptEnc}, "127.0.0.1:1000")
				if recAsset.Code != http.StatusOK {
					recordErr(fmt.Sprintf("并发读资产状态码非 200: %d", recAsset.Code))
					return
				}
				readCount.Add(1)
			}
		}(enc)
	}

	// 连续执行 12 轮 L1 Patch + 6 轮 L2 全量软链切换。
	for round := 1; round <= 12; round++ {
		p, err := ts.store.GetPostBySlug(ctx, "hello")
		if err != nil {
			t.Fatalf("读取文章失败: %v", err)
		}
		p.ContentHTML = fmt.Sprintf("<p>PATCH-ROUND-%02d</p>", round)
		if _, err := ts.store.UpdatePost(ctx, p, nil); err != nil {
			t.Fatalf("更新文章失败: %v", err)
		}
		kind := domain.BuildKindPatch
		if round%2 == 0 {
			kind = domain.BuildKindFull
		}
		if err := ts.engine.TriggerAndWait(ctx, domain.BuildEvent{
			Kind:     kind,
			PostSlug: "hello",
			Reason:   fmt.Sprintf("stress-%d", round),
		}, 5*time.Second); err != nil {
			t.Fatalf("压测构建轮次 %d (%s) 失败: %v", round, kind, err)
		}
	}

	stopFlag.Store(true)
	readers.Wait()

	if errCount.Load() > 0 {
		t.Fatalf("并发读写压测出现 %d 次错误，首错: %s", errCount.Load(), errMsg)
	}
	if readCount.Load() == 0 {
		t.Fatal("并发读协程未执行任何请求")
	}

	// 最终校验读到最新第 12 轮内容。
	finalRec := doReq(h, http.MethodGet, "/posts/hello.html", map[string]string{"Accept-Encoding": "br"}, "127.0.0.1:1000")
	finalBody, err := decodeResponseBody(finalRec)
	if err != nil || !strings.Contains(finalBody, "PATCH-ROUND-12") {
		t.Fatalf("最终内容未更新至 PATCH-ROUND-12: err=%v body=%q", err, finalBody)
	}
}

func TestRateLimit_HeadMethod_AndRecovery(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	h := ts.server.Handler()

	// 1. HEAD 请求仅返回响应头与 Content-Length，不返回响应体。
	rec := doReq(h, http.MethodHead, "/posts/hello.html", map[string]string{"Accept-Encoding": "br"}, "127.0.0.1:1")
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Encoding") != "br" || rec.Header().Get("ETag") == "" {
		t.Fatalf("HEAD 请求响应异常: code=%d bodyLen=%d headers=%v", rec.Code, rec.Body.Len(), rec.Header())
	}

	// 2. API 限流（点赞限制每分钟 20 次，第 21 次应返回 429）。
	_, rateCookie := ts.createUserAndLoginCookie(t, "rate_liker", "rate_liker@example.com", "限流测试", "", "")
	for i := 0; i < 20; i++ {
		r := doReqWithCookies(h, http.MethodPost, "/api/v1/posts/1/like", "", map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{rateCookie}, "198.51.100.88:1234")
		if r.Code != http.StatusOK {
			t.Fatalf("第 %d 次点赞不应触发限流，实际 %d body=%s", i+1, r.Code, r.Body.String())
		}
	}
	r429 := doReqWithCookies(h, http.MethodPost, "/api/v1/posts/1/like", "", map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{rateCookie}, "198.51.100.88:1234")
	if r429.Code != http.StatusTooManyRequests {
		t.Fatalf("超频点赞必须返回 429，实际 %d", r429.Code)
	}

	// 3. Recovery 中间件兜底 Panic 返回 500。
	quietLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	panicHandler := RecoveryMiddleware(quietLogger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	pRec := doReq(panicHandler, http.MethodGet, "/", nil, "127.0.0.1:1")
	if pRec.Code != http.StatusInternalServerError {
		t.Fatalf("Panic 应被 Recovery 中间件捕获并返回 500，实际 %d", pRec.Code)
	}
}

type stubCommentService struct {
	mu          sync.Mutex
	nextStatus  domain.CommentStatus
	nextErr     error
	lastInput   domain.CommentCreateInput
	publicItems []domain.PublicComment
}

func (s *stubCommentService) ListPublic(_ context.Context, _ domain.CommentTargetType, targetID int64, page, pageSize int) (*domain.CommentListResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if targetID == 404 {
		return nil, domain.ErrNotFound
	}
	return &domain.CommentListResult{
		Items:      append([]domain.PublicComment(nil), s.publicItems...),
		Total:      len(s.publicItems) + 1,
		TotalRoots: len(s.publicItems),
		Page:       page,
		PageSize:   pageSize,
		TotalPages: 1,
	}, nil
}

func (s *stubCommentService) SubmitPublic(_ context.Context, input domain.CommentCreateInput) (*domain.PublicComment, domain.CommentStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastInput = input
	if s.nextErr != nil {
		return nil, "", s.nextErr
	}
	if strings.TrimSpace(input.AuthorName) == "" {
		return nil, "", domain.NewValidationError("author_name", "昵称不能为空")
	}
	if strings.TrimSpace(input.Content) == "" {
		return nil, "", domain.NewValidationError("content", "评论内容不能为空")
	}
	if input.TargetID == 404 {
		return nil, "", domain.ErrNotFound
	}
	st := s.nextStatus
	if st == "" {
		st = domain.CommentStatusApproved
	}
	c := &domain.PublicComment{
		ID:              101,
		RootID:          101,
		UserID:          input.UserID,
		AuthorName:      input.AuthorName,
		AuthorEmailHash: "abc123hash",
		AuthorURL:       input.AuthorURL,
		AuthorAvatar:    input.AuthorAvatar,
		ContentHTML:     "<p>" + input.Content + "</p>",
		CreatedAt:       time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC),
	}
	return c, st, nil
}

func (s *stubCommentService) ListAdmin(context.Context, domain.CommentFilter) (*domain.PagedResult[domain.Comment], error) {
	return &domain.PagedResult[domain.Comment]{}, nil
}
func (s *stubCommentService) UpdateStatus(context.Context, int64, domain.CommentStatus) (*domain.Comment, error) {
	return nil, nil
}
func (s *stubCommentService) AdminReply(context.Context, int64, domain.AdminReplyInput) (*domain.Comment, error) {
	return nil, nil
}
func (s *stubCommentService) Delete(context.Context, int64) (int64, error) { return 0, nil }
func (s *stubCommentService) Stats(context.Context) (domain.CommentStats, error) {
	return domain.CommentStats{}, nil
}

func doJSONReq(h http.Handler, method, target, body string, headers map[string]string, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPublicCommentsAPI(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	ctx := context.Background()

	// 1. 未注入 Comments 服务时：评论接口返回 503，但原有阅读量/计数接口不受影响。
	rec503 := doReq(ts.server.Handler(), http.MethodGet, "/api/v1/comments?target_type=post&target_id=1", nil, "203.0.113.10:1000")
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("未注入评论服务时应返回 503，实际 %d", rec503.Code)
	}

	// 构造注入了 stubCommentService 的 Server。
	commentSvc := &stubCommentService{
		publicItems: []domain.PublicComment{
			{
				ID:              1,
				RootID:          1,
				AuthorName:      "访客甲",
				AuthorEmailHash: "deadbeef",
				ContentHTML:     "<p>写得真好</p>",
				CreatedAt:       time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC),
				Replies: []domain.PublicComment{
					{
						ID:            2,
						RootID:        1,
						AuthorName:    "博主",
						IsAdmin:       true,
						ReplyToAuthor: "访客甲",
						ContentHTML:   "<p>感谢支持</p>",
						CreatedAt:     time.Date(2026, 11, 24, 12, 5, 0, 0, time.UTC),
					},
				},
			},
		},
	}
	quietLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// 未注入 Users 服务时，带 CSRF 头的 POST /api/v1/comments 应返回 503。
	srvNoUsers := NewServer(Dependencies{
		Config:   ts.cfg,
		Store:    ts.store,
		SSG:      ts.engine,
		Stats:    ts.stats,
		Comments: commentSvc,
		Logger:   quietLogger,
	})
	if recNoUser := doJSONReq(srvNoUsers.Handler(), http.MethodPost, "/api/v1/comments", `{"target_type":"post","target_id":1,"content":"hi"}`, map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, "203.0.113.10:1000"); recNoUser.Code != http.StatusServiceUnavailable {
		t.Fatalf("未注入 Users 时 POST 评论应返回 503，实际 %d", recNoUser.Code)
	}

	srv := NewServer(Dependencies{
		Config:   ts.cfg,
		Store:    ts.store,
		SSG:      ts.engine,
		Stats:    ts.stats,
		Comments: commentSvc,
		Users:    ts.users,
		Logger:   quietLogger,
	})
	h := srv.Handler()

	// 2. GET /api/v1/comments 正常返回（默认 builtin），含 no-store / noindex，绝不泄露 author_email 或 ip_hash。
	rec := doReq(h, http.MethodGet, "/api/v1/comments?target_type=post&target_id=1&page=1&page_size=20", nil, "203.0.113.11:1000")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("GET 评论列表响应异常: code=%d headers=%v", rec.Code, rec.Header())
	}
	rawBody := rec.Body.String()
	if strings.Contains(rawBody, "author_email\"") || strings.Contains(rawBody, "ip_hash") {
		t.Fatalf("公开评论响应严禁包含 author_email 或 ip_hash: %s", rawBody)
	}
	var listResp struct {
		Enabled    bool                   `json:"enabled"`
		Moderation bool                   `json:"moderation"`
		Items      []domain.PublicComment `json:"items"`
		Total      int                    `json:"total"`
		RootTotal  int                    `json:"root_total"`
		Page       int                    `json:"page"`
		PageSize   int                    `json:"page_size"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("解析 GET 评论列表 JSON 失败: %v", err)
	}
	if !listResp.Enabled || listResp.Moderation || len(listResp.Items) != 1 || listResp.Total != 2 || listResp.RootTotal != 1 {
		t.Fatalf("GET 评论列表字段不符: %+v", listResp)
	}

	// 非法查询参数返回 400。
	if bad := doReq(h, http.MethodGet, "/api/v1/comments?target_type=invalid&target_id=1", nil, "203.0.113.11:1000"); bad.Code != http.StatusBadRequest {
		t.Fatalf("非法 target_type 应返回 400，实际 %d", bad.Code)
	}
	if bad := doReq(h, http.MethodGet, "/api/v1/comments?target_type=post&target_id=0", nil, "203.0.113.11:1000"); bad.Code != http.StatusBadRequest {
		t.Fatalf("非法 target_id 应返回 400，实际 %d", bad.Code)
	}

	// 2.5. CSRF 与未登录拦截校验。
	payload := `{"target_type":"post","target_id":1,"author_name":"伪造名","author_email":"spoof@evil.com","author_url":"https://evil.example.com","content":"很有帮助"}`
	if recCSRF := doJSONReq(h, http.MethodPost, "/api/v1/comments", payload, nil, "203.0.113.12:1000"); recCSRF.Code != http.StatusForbidden {
		t.Fatalf("缺少 X-Requested-With 发表评论应返回 403，实际 %d", recCSRF.Code)
	}
	rec401 := doJSONReq(h, http.MethodPost, "/api/v1/comments", payload, map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, "203.0.113.12:1000")
	if rec401.Code != http.StatusUnauthorized || !strings.Contains(rec401.Body.String(), `"AUTH_REQUIRED"`) {
		t.Fatalf("未登录发表评论应返回 401 AUTH_REQUIRED，实际 %d body=%s", rec401.Code, rec401.Body.String())
	}

	// 3. POST /api/v1/comments 登录态正常通过返回 201：验证服务端强制覆盖身份字段、RealIP 透传与超长 UserAgent 截断，且响应无明文邮箱。
	commentUser, userCookie := ts.createUserAndLoginCookie(t, "cmt_user", "real-user@example.com", "真实用户", "https://real-user.example.com", "/uploads/avatar.webp")
	longUA := strings.Repeat("中", 260)
	rec201 := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", payload, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
		"User-Agent":       longUA,
		"X-Forwarded-For":  "198.51.100.55",
	}, []*http.Cookie{userCookie}, "172.17.0.1:4321")
	if rec201.Code != http.StatusCreated {
		t.Fatalf("POST 审核通过评论应返回 201，实际 %d body=%s", rec201.Code, rec201.Body.String())
	}
	if strings.Contains(rec201.Body.String(), "real-user@example.com") || strings.Contains(rec201.Body.String(), "spoof@evil.com") || strings.Contains(rec201.Body.String(), `"author_email"`) {
		t.Fatalf("POST 响应严禁回显 author_email: %s", rec201.Body.String())
	}
	commentSvc.mu.Lock()
	gotInput := commentSvc.lastInput
	commentSvc.mu.Unlock()
	if gotInput.UserID == nil || *gotInput.UserID != commentUser.ID ||
		gotInput.AuthorName != "真实用户" ||
		gotInput.AuthorEmail != "real-user@example.com" ||
		gotInput.AuthorURL != "https://real-user.example.com" ||
		gotInput.AuthorAvatar != "/uploads/avatar.webp" {
		t.Fatalf("服务端未强制覆盖评论作者信息，防止伪造失败: %+v", gotInput)
	}
	if gotInput.ClientIP != "198.51.100.55" {
		t.Fatalf("POST 未注入 TrustedProxyRealIP，期望 198.51.100.55 实际 %q", gotInput.ClientIP)
	}
	if len([]rune(gotInput.UserAgent)) != 200 {
		t.Fatalf("超长 UserAgent 应按 rune 截断为 200 字符，实际 %d", len([]rune(gotInput.UserAgent)))
	}

	// 4. 先审后发（pending）返回 202 Accepted 与中文提示。
	commentSvc.mu.Lock()
	commentSvc.nextStatus = domain.CommentStatusPending
	commentSvc.mu.Unlock()
	rec202 := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", payload, map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{userCookie}, "203.0.113.22:1000")
	if rec202.Code != http.StatusAccepted || !strings.Contains(rec202.Body.String(), "审核通过后展示") {
		t.Fatalf("待审评论应返回 202 与中文提示，实际 code=%d body=%s", rec202.Code, rec202.Body.String())
	}

	// 5. 校验错误返回 400，目标不存在返回 404。
	rec400 := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", `{"target_type":"post","target_id":1,"content":"   "}`, map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{userCookie}, "203.0.113.23:1000")
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("校验失败应返回 400，实际 %d body=%s", rec400.Code, rec400.Body.String())
	}
	rec404 := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", `{"target_type":"post","target_id":404,"content":"不存在"}`, map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{userCookie}, "203.0.113.24:1000")
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("目标不存在应返回 404，实际 %d", rec404.Code)
	}

	// 6. 请求体超过 32 KB 被拒绝返回 413。
	oversize := fmt.Sprintf(`{"target_type":"post","target_id":1,"content":"%s"}`, strings.Repeat("a", 33*1024))
	rec413 := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", oversize, map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{userCookie}, "203.0.113.25:1000")
	if rec413.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超过 32KB 评论请求体必须返回 413，实际 %d body=%s", rec413.Code, rec413.Body.String())
	}

	// 7. 独立防灌水滑窗限流：同一 RealIP 每分钟最多 5 次，第 6 次返回 429。
	commentSvc.mu.Lock()
	commentSvc.nextStatus = domain.CommentStatusApproved
	commentSvc.mu.Unlock()
	for i := 0; i < 5; i++ {
		r := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", payload, map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{userCookie}, "198.51.100.77:5000")
		if r.Code != http.StatusCreated {
			t.Fatalf("第 %d 次评论不应触发限流，实际 %d body=%s", i+1, r.Code, r.Body.String())
		}
	}
	rec429 := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", payload, map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{userCookie}, "198.51.100.77:5000")
	if rec429.Code != http.StatusTooManyRequests {
		t.Fatalf("第 6 次评论必须触发 429 限流，实际 %d", rec429.Code)
	}

	// 8. 站点切换为非 builtin 模式（如 giscus）时：GET 返回 enabled=false 空列表，POST 返回 403。
	if err := ts.store.SetSettings(ctx, map[string]string{domain.SettingCommentProvider: "giscus"}); err != nil {
		t.Fatalf("切换 comment_provider 失败: %v", err)
	}
	recDisabled := doReq(h, http.MethodGet, "/api/v1/comments?target_type=post&target_id=1", nil, "203.0.113.30:1000")
	if recDisabled.Code != http.StatusOK || !strings.Contains(recDisabled.Body.String(), `"enabled":false`) || !strings.Contains(recDisabled.Body.String(), `"items":[]`) {
		t.Fatalf("非 builtin 模式下 GET 应返回 enabled=false 空列表，实际 code=%d body=%s", recDisabled.Code, recDisabled.Body.String())
	}
	rec403 := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", payload, map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{userCookie}, "203.0.113.31:1000")
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("非 builtin 模式下 POST 必须返回 403，实际 %d", rec403.Code)
	}
}

func TestUserAuthEndpoints_CSRF_Validation_AndKickOffline(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	ctx := context.Background()
	commentSvc := &stubCommentService{}
	quietLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(Dependencies{
		Config:   ts.cfg,
		Store:    ts.store,
		SSG:      ts.engine,
		Stats:    ts.stats,
		Comments: commentSvc,
		Users:    ts.users,
		Logger:   quietLogger,
	})
	h := srv.Handler()

	// 1. GET /api/v1/auth/me 带过期/无效 Cookie 时自动清除双 Cookie。
	staleSess := &http.Cookie{Name: UserSessionCookieName, Value: "invalid-token"}
	staleHint := &http.Cookie{Name: UserHintCookieName, Value: "1"}
	recMe := doReqWithCookies(h, http.MethodGet, "/api/v1/auth/me", "", nil, []*http.Cookie{staleSess, staleHint}, "203.0.113.40:1000")
	if recMe.Code != http.StatusOK || recMe.Header().Get("Cache-Control") != "no-store" || recMe.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("GET /api/v1/auth/me 响应异常: code=%d headers=%v", recMe.Code, recMe.Header())
	}
	var meStatus domain.AuthStatusResult
	if err := json.Unmarshal(recMe.Body.Bytes(), &meStatus); err != nil {
		t.Fatal(err)
	}
	if meStatus.Authenticated || !meStatus.RegistrationEnabled || !meStatus.SMTPConfigured {
		t.Fatalf("初始 /auth/me 状态异常: %+v", meStatus)
	}
	clearedCookies := map[string]*http.Cookie{}
	for _, c := range recMe.Result().Cookies() {
		clearedCookies[c.Name] = c
	}
	if c := clearedCookies[UserSessionCookieName]; c == nil || c.MaxAge >= 0 || !c.HttpOnly || c.Path != "/" {
		t.Fatalf("无效会话未自动清除 zblog_user_session: %+v", c)
	}
	if c := clearedCookies[UserHintCookieName]; c == nil || c.MaxAge >= 0 || c.HttpOnly || c.Path != "/" {
		t.Fatalf("无效会话未自动清除 zblog_user_hint: %+v", c)
	}

	// 2. 双重 CSRF 防护：缺 X-Requested-With 或跨站 Origin 拦截返回 403，信任源放行。
	if r := doJSONReq(h, http.MethodPost, "/api/v1/auth/send-code", `{"email":"new@example.com"}`, nil, "203.0.113.41:1000"); r.Code != http.StatusForbidden {
		t.Fatalf("缺 X-Requested-With 应返回 403，实际 %d", r.Code)
	}
	if r := doJSONReq(h, http.MethodPost, "/api/v1/auth/send-code", `{"email":"new@example.com"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
		"Origin":           "https://evil.example",
		"Sec-Fetch-Site":   "cross-site",
	}, "203.0.113.41:1000"); r.Code != http.StatusForbidden {
		t.Fatalf("跨站 Origin 请求应返回 403，实际 %d", r.Code)
	}

	// 3. 未配置 SMTP 时 send-code 返回 503；恢复后使用信任源 SiteURL 发码成功并返回 200。
	ts.emailSender.setActive(false)
	if r := doJSONReq(h, http.MethodPost, "/api/v1/auth/send-code", `{"email":"newuser@example.com"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, "203.0.113.42:1000"); r.Code != http.StatusServiceUnavailable {
		t.Fatalf("无可用 SMTP 时 send-code 应返回 503，实际 %d body=%s", r.Code, r.Body.String())
	}
	ts.emailSender.setActive(true)
	recCode := doJSONReq(h, http.MethodPost, "/api/v1/auth/send-code", `{"email":"newuser@example.com"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
		"Origin":           "https://blog.example.com",
		"Sec-Fetch-Site":   "cross-site",
	}, "203.0.113.42:1000")
	if recCode.Code != http.StatusOK || !strings.Contains(recCode.Body.String(), `"sent":true`) {
		t.Fatalf("可信源发码应成功返回 200，实际 %d body=%s", recCode.Code, recCode.Body.String())
	}
	code := ts.emailSender.lastCode()
	if len(code) != 6 {
		t.Fatalf("未从邮件正文提取到 6 位验证码: %q", code)
	}
	// 同邮箱 60s 冷却触发 429。
	if r := doJSONReq(h, http.MethodPost, "/api/v1/auth/send-code", `{"email":"newuser@example.com"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, "203.0.113.42:1000"); r.Code != http.StatusTooManyRequests {
		t.Fatalf("重复发码应返回 429，实际 %d", r.Code)
	}

	// 4. 注册成功返回 201 与双 Cookie（HttpOnly 会话 + 可读 hint="1" + HTTPS Secure=true）。
	regBody := fmt.Sprintf(`{"username":"alice_web","email":"newuser@example.com","code":"%s","password":"StrongPass123!","nickname":"Web爱丽丝"}`, code)
	recReg := doJSONReq(h, http.MethodPost, "/api/v1/auth/register", regBody, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, "203.0.113.42:1000")
	if recReg.Code != http.StatusCreated || !strings.Contains(recReg.Body.String(), `"authenticated":true`) {
		t.Fatalf("注册应返回 201，实际 %d body=%s", recReg.Code, recReg.Body.String())
	}
	regCookies := map[string]*http.Cookie{}
	for _, c := range recReg.Result().Cookies() {
		regCookies[c.Name] = c
	}
	sessCookie := regCookies[UserSessionCookieName]
	hintCookie := regCookies[UserHintCookieName]
	if sessCookie == nil || !sessCookie.HttpOnly || !sessCookie.Secure || sessCookie.SameSite != http.SameSiteLaxMode || sessCookie.Path != "/" {
		t.Fatalf("zblog_user_session Cookie 属性不符合要求: %+v", sessCookie)
	}
	if hintCookie == nil || hintCookie.Value != "1" || hintCookie.HttpOnly || !hintCookie.Secure || hintCookie.SameSite != http.SameSiteLaxMode || hintCookie.Path != "/" {
		t.Fatalf("zblog_user_hint Cookie 属性不符合要求: %+v", hintCookie)
	}

	// 5. PUT /api/v1/auth/profile（未认证 401 -> 认证 200）与 PUT /api/v1/auth/password（下发新 Cookie、旧 Cookie 失效）。
	if r := doJSONReq(h, http.MethodPut, "/api/v1/auth/profile", `{"nickname":"匿名篡改"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, "203.0.113.43:1000"); r.Code != http.StatusUnauthorized || !strings.Contains(r.Body.String(), `"AUTH_REQUIRED"`) {
		t.Fatalf("未认证更新资料应返回 401 AUTH_REQUIRED，实际 %d body=%s", r.Code, r.Body.String())
	}
	recProf := doReqWithCookies(h, http.MethodPut, "/api/v1/auth/profile", `{"nickname":"爱丽丝改名","avatar":"/uploads/a.webp","website":"https://alice.example.com","bio":"Hello"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, []*http.Cookie{sessCookie}, "203.0.113.43:1000")
	if recProf.Code != http.StatusOK || !strings.Contains(recProf.Body.String(), `"爱丽丝改名"`) {
		t.Fatalf("更新资料失败: %d %s", recProf.Code, recProf.Body.String())
	}

	recPwd := doReqWithCookies(h, http.MethodPut, "/api/v1/auth/password", `{"current_password":"StrongPass123!","new_password":"NewStrongPass456!"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, []*http.Cookie{sessCookie}, "203.0.113.43:1000")
	if recPwd.Code != http.StatusOK || !strings.Contains(recPwd.Body.String(), `"updated":true`) {
		t.Fatalf("修改密码失败: %d %s", recPwd.Code, recPwd.Body.String())
	}
	var newSessCookie *http.Cookie
	for _, c := range recPwd.Result().Cookies() {
		if c.Name == UserSessionCookieName {
			newSessCookie = c
		}
	}
	if newSessCookie == nil || newSessCookie.Value == sessCookie.Value {
		t.Fatalf("改密后必须签发新会话 Cookie")
	}
	if r := doReqWithCookies(h, http.MethodPut, "/api/v1/auth/profile", `{"nickname":"旧会话"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, []*http.Cookie{sessCookie}, "203.0.113.43:1000"); r.Code != http.StatusUnauthorized {
		t.Fatalf("改密后旧会话应失效返回 401，实际 %d", r.Code)
	}

	// 6. 后台禁用账号后立即踢下线（点赞/评论/资料返回 403 且清除 Cookie；/auth/me 返回未认证并清除 Cookie；登录返回 403）。
	registeredUser, err := ts.store.GetUserByUsername(ctx, "alice_web")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ts.users.UpdateUserStatus(ctx, registeredUser.ID, domain.UserStatusDisabled); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/posts/1/like", "/api/v1/comments"} {
		r := doReqWithCookies(h, http.MethodPost, path, `{"target_type":"post","target_id":1,"content":"test"}`, map[string]string{
			UserCSRFHeaderName: UserCSRFHeaderValue,
		}, []*http.Cookie{newSessCookie, hintCookie}, "203.0.113.44:1000")
		if r.Code != http.StatusUnauthorized && r.Code != http.StatusForbidden {
			t.Fatalf("禁用用户请求 %s 应被拦截返回 401/403，实际 %d body=%s", path, r.Code, r.Body.String())
		}
		if !strings.Contains(r.Body.String(), `"AUTH_REQUIRED"`) {
			t.Fatalf("禁用用户响应应携带 AUTH_REQUIRED: %s", r.Body.String())
		}
	}
	recAfterDisableMe := doReqWithCookies(h, http.MethodGet, "/api/v1/auth/me", "", nil, []*http.Cookie{newSessCookie, hintCookie}, "203.0.113.44:1000")
	if recAfterDisableMe.Code != http.StatusOK || strings.Contains(recAfterDisableMe.Body.String(), `"authenticated":true`) {
		t.Fatalf("禁用用户访问 /auth/me 应返回未认证: %s", recAfterDisableMe.Body.String())
	}
	if r := doJSONReq(h, http.MethodPost, "/api/v1/auth/login", `{"account":"alice_web","password":"NewStrongPass456!"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, "203.0.113.45:1000"); r.Code != http.StatusForbidden {
		t.Fatalf("被禁用用户登录应返回 403，实际 %d", r.Code)
	}

	// 7. 恢复启用并验证登出、关闭注册拦截。
	if _, _, err := ts.users.UpdateUserStatus(ctx, registeredUser.ID, domain.UserStatusActive); err != nil {
		t.Fatal(err)
	}
	recLogin := doJSONReq(h, http.MethodPost, "/api/v1/auth/login", `{"account":"newuser@example.com","password":"NewStrongPass456!"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, "203.0.113.46:1000")
	if recLogin.Code != http.StatusOK {
		t.Fatalf("恢复后邮箱登录失败: %d %s", recLogin.Code, recLogin.Body.String())
	}
	var loginCookie *http.Cookie
	for _, c := range recLogin.Result().Cookies() {
		if c.Name == UserSessionCookieName {
			loginCookie = c
		}
	}
	recLogout := doReqWithCookies(h, http.MethodPost, "/api/v1/auth/logout", "", map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, []*http.Cookie{loginCookie}, "203.0.113.46:1000")
	if recLogout.Code != http.StatusOK || !strings.Contains(recLogout.Body.String(), `"authenticated":false`) {
		t.Fatalf("登出响应异常: %d %s", recLogout.Code, recLogout.Body.String())
	}

	if err := ts.store.SetSettings(ctx, map[string]string{domain.SettingUserRegistrationEnabled: "false"}); err != nil {
		t.Fatal(err)
	}
	if r := doJSONReq(h, http.MethodPost, "/api/v1/auth/send-code", `{"email":"closed@example.com"}`, map[string]string{
		UserCSRFHeaderName: UserCSRFHeaderValue,
	}, "203.0.113.47:1000"); r.Code != http.StatusForbidden {
		t.Fatalf("关闭注册后发码应返回 403，实际 %d", r.Code)
	}
}

func TestPostLikeToggleAndCountsLikedIDs(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	ctx := context.Background()
	quietLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	realStats := stats.New(stats.Options{Store: ts.store, Logger: quietLogger})
	realUserSvc := user.New(user.Options{
		Store:   ts.store,
		Stats:   realStats,
		SiteURL: ts.cfg.SiteURL,
		Logger:  quietLogger,
	})
	srv := NewServer(Dependencies{
		Config: ts.cfg,
		Store:  ts.store,
		SSG:    ts.engine,
		Stats:  realStats,
		Users:  realUserSvc,
		Logger: quietLogger,
	})
	h := srv.Handler()

	// 创建两个独立用户。
	hash, _ := auth.HashPassword("UserPass123!")
	u1 := &domain.User{Username: "liker1", Email: "liker1@example.com", Nickname: "Liker1", PasswordHash: hash, Status: domain.UserStatusActive}
	u2 := &domain.User{Username: "liker2", Email: "liker2@example.com", Nickname: "Liker2", PasswordHash: hash, Status: domain.UserStatusActive}
	if err := ts.store.CreateUser(ctx, u1); err != nil {
		t.Fatal(err)
	}
	if err := ts.store.CreateUser(ctx, u2); err != nil {
		t.Fatal(err)
	}
	_, tok1, _, _ := realUserSvc.Login(ctx, domain.UserLoginInput{Account: "liker1", Password: "UserPass123!"})
	_, tok2, _, _ := realUserSvc.Login(ctx, domain.UserLoginInput{Account: "liker2", Password: "UserPass123!"})
	c1 := &http.Cookie{Name: UserSessionCookieName, Value: tok1}
	c2 := &http.Cookie{Name: UserSessionCookieName, Value: tok2}

	beforePost, err := ts.store.GetPostByID(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}

	// 用户 1 点赞文章 1 -> likes=1, liked=true。
	rLike := doReqWithCookies(h, http.MethodPost, "/api/v1/posts/1/like", "", map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{c1}, "203.0.113.50:1000")
	if rLike.Code != http.StatusOK || !strings.Contains(rLike.Body.String(), `"likes":1`) || !strings.Contains(rLike.Body.String(), `"liked":true`) {
		t.Fatalf("点赞失败: %d %s", rLike.Code, rLike.Body.String())
	}

	// 未登录与用户 2 查询 liked_ids 为空；用户 1 查询为 [1]。
	if rAnon := doReq(h, http.MethodGet, "/api/v1/posts/counts?ids=1", nil, "203.0.113.50:1000"); rAnon.Code != http.StatusOK || !strings.Contains(rAnon.Body.String(), `"liked_ids":[]`) {
		t.Fatalf("未登录 counts 应包含空 liked_ids: %d %s", rAnon.Code, rAnon.Body.String())
	}
	if rU2 := doReqWithCookies(h, http.MethodGet, "/api/v1/posts/counts?ids=1", "", nil, []*http.Cookie{c2}, "203.0.113.50:1000"); rU2.Code != http.StatusOK || !strings.Contains(rU2.Body.String(), `"liked_ids":[]`) {
		t.Fatalf("用户 2 未点赞应返回空 liked_ids: %d %s", rU2.Code, rU2.Body.String())
	}
	if rU1 := doReqWithCookies(h, http.MethodGet, "/api/v1/posts/counts?ids=1", "", nil, []*http.Cookie{c1}, "203.0.113.50:1000"); rU1.Code != http.StatusOK || !strings.Contains(rU1.Body.String(), `"liked_ids":[1]`) {
		t.Fatalf("用户 1 应返回 liked_ids:[1]: %d %s", rU1.Code, rU1.Body.String())
	}

	// 用户 1 再次点击取消点赞 -> likes=0, liked=false，且绝对不改 content_updated_at。
	rUnlike := doReqWithCookies(h, http.MethodPost, "/api/v1/posts/1/like", "", map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}, []*http.Cookie{c1}, "203.0.113.50:1000")
	if rUnlike.Code != http.StatusOK || !strings.Contains(rUnlike.Body.String(), `"likes":0`) || !strings.Contains(rUnlike.Body.String(), `"liked":false`) {
		t.Fatalf("取消点赞失败: %d %s", rUnlike.Code, rUnlike.Body.String())
	}
	afterPost, err := ts.store.GetPostByID(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !afterPost.ContentUpdatedAt.Equal(beforePost.ContentUpdatedAt) {
		t.Fatalf("点赞 Toggle 严禁修改 content_updated_at")
	}
}

func TestAccountAPIAndStaticPage(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	ctx := context.Background()
	quietLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	realStats := stats.New(stats.Options{Store: ts.store, Logger: quietLogger})
	realUserSvc := user.New(user.Options{
		Store:   ts.store,
		Stats:   realStats,
		SiteURL: ts.cfg.SiteURL,
		Logger:  quietLogger,
	})
	srv := NewServer(Dependencies{
		Config: ts.cfg,
		Store:  ts.store,
		SSG:    ts.engine,
		Stats:  realStats,
		Users:  realUserSvc,
		Logger: quietLogger,
	})
	h := srv.Handler()

	// 1. 访问静态生成的个人中心页 /account/ 与独立账号设置页 /account/settings/ 应直接返回 200。
	recPage := doReq(h, http.MethodGet, "/account/", nil, "203.0.113.60:1000")
	if recPage.Code != http.StatusOK {
		t.Fatalf("GET /account/ 期望 200，实际 %d", recPage.Code)
	}
	pageBody, err := decodeResponseBody(recPage)
	if err != nil || !strings.Contains(pageBody, "ACCOUNT:") {
		t.Fatalf("GET /account/ 响应内容异常: body=%q err=%v", pageBody, err)
	}
	recSettings := doReq(h, http.MethodGet, "/account/settings/", nil, "203.0.113.60:1000")
	if recSettings.Code != http.StatusOK {
		t.Fatalf("GET /account/settings/ 期望 200，实际 %d", recSettings.Code)
	}
	settingsBody, err := decodeResponseBody(recSettings)
	if err != nil || !strings.Contains(settingsBody, "ACCOUNT:settings") {
		t.Fatalf("GET /account/settings/ 响应内容异常: body=%q err=%v", settingsBody, err)
	}

	// 2. 未登录调用 /api/v1/account/summary 返回 401。
	if r := doReq(h, http.MethodGet, "/api/v1/account/summary", nil, "203.0.113.60:1000"); r.Code != http.StatusUnauthorized {
		t.Fatalf("未登录请求 /account/summary 应返回 401，实际 %d", r.Code)
	}

	// 3. 创建并登录 alice、bob，构造消息/评论/点赞数据。
	hash, _ := auth.HashPassword("UserPass123!")
	alice := &domain.User{Username: "acc_alice", Email: "acc-alice@example.com", Nickname: "Alice", PasswordHash: hash, Status: domain.UserStatusActive}
	bob := &domain.User{Username: "acc_bob", Email: "acc-bob@example.com", Nickname: "Bob", PasswordHash: hash, Status: domain.UserStatusActive}
	if err := ts.store.CreateUser(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if err := ts.store.CreateUser(ctx, bob); err != nil {
		t.Fatal(err)
	}
	_, tokAlice, _, err := realUserSvc.Login(ctx, domain.UserLoginInput{Account: "acc_alice", Password: "UserPass123!"})
	if err != nil {
		t.Fatal(err)
	}
	cAlice := &http.Cookie{Name: UserSessionCookieName, Value: tokAlice}
	csrf := map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}

	// 写 2 条通知给 alice。
	n1 := &domain.UserNotification{UserID: alice.ID, Type: domain.UserNotifySystem, Title: "消息1", Content: "内容1"}
	n2 := &domain.UserNotification{UserID: alice.ID, Type: domain.UserNotifyCommentReply, Title: "消息2", Content: "内容2", LinkURL: "/posts/hello.html#comment-1"}
	if err := ts.store.CreateUserNotification(ctx, n1); err != nil {
		t.Fatal(err)
	}
	if err := ts.store.CreateUserNotification(ctx, n2); err != nil {
		t.Fatal(err)
	}
	// alice 与 bob 各发 1 条已通过评论，alice 点赞文章 1。
	aliceCmt := &domain.Comment{TargetType: domain.CommentTargetPost, TargetID: 1, UserID: &alice.ID, AuthorName: alice.Nickname, ContentRaw: "Alice 评论", ContentHTML: "<p>Alice 评论</p>", Status: domain.CommentStatusApproved}
	bobCmt := &domain.Comment{TargetType: domain.CommentTargetPost, TargetID: 1, UserID: &bob.ID, AuthorName: bob.Nickname, ContentRaw: "Bob 评论", ContentHTML: "<p>Bob 评论</p>", Status: domain.CommentStatusApproved}
	if err := ts.store.CreateComment(ctx, aliceCmt); err != nil {
		t.Fatal(err)
	}
	if err := ts.store.CreateComment(ctx, bobCmt); err != nil {
		t.Fatal(err)
	}
	if rLike := doReqWithCookies(h, http.MethodPost, "/api/v1/posts/1/like", "", csrf, []*http.Cookie{cAlice}, "203.0.113.60:1000"); rLike.Code != http.StatusOK {
		t.Fatalf("alice 点赞失败: %d %s", rLike.Code, rLike.Body.String())
	}

	// 4. 缺少 CSRF 头写操作返回 403。
	if r := doReqWithCookies(h, http.MethodPost, "/api/v1/account/notifications/read-all", "", nil, []*http.Cookie{cAlice}, "203.0.113.60:1000"); r.Code != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 请求头应返回 403，实际 %d", r.Code)
	}

	// 5. summary / notifications（全部与仅未读）/ read / read-all / delete。
	recSum := doReqWithCookies(h, http.MethodGet, "/api/v1/account/summary", "", nil, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recSum.Code != http.StatusOK || !strings.Contains(recSum.Body.String(), `"unread_notifications":2`) || !strings.Contains(recSum.Body.String(), `"total_comments":1`) || !strings.Contains(recSum.Body.String(), `"total_likes":1`) {
		t.Fatalf("summary 返回异常: %d %s", recSum.Code, recSum.Body.String())
	}
	recReadOne := doReqWithCookies(h, http.MethodPost, fmt.Sprintf("/api/v1/account/notifications/%d/read", n1.ID), "", csrf, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recReadOne.Code != http.StatusOK || !strings.Contains(recReadOne.Body.String(), `"unread_count":1`) {
		t.Fatalf("单条标已读异常: %d %s", recReadOne.Code, recReadOne.Body.String())
	}
	recUnread := doReqWithCookies(h, http.MethodGet, "/api/v1/account/notifications?only_unread=1", "", nil, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recUnread.Code != http.StatusOK || !strings.Contains(recUnread.Body.String(), `"total":1`) || !strings.Contains(recUnread.Body.String(), `"unread_count":1`) {
		t.Fatalf("仅未读筛选异常: %d %s", recUnread.Code, recUnread.Body.String())
	}
	recReadAll := doReqWithCookies(h, http.MethodPost, "/api/v1/account/notifications/read-all", "", csrf, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recReadAll.Code != http.StatusOK || !strings.Contains(recReadAll.Body.String(), `"unread_count":0`) {
		t.Fatalf("全部已读异常: %d %s", recReadAll.Code, recReadAll.Body.String())
	}
	recDelNote := doReqWithCookies(h, http.MethodDelete, fmt.Sprintf("/api/v1/account/notifications/%d", n1.ID), "", csrf, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recDelNote.Code != http.StatusOK || !strings.Contains(recDelNote.Body.String(), `"deleted":true`) {
		t.Fatalf("删除通知异常: %d %s", recDelNote.Code, recDelNote.Body.String())
	}

	// 6. comments 查询、越权删除他人评论返回 403 且绝不清 Cookie、正常删除自己评论。
	recCmts := doReqWithCookies(h, http.MethodGet, "/api/v1/account/comments?status=approved", "", nil, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recCmts.Code != http.StatusOK || !strings.Contains(recCmts.Body.String(), `"total":1`) || !strings.Contains(recCmts.Body.String(), "Alice 评论") {
		t.Fatalf("查询个人评论记录异常: %d %s", recCmts.Code, recCmts.Body.String())
	}
	recDelOther := doReqWithCookies(h, http.MethodDelete, fmt.Sprintf("/api/v1/account/comments/%d", bobCmt.ID), "", csrf, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recDelOther.Code != http.StatusForbidden {
		t.Fatalf("删除他人评论应返回 403，实际 %d %s", recDelOther.Code, recDelOther.Body.String())
	}
	for _, sc := range recDelOther.Result().Cookies() {
		if sc.Name == UserSessionCookieName && sc.MaxAge < 0 {
			t.Fatalf("越权删除他人评论返回 403 时严禁误清除当前用户会话 Cookie: %+v", sc)
		}
	}
	if rStillAuth := doReqWithCookies(h, http.MethodGet, "/api/v1/account/summary", "", nil, []*http.Cookie{cAlice}, "203.0.113.60:1000"); rStillAuth.Code != http.StatusOK {
		t.Fatalf("越权错误后用户登录态应保持有效，实际 %d", rStillAuth.Code)
	}
	recDelOwn := doReqWithCookies(h, http.MethodDelete, fmt.Sprintf("/api/v1/account/comments/%d", aliceCmt.ID), "", csrf, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recDelOwn.Code != http.StatusOK || !strings.Contains(recDelOwn.Body.String(), `"deleted":true`) || !strings.Contains(recDelOwn.Body.String(), `"deleted_count":1`) {
		t.Fatalf("删除自己评论失败: %d %s", recDelOwn.Code, recDelOwn.Body.String())
	}

	// 7. likes 列表与幂等取消点赞 DELETE /api/v1/account/likes/1。
	recLikes := doReqWithCookies(h, http.MethodGet, "/api/v1/account/likes", "", nil, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recLikes.Code != http.StatusOK || !strings.Contains(recLikes.Body.String(), `"total":1`) || !strings.Contains(recLikes.Body.String(), `"hello"`) {
		t.Fatalf("点赞记录查询异常: %d %s", recLikes.Code, recLikes.Body.String())
	}
	recUnlike1 := doReqWithCookies(h, http.MethodDelete, "/api/v1/account/likes/1", "", csrf, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recUnlike1.Code != http.StatusOK || !strings.Contains(recUnlike1.Body.String(), `"removed":true`) || !strings.Contains(recUnlike1.Body.String(), `"likes":0`) {
		t.Fatalf("首次取消点赞异常: %d %s", recUnlike1.Code, recUnlike1.Body.String())
	}
	recUnlike2 := doReqWithCookies(h, http.MethodDelete, "/api/v1/account/likes/1", "", csrf, []*http.Cookie{cAlice}, "203.0.113.60:1000")
	if recUnlike2.Code != http.StatusOK || !strings.Contains(recUnlike2.Body.String(), `"removed":false`) || !strings.Contains(recUnlike2.Body.String(), `"likes":0`) {
		t.Fatalf("重复取消点赞应幂等返回 removed=false: %d %s", recUnlike2.Code, recUnlike2.Body.String())
	}
}

func decodeResponseBody(rec *httptest.ResponseRecorder) (string, error) {
	switch rec.Header().Get("Content-Encoding") {
	case "br":
		b, err := io.ReadAll(brotli.NewReader(bytes.NewReader(rec.Body.Bytes())))
		return string(b), err
	case "gzip":
		zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			return "", err
		}
		defer zr.Close()
		b, err := io.ReadAll(zr)
		return string(b), err
	default:
		return rec.Body.String(), nil
	}
}

func TestSecurityHeadersHSTS(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	ts.cfg.SiteURL = "https://blog.example.com"
	ts.cfg.EnableHSTS = true

	srvHTTPS := NewServer(Dependencies{
		Config: ts.cfg,
		Store:  ts.store,
		SSG:    ts.engine,
	})
	recHTTPS := doReq(srvHTTPS.Handler(), http.MethodGet, "/healthz", nil, "127.0.0.1:1234")
	if got := recHTTPS.Header().Get("Strict-Transport-Security"); !strings.Contains(got, "max-age=31536000") {
		t.Fatalf("HTTPS+HSTS 启用时必须返回 HSTS 响应头，实际: %q", got)
	}

	ts.cfg.EnableHSTS = false
	srvNoHSTS := NewServer(Dependencies{
		Config: ts.cfg,
		Store:  ts.store,
		SSG:    ts.engine,
	})
	recNoHSTS := doReq(srvNoHSTS.Handler(), http.MethodGet, "/healthz", nil, "127.0.0.1:1234")
	if got := recNoHSTS.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("关闭 HSTS 时不应返回 HSTS 响应头，实际: %q", got)
	}
}

func TestAuthorUserFrontendLoginAndCommentPrivileges(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	ctx := context.Background()

	// 开启全站评论先审后发，验证博主前台账号免审直发且带 is_admin，而普通用户不可伪造。
	if err := ts.store.SetSettings(ctx, map[string]string{
		domain.SettingCommentProvider:   "builtin",
		domain.SettingCommentModeration: "true",
		domain.SettingAuthorName:        "博主本尊",
	}); err != nil {
		t.Fatal(err)
	}

	authorUser, err := ts.users.EnsureAuthorUserFromAdmin(ctx, "site_author")
	if err != nil || authorUser == nil {
		t.Fatalf("自动初始化博主前台账号失败: user=%+v err=%v", authorUser, err)
	}
	if err := ts.users.ResetUserPassword(ctx, authorUser.ID, "AuthorStrongPass123!"); err != nil {
		t.Fatalf("设置博主独立前台密码失败: %v", err)
	}

	normalHash, err := auth.HashPassword("NormalStrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	normalUser := &domain.User{
		Username:     "normal_reader",
		Email:        "normal@example.com",
		Nickname:     "普通读者",
		PasswordHash: normalHash,
		Status:       domain.UserStatusActive,
		CreatedAt:    time.Now().UTC(),
	}
	if err := ts.store.CreateUser(ctx, normalUser); err != nil {
		t.Fatal(err)
	}

	commentSvc := comment.New(comment.Options{
		Store:      ts.store,
		SiteURL:    ts.cfg.SiteURL,
		IPHashSalt: "test-salt",
	})
	quietLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(Dependencies{
		Config:   ts.cfg,
		Store:    ts.store,
		SSG:      ts.engine,
		Stats:    ts.stats,
		Comments: commentSvc,
		Users:    ts.users,
		Logger:   quietLogger,
	})
	h := srv.Handler()
	csrf := map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}

	// 1. 博主前台账号登录并返回 is_author=true。
	recAuthorLogin := doJSONReq(h, http.MethodPost, "/api/v1/auth/login", `{"account":"site_author","password":"AuthorStrongPass123!"}`, csrf, "203.0.113.80:1000")
	if recAuthorLogin.Code != http.StatusOK {
		t.Fatalf("博主前台登录失败: %d %s", recAuthorLogin.Code, recAuthorLogin.Body.String())
	}
	var authorAuthResp domain.AuthStatusResult
	if err := json.Unmarshal(recAuthorLogin.Body.Bytes(), &authorAuthResp); err != nil {
		t.Fatal(err)
	}
	if !authorAuthResp.Authenticated || authorAuthResp.User == nil || !authorAuthResp.User.IsAuthor {
		t.Fatalf("博主登录响应未标记 is_author=true: %+v", authorAuthResp)
	}
	var authorCookie *http.Cookie
	for _, c := range recAuthorLogin.Result().Cookies() {
		if c.Name == UserSessionCookieName {
			authorCookie = c
		}
	}
	if authorCookie == nil {
		t.Fatalf("博主登录未签发前台会话 Cookie")
	}

	recAuthorMe := doReqWithCookies(h, http.MethodGet, "/api/v1/auth/me", "", nil, []*http.Cookie{authorCookie}, "203.0.113.80:1000")
	var meResp domain.AuthStatusResult
	if err := json.Unmarshal(recAuthorMe.Body.Bytes(), &meResp); err != nil {
		t.Fatal(err)
	}
	if meResp.User == nil || !meResp.User.IsAuthor {
		t.Fatalf("/api/v1/auth/me 应返回 is_author=true: %+v", meResp)
	}

	// 2. 博主在开启审核下发评仍免审直发且服务端标记 is_admin=true。
	recAuthorCmt := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", `{"target_type":"post","target_id":1,"content":"博主来回复一下大家的问题"}`, csrf, []*http.Cookie{authorCookie}, "203.0.113.80:1000")
	if recAuthorCmt.Code != http.StatusCreated {
		t.Fatalf("博主提交评论失败: %d %s", recAuthorCmt.Code, recAuthorCmt.Body.String())
	}
	var authorCmtRes struct {
		Status  domain.CommentStatus  `json:"status"`
		Comment *domain.PublicComment `json:"comment"`
	}
	if err := json.Unmarshal(recAuthorCmt.Body.Bytes(), &authorCmtRes); err != nil {
		t.Fatal(err)
	}
	if authorCmtRes.Status != domain.CommentStatusApproved || authorCmtRes.Comment == nil || !authorCmtRes.Comment.IsAdmin {
		t.Fatalf("博主评论应免审核并带 is_admin=true，实际 %+v comment=%+v", authorCmtRes, authorCmtRes.Comment)
	}

	// 3. 普通用户登录（is_author=false），即使提交恶意 JSON 夹带 is_admin=true 仍须进入 pending 且 is_admin=false。
	recUserLogin := doJSONReq(h, http.MethodPost, "/api/v1/auth/login", `{"account":"normal_reader","password":"NormalStrongPass123!"}`, csrf, "203.0.113.81:1000")
	if recUserLogin.Code != http.StatusOK {
		t.Fatalf("普通用户登录失败: %d %s", recUserLogin.Code, recUserLogin.Body.String())
	}
	var userCookie *http.Cookie
	for _, c := range recUserLogin.Result().Cookies() {
		if c.Name == UserSessionCookieName {
			userCookie = c
		}
	}
	recUserCmt := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", `{"target_type":"post","target_id":1,"content":"尝试伪造博主权限","is_admin":true}`, csrf, []*http.Cookie{userCookie}, "203.0.113.81:1000")
	if recUserCmt.Code != http.StatusAccepted {
		t.Fatalf("开启审核下普通用户提交评论应返回 202 Accepted，实际 %d %s", recUserCmt.Code, recUserCmt.Body.String())
	}
	var userCmtRes struct {
		Status  domain.CommentStatus  `json:"status"`
		Comment *domain.PublicComment `json:"comment"`
	}
	if err := json.Unmarshal(recUserCmt.Body.Bytes(), &userCmtRes); err != nil {
		t.Fatal(err)
	}
	if userCmtRes.Status != domain.CommentStatusPending {
		t.Fatalf("普通用户不可绕过审核: %+v", userCmtRes)
	}
	pendingPage, err := ts.store.ListComments(ctx, domain.CommentFilter{Status: domain.CommentStatusPending, Page: 1, PageSize: 20})
	if err != nil || len(pendingPage.Items) != 1 {
		t.Fatalf("期望 1 条待审核普通用户评论，实际 err=%v items=%d", err, len(pendingPage.Items))
	}
	savedNormal := pendingPage.Items[0]
	if savedNormal.IsAdmin || savedNormal.Status != domain.CommentStatusPending {
		t.Fatalf("普通用户评论落库严禁带 is_admin 或自动通过审核: %+v", savedNormal)
	}
}

func TestPublicCSPHeaderPolicies(t *testing.T) {
	strict := BuildPublicCSP(domain.SiteConfig{CommentProvider: "builtin"}, renderer.ThemeInitScriptSHA256())
	if strings.Contains(strict, "script-src 'self' 'unsafe-inline'") || !strings.Contains(strict, renderer.ThemeInitScriptSHA256()) {
		t.Fatalf("默认/内置评论模式 CSP 应严格禁止 script-src unsafe-inline 并包含防闪白哈希: %s", strict)
	}
	if !strings.Contains(strict, "object-src 'none'") || !strings.Contains(strict, "frame-ancestors 'self'") {
		t.Fatalf("严格模式 CSP 缺少基础安全指令: %s", strict)
	}

	giscusCSP := BuildPublicCSP(domain.SiteConfig{CommentProvider: "giscus"}, renderer.ThemeInitScriptSHA256())
	if !strings.Contains(giscusCSP, "https://giscus.app") || strings.Contains(giscusCSP, "script-src 'self' 'unsafe-inline'") {
		t.Fatalf("giscus 模式应仅追加 https://giscus.app 白名单且禁止 script-src unsafe-inline: %s", giscusCSP)
	}

	customScriptCSP := BuildPublicCSP(domain.SiteConfig{
		CommentProvider: "builtin",
		CustomHeadHTML:  `<script defer src="https://hm.baidu.com/hm.js?123"></script>`,
	}, renderer.ThemeInitScriptSHA256())
	if !strings.Contains(customScriptCSP, "'unsafe-inline' https:") || !strings.Contains(customScriptCSP, "object-src 'none'") {
		t.Fatalf("自定义 head <script> 模式 CSP 策略异常: %s", customScriptCSP)
	}
	if strings.Contains(customScriptCSP, "sha256-") {
		t.Fatalf("自定义 <script> 模式下不得残留 sha256- 导致 unsafe-inline 失效: %s", customScriptCSP)
	}

	customWithArtalk := BuildPublicCSP(domain.SiteConfig{
		CommentProvider:   "artalk",
		CommentConfigJSON: `{"server":"http://artalk.local:23366","site":"zblog"}`,
		CustomHeadHTML:    `<script>window.__demo=1;</script>`,
	}, renderer.ThemeInitScriptSHA256())
	if !strings.Contains(customWithArtalk, "http://artalk.local:23366") || strings.Contains(customWithArtalk, "sha256-") {
		t.Fatalf("自定义 <script> + http Artalk 组合 CSP 异常: %s", customWithArtalk)
	}

	// 验证真实 Server 对静态首页与 404 HTML 下发 Content-Security-Policy，且可随 SetPublicCSP 热更新。
	ts := setupWebSuite(t, "/admin")
	h := ts.server.Handler()
	recHome := doReq(h, http.MethodGet, "/", nil, "127.0.0.1:1")
	if recHome.Code != http.StatusOK {
		t.Fatalf("请求首页失败: %d", recHome.Code)
	}
	homeCSP := recHome.Header().Get("Content-Security-Policy")
	if !strings.Contains(homeCSP, renderer.ThemeInitScriptSHA256()) || !strings.Contains(homeCSP, "object-src 'none'") {
		t.Fatalf("首页未下发严格 Content-Security-Policy: %q", homeCSP)
	}

	rec404 := doReq(h, http.MethodGet, "/not-exist-csp-check/", nil, "127.0.0.1:1")
	if rec404.Code != http.StatusNotFound || rec404.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("404 HTML 也应下发 CSP: code=%d csp=%q", rec404.Code, rec404.Header().Get("Content-Security-Policy"))
	}

	ts.server.SetPublicCSP(domain.SiteConfig{
		CommentProvider:   "twikoo",
		CommentConfigJSON: `{"env_id":"https://twikoo.example.com","js_url":"https://cdn.example.com/twikoo.min.js"}`,
	})
	recUpdated := doReq(h, http.MethodGet, "/", nil, "127.0.0.1:1")
	if got := recUpdated.Header().Get("Content-Security-Policy"); !strings.Contains(got, "https://cdn.example.com") || !strings.Contains(got, "https://twikoo.example.com") {
		t.Fatalf("SetPublicCSP 热更新未生效: %q", got)
	}
}

func TestLLMsTxtAndPostMarkdown_RoutingHeadersAndRedirects(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	h := ts.server.Handler()

	// 1. 验证 /llms.txt 正常直出及 br/gzip 协商。
	recLLMs := doReq(h, http.MethodGet, "/llms.txt", map[string]string{"Accept-Encoding": "br"}, "127.0.0.1:1")
	if recLLMs.Code != http.StatusOK || recLLMs.Header().Get("Content-Encoding") != "br" {
		t.Fatalf("/llms.txt br 直出失败: code=%d enc=%q", recLLMs.Code, recLLMs.Header().Get("Content-Encoding"))
	}
	if !strings.HasPrefix(recLLMs.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("/llms.txt Content-Type 期望 text/plain，实际 %q", recLLMs.Header().Get("Content-Type"))
	}

	// 2. 验证 /posts/hello.md 直出：MIME 为 text/markdown; charset=utf-8，带 Link canonical 头，且支持 br/gzip 协商。
	recMD := doReq(h, http.MethodGet, "/posts/hello.md", map[string]string{"Accept-Encoding": "identity"}, "127.0.0.1:1")
	if recMD.Code != http.StatusOK {
		t.Fatalf("/posts/hello.md 请求失败: code=%d body=%s", recMD.Code, recMD.Body.String())
	}
	if gotCT := recMD.Header().Get("Content-Type"); gotCT != "text/markdown; charset=utf-8" {
		t.Fatalf("/posts/hello.md Content-Type 期望 text/markdown; charset=utf-8，实际 %q", gotCT)
	}
	wantLink := `<https://blog.example.com/posts/hello.html>; rel="canonical"`
	if gotLink := recMD.Header().Get("Link"); gotLink != wantLink {
		t.Fatalf("/posts/hello.md Link 响应头期望 %q，实际 %q", wantLink, gotLink)
	}
	if !strings.Contains(recMD.Body.String(), "正文内容") {
		t.Fatalf("/posts/hello.md 响应正文异常: %s", recMD.Body.String())
	}

	recMDBr := doReq(h, http.MethodGet, "/posts/hello.md", map[string]string{"Accept-Encoding": "br, gzip"}, "127.0.0.1:1")
	if recMDBr.Code != http.StatusOK || recMDBr.Header().Get("Content-Encoding") != "br" || recMDBr.Header().Get("Link") != wantLink {
		t.Fatalf("/posts/hello.md br 协商失败: code=%d enc=%q link=%q", recMDBr.Code, recMDBr.Header().Get("Content-Encoding"), recMDBr.Header().Get("Link"))
	}
	unBr, err := io.ReadAll(brotli.NewReader(bytes.NewReader(recMDBr.Body.Bytes())))
	if err != nil || string(unBr) != recMD.Body.String() {
		t.Fatalf("/posts/hello.md br 解压内容不一致: err=%v", err)
	}

	// 验证 SiteURL 为空时 Link 头回退至相对路径 /posts/hello.html。
	cfgNoSite := *ts.cfg
	cfgNoSite.SiteURL = ""
	srvNoSite := NewServer(Dependencies{
		Config: &cfgNoSite,
		Store:  ts.store,
		SSG:    ts.engine,
		Stats:  ts.stats,
	})
	recFallbackLink := doReq(srvNoSite.Handler(), http.MethodGet, "/posts/hello.md", nil, "127.0.0.1:1")
	if got := recFallbackLink.Header().Get("Link"); got != `</posts/hello.html>; rel="canonical"` {
		t.Fatalf("SiteURL 为空时 Link 应回退相对路径，实际 %q", got)
	}

	// 3. 验证 detectContentType 与 /uploads/ 安全策略：.md 返回 text/markdown，但仍禁止内联渲染强制 attachment 下载。
	if got := detectContentType("doc/readme.markdown"); got != "text/markdown; charset=utf-8" {
		t.Fatalf(".markdown Content-Type 异常: %q", got)
	}
	if isSafeInlineUploadMIME("text/markdown; charset=utf-8") {
		t.Fatal("text/markdown 绝不可被视为安全内联上传 MIME")
	}
	mdUploadPath := filepath.Join(ts.cfg.UploadsDir(), "2026", "11", "note.md")
	if err := os.WriteFile(mdUploadPath, []byte("# upload md"), 0o640); err != nil {
		t.Fatal(err)
	}
	recUploadMD := doReq(h, http.MethodGet, "/uploads/2026/11/note.md", nil, "127.0.0.1:1")
	if recUploadMD.Code != http.StatusOK ||
		recUploadMD.Header().Get("Content-Type") != "text/markdown; charset=utf-8" ||
		!strings.Contains(recUploadMD.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("/uploads/*.md 必须以 text/markdown 且强制 attachment 下载，实际 code=%d ct=%q disp=%q",
			recUploadMD.Code, recUploadMD.Header().Get("Content-Type"), recUploadMD.Header().Get("Content-Disposition"))
	}

	// 4. 验证 .md 规范化 301 与文章改名重定向单跳直达。
	for _, tc := range []struct {
		target string
		want   string
	}{
		{"/POSTS/HELLO.MD", "/posts/hello.md"},
		{"/posts/hello.md/", "/posts/hello.md"},
		{"/POSTS/HELLO.MD/?a=1", "/posts/hello.md?a=1"},
		{"/posts/old-slug.md", "/posts/hello.md"},
		{"/posts/old-slug.md/", "/posts/hello.md"},
		{"//POSTS//OLD-SLUG.MD/?ref=ai", "/posts/hello.md?ref=ai"},
	} {
		rec := doReq(h, http.MethodGet, tc.target, nil, "127.0.0.1:1")
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != tc.want {
			t.Errorf("路径 %q 期望单跳 301 -> %q，实际 code=%d loc=%q", tc.target, tc.want, rec.Code, rec.Header().Get("Location"))
		}
	}

	// 5. 验证非法或不存在的 .md 路径全部拒绝返回 404。
	for _, badPath := range []string{
		"/posts/a/b.md",
		"/posts/hello.md.gz",
		"/posts/hello.md.br",
		"/posts/.md",
		"/posts/not-found.md",
		"/posts/not-found.md/",
	} {
		rec := doReq(h, http.MethodGet, badPath, nil, "127.0.0.1:1")
		if rec.Code != http.StatusNotFound {
			t.Errorf("非法或不存在路径 %q 应返回 404，实际 code=%d loc=%q", badPath, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestRecoveryMiddleware_PropagatesErrAbortAndRespectsWrittenHeaders(t *testing.T) {
	mw := RecoveryMiddleware(slog.Default())

	aborted := false
	func() {
		defer func() {
			if rec := recover(); rec == http.ErrAbortHandler {
				aborted = true
			}
		}()
		mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	if !aborted {
		t.Fatal("RecoveryMiddleware 必须重新抛出 http.ErrAbortHandler")
	}

	rec := httptest.NewRecorder()
	mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("partial"))
		panic("boom")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("已写出响应头后再 panic 不应覆写状态码为 500，实际=%d", rec.Code)
	}
}

// seedRedirectFixture 直接向测试 SQLite 写入指定状态码（如 308）的重定向夹具，避免生产仓储保留仅测试使用的导出写接口。
func seedRedirectFixture(t *testing.T, dbPath, fromPath, toPath string, statusCode int) {
	t.Helper()
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(dbPath),
		RawQuery: "_pragma=busy_timeout(5000)",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("打开测试数据库写入重定向夹具失败: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(
		context.Background(),
		"INSERT INTO redirects (from_path, to_path, status_code, created_at) VALUES (?, ?, ?, ?)",
		fromPath, toPath, statusCode, time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"),
	); err != nil {
		t.Fatalf("写入重定向夹具失败: %v", err)
	}
}

func TestServer_Preserves308RedirectStatusCode(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	ctx := context.Background()
	seedRedirectFixture(t, ts.cfg.DBPath(), "/legacy-308/", "/posts/hello.html", http.StatusPermanentRedirect)
	if err := ts.engine.ReloadRedirects(ctx); err != nil {
		t.Fatal(err)
	}

	h := ts.server.Handler()
	recExact := doReq(h, http.MethodGet, "/legacy-308/", nil, "127.0.0.1:1")
	if recExact.Code != http.StatusPermanentRedirect || recExact.Header().Get("Location") != "/posts/hello.html" {
		t.Fatalf("308 重定向精确命中期望 308 -> /posts/hello.html，实际 code=%d loc=%q", recExact.Code, recExact.Header().Get("Location"))
	}
	recNorm := doReq(h, http.MethodGet, "//LEGACY-308?x=1", nil, "127.0.0.1:1")
	if recNorm.Code != http.StatusPermanentRedirect || recNorm.Header().Get("Location") != "/posts/hello.html?x=1" {
		t.Fatalf("308 重定向归一化单跳期望 308 -> /posts/hello.html?x=1，实际 code=%d loc=%q", recNorm.Code, recNorm.Header().Get("Location"))
	}
}

func TestIPRateLimiter_TrueSlidingWindowAndCSPOriginGuard(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rl := newIPRateLimiter(2, time.Minute, 100)
	rl.nowFunc = func() time.Time { return now }

	if !rl.Allow("k") {
		t.Fatal("第 1 次应放行")
	}
	now = now.Add(50 * time.Second)
	if !rl.Allow("k") {
		t.Fatal("第 2 次应放行")
	}
	// 经过 20s 后（距第 1 次已过 70s 滑出窗口，距第 2 次仅过 20s 仍在窗内），第 3 次允许 1 次，第 4 次必须拦截。
	now = now.Add(20 * time.Second)
	if !rl.Allow("k") {
		t.Fatal("第 1 次滑出窗口后应放行 1 次")
	}
	if rl.Allow("k") {
		t.Fatal("真滑窗下仍在窗内的 2 次请求不得再放行第 3 次（防边界双倍突发）")
	}

	if got := extractURLOrigin("https://[fe80::1%25a;frame-ancestors%20*]"); got != "" {
		t.Fatalf("包含 ; 与 %% 的非法主机名必须拒绝，实际 %q", got)
	}
}

func TestParseAcceptEncoding_RespectsWeightsAndRejectsInvalidQ(t *testing.T) {
	brQ, gzipQ := parseAcceptEncoding("gzip;q=1.0, br;q=0.5")
	if gzipQ != 1.0 || brQ != 0.5 || !(gzipQ > brQ) {
		t.Fatalf("权重解析异常: br=%v gzip=%v", brQ, gzipQ)
	}
	brQ2, gzipQ2 := parseAcceptEncoding("br;q=invalid, gzip;q=0.8")
	if brQ2 != 0 || gzipQ2 != 0.8 {
		t.Fatalf("非法 q 参数项应忽略且不影响合法项: br=%v gzip=%v", brQ2, gzipQ2)
	}

	// 重复编码保留最高权重，且保护单独 q=0 的显式拒绝语义（不回退到 *）。
	cases := []struct {
		header   string
		wantBr   float64
		wantGzip float64
		desc     string
	}{
		{header: "br;q=0.9, br;q=0.1", wantBr: 0.9, wantGzip: 0, desc: "重复 br 不得被后续低权重降权"},
		{header: "br;q=0.1, br;q=0.9", wantBr: 0.9, wantGzip: 0, desc: "重复 br 应提升至更高权重"},
		{header: "gzip;q=0.8, gzip;q=0.2", wantBr: 0, wantGzip: 0.8, desc: "重复 gzip 不得被后续低权重降权"},
		{header: "*;q=0.7, *;q=0.2", wantBr: 0.7, wantGzip: 0.7, desc: "重复 * 应保留最高权重"},
		{header: "br;q=0", wantBr: 0, wantGzip: 0, desc: "单独 br;q=0 应保持为 0"},
		{header: "br;q=0, *;q=0.8", wantBr: 0, wantGzip: 0.8, desc: "显式 br;q=0 不得回退继承 * 权重"},
		{header: "br;q=0.5, br;q=0", wantBr: 0.5, wantGzip: 0, desc: "重复 br 含 q=0 时保留最高权重"},
		{header: "br;q=0, br;q=0.5", wantBr: 0.5, wantGzip: 0, desc: "先 q=0 后正权重时保留最高权重"},
		{header: "br;q=0, br;q=invalid, *;q=0.6", wantBr: 0, wantGzip: 0.6, desc: "非法项忽略且不破坏显式 q=0"},
	}
	for _, tc := range cases {
		gotBr, gotGzip := parseAcceptEncoding(tc.header)
		if gotBr != tc.wantBr || gotGzip != tc.wantGzip {
			t.Errorf("%s (%q): 期望 br=%v gzip=%v，实际 br=%v gzip=%v", tc.desc, tc.header, tc.wantBr, tc.wantGzip, gotBr, gotGzip)
		}
	}
}

type countingUserService struct {
	domain.UserService
	authCalls atomic.Int64
}

func (c *countingUserService) Authenticate(ctx context.Context, rawToken string) (*domain.PublicUser, error) {
	c.authCalls.Add(1)
	return c.UserService.Authenticate(ctx, rawToken)
}

func TestRateLimitPrecedesAuthForCommentAndLike(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	quietLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	countingUsers := &countingUserService{UserService: ts.users}
	commentSvc := &stubCommentService{}

	srv := NewServer(Dependencies{
		Config:   ts.cfg,
		Store:    ts.store,
		SSG:      ts.engine,
		Stats:    ts.stats,
		Comments: commentSvc,
		Users:    countingUsers,
		Logger:   quietLogger,
	})
	h := srv.Handler()

	forgedCookie := &http.Cookie{Name: UserSessionCookieName, Value: "forged-session-token-for-db-amplification"}
	csrfHeaders := map[string]string{UserCSRFHeaderName: UserCSRFHeaderValue}

	// 1. 评论提交：同一 IP 带伪造 Cookie 连续请求 10 次，前 5 次进入鉴权返回 401，第 6-10 次必须先被 IP 限流拦截返回 429，不再查询会话表。
	commentBody := `{"target_type":"post","target_id":1,"content":"test"}`
	for i := 0; i < 10; i++ {
		rec := doReqWithCookies(h, http.MethodPost, "/api/v1/comments", commentBody, csrfHeaders, []*http.Cookie{forgedCookie}, "198.51.100.201:1234")
		if i < 5 {
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("评论第 %d 次伪造 Cookie 预期返回 401，实际 %d body=%s", i+1, rec.Code, rec.Body.String())
			}
		} else {
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("评论第 %d 次伪造 Cookie 必须被前置 IP 限流拦截返回 429，实际 %d body=%s", i+1, rec.Code, rec.Body.String())
			}
		}
	}
	if calls := countingUsers.authCalls.Load(); calls != 5 {
		t.Fatalf("评论前置限流生效后 Authenticate 应仅调用 5 次，实际 %d 次", calls)
	}

	// 2. 点赞接口：同一 IP 带伪造 Cookie 连续请求 25 次，前 20 次进入鉴权返回 401，第 21-25 次必须直接返回 429，不再查会话表。
	countingUsers.authCalls.Store(0)
	for i := 0; i < 25; i++ {
		rec := doReqWithCookies(h, http.MethodPost, "/api/v1/posts/1/like", "", csrfHeaders, []*http.Cookie{forgedCookie}, "198.51.100.202:1234")
		if i < 20 {
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("点赞第 %d 次伪造 Cookie 预期返回 401，实际 %d body=%s", i+1, rec.Code, rec.Body.String())
			}
		} else {
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("点赞第 %d 次伪造 Cookie 必须被前置 IP 限流拦截返回 429，实际 %d body=%s", i+1, rec.Code, rec.Body.String())
			}
		}
	}
	if calls := countingUsers.authCalls.Load(); calls != 20 {
		t.Fatalf("点赞前置限流生效后 Authenticate 应仅调用 20 次，实际 %d 次", calls)
	}

	// 3. 验证用户维度点赞限流（likeUserLimiter）仍在鉴权后生效：同一登录用户轮换 25 个不同 IP，第 21 次仍触发 429。
	_, realCookie := ts.createUserAndLoginCookie(t, "multi_ip_liker", "multi_ip_liker@example.com", "多IP点赞", "", "")
	for i := 0; i < 21; i++ {
		ip := fmt.Sprintf("203.0.113.%d:4000", 100+i)
		rec := doReqWithCookies(h, http.MethodPost, "/api/v1/posts/1/like", "", csrfHeaders, []*http.Cookie{realCookie}, ip)
		if i < 20 {
			if rec.Code != http.StatusOK {
				t.Fatalf("同用户多 IP 第 %d 次点赞应放行，实际 %d body=%s", i+1, rec.Code, rec.Body.String())
			}
		} else {
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("同用户多 IP 第 21 次点赞必须触发用户维度 429 限流，实际 %d body=%s", rec.Code, rec.Body.String())
			}
		}
	}
}

func TestIPRateLimiter_EvictsLeastRecentlyActiveInsteadOfRandom(t *testing.T) {
	// 重复 20 轮独立运行，彻底排除 Go map 随机迭代巧合通过的可能性。
	for round := 0; round < 20; round++ {
		now := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)
		rl := newIPRateLimiter(2, time.Minute, 20)
		rl.nowFunc = func() time.Time { return now }

		// 先按时间顺序插入 19 个普通 IP（t=0s..18s），其中 ip-00、ip-01 最久未活跃。
		for i := 0; i < 19; i++ {
			key := fmt.Sprintf("ip-%02d", i)
			if !rl.Allow(key) {
				t.Fatalf("round=%d 普通 key %s 首次请求应放行", round, key)
			}
			now = now.Add(time.Second)
		}

		// 第 20 个条目为正在高频刷接口的攻击 IP（t=19s 连续打满限额 2 次），此时容量刚好等于 maxKeys=20。
		if !rl.Allow("attacker") || !rl.Allow("attacker") {
			t.Fatalf("round=%d attacker 前两次应放行", round)
		}
		if rl.Allow("attacker") {
			t.Fatalf("round=%d attacker 达上限后应被限流", round)
		}

		// t=20s 涌入新 IP 触发满容淘汰（drop = 20/10 = 2），必须精确淘汰最久未活跃的 ip-00 与 ip-01，绝不淘汰 attacker。
		now = now.Add(time.Second)
		if !rl.Allow("new-ip") {
			t.Fatalf("round=%d 新 IP 首次请求应放行", round)
		}

		rl.mu.Lock()
		_, hasOld0 := rl.entries["ip-00"]
		_, hasOld1 := rl.entries["ip-01"]
		_, hasOld2 := rl.entries["ip-02"]
		_, hasAttacker := rl.entries["attacker"]
		entryCount := len(rl.entries)
		rl.mu.Unlock()

		if hasOld0 || hasOld1 {
			t.Fatalf("round=%d 最久未活跃的 ip-00/ip-01 必须被优先淘汰: hasOld0=%v hasOld1=%v", round, hasOld0, hasOld1)
		}
		if !hasOld2 || !hasAttacker {
			t.Fatalf("round=%d 较新条目与正在被限流的 attacker 必须保留: hasOld2=%v hasAttacker=%v", round, hasOld2, hasAttacker)
		}
		if entryCount != 19 {
			t.Fatalf("round=%d 淘汰 2 条并写入 1 条后条目数应为 19，实际 %d", round, entryCount)
		}
		if rl.Allow("attacker") {
			t.Fatalf("round=%d 满容淘汰后正在被限流的 attacker 配额绝不得被重置", round)
		}
	}
}
