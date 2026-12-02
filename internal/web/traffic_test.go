package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zblog/internal/analytics"
	"zblog/internal/config"
	"zblog/internal/domain"
	"zblog/internal/storage/sqlite"
)

type trafficStubSSG struct {
	root string
}

func (s *trafficStubSSG) EnsureInitialBuild(context.Context) error                        { return nil }
func (s *trafficStubSSG) Trigger(context.Context, domain.BuildEvent, time.Duration) error { return nil }
func (s *trafficStubSSG) Status() domain.BuildStatus                                      { return domain.BuildStatus{} }
func (s *trafficStubSSG) ActiveReleaseRoot() string                                       { return s.root }
func (s *trafficStubSSG) LookupRedirectRule(string) (string, int, bool)                   { return "", 0, false }
func (s *trafficStubSSG) ReloadRedirects(context.Context) error                           { return nil }
func (s *trafficStubSSG) Shutdown(context.Context) error                                  { return nil }

func writeTrafficFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTrafficObservationAndHumanVisitAPI(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "web-traffic.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer func() { _ = st.Close() }()

	relDir := t.TempDir()
	writeTrafficFile(t, filepath.Join(relDir, "index.html"), "<html>home</html>")
	writeTrafficFile(t, filepath.Join(relDir, "llms.txt"), "# zBlog LLMs")
	writeTrafficFile(t, filepath.Join(relDir, "posts", "hello.html"), "<html>post</html>")
	writeTrafficFile(t, filepath.Join(relDir, "posts", "hello.md"), "# Hello")
	writeTrafficFile(t, filepath.Join(relDir, "assets", "style.css"), "body{}")
	writeTrafficFile(t, filepath.Join(relDir, "404.html"), "<html>404</html>")

	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		switch k {
		case "ZBLOG_SITE_URL":
			return "https://blog.example.com", true
		case "ZBLOG_ADMIN_PATH":
			return "/studio", true
		case "ZBLOG_REAL_IP_HEADER":
			return "EO-Connecting-IP", true
		case "ZBLOG_TRUSTED_PROXIES":
			return "127.0.0.1/32", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")
	// 故意使用明显早于真实系统日期的固定历史时间，验证 api.go 与 TrafficObserveMiddleware 统一走 Collector 注入时钟而无时间炸弹。
	now := time.Date(2026, 1, 15, 14, 30, 0, 0, loc)
	trafficCol := analytics.New(analytics.Options{
		Store:       st,
		SiteURL:     cfg.SiteURL,
		AdminPath:   cfg.AdminPath,
		Timezone:    "Asia/Shanghai",
		VisitorSalt: []byte("web-traffic-test-salt-1234567890"),
		Now:         func() time.Time { return now },
	})

	ssgStub := &trafficStubSSG{root: relDir}
	statsStub := &stubStats{counts: map[int64]domain.PostCounts{1: {PostID: 1, Views: 10, Likes: 2}}}
	srv := NewServer(Dependencies{
		Config:  cfg,
		Store:   st,
		SSG:     ssgStub,
		Stats:   statsStub,
		Traffic: trafficCol,
	})
	h := srv.Handler()

	// 1. EdgeOne 透传真实 IP：真人通过 POST /api/v1/visit 上报，带 no-store（不依赖客户端 post_id）。
	reqVisit := httptest.NewRequest(http.MethodPost, "/api/v1/visit", strings.NewReader(`{"path":"/posts/hello.html","referrer":"https://google.com/search?q=zblog"}`))
	reqVisit.RemoteAddr = "127.0.0.1:43210"
	reqVisit.Header.Set("EO-Connecting-IP", "198.51.100.42")
	reqVisit.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36")
	reqVisit.Header.Set(UserCSRFHeaderName, UserCSRFHeaderValue)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, reqVisit)
	if rec.Code != http.StatusNoContent || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("真人 visit 上报异常: code=%d cc=%q body=%s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
	}

	// 2. 蜘蛛/无头浏览器调用 /api/v1/posts/1/view 不应增加 posts.views。
	reqBotView := httptest.NewRequest(http.MethodPost, "/api/v1/posts/1/view", nil)
	reqBotView.RemoteAddr = "127.0.0.1:43210"
	reqBotView.Header.Set("EO-Connecting-IP", "66.249.66.1")
	reqBotView.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)")
	reqBotView.Header.Set(UserCSRFHeaderName, UserCSRFHeaderValue)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqBotView)
	if rec.Code != http.StatusOK {
		t.Fatalf("bot 调用 view 预期返回 200 只读计数，实际 %d", rec.Code)
	}
	var cResp domain.PostCounts
	if err := json.Unmarshal(rec.Body.Bytes(), &cResp); err != nil || cResp.Views != 10 {
		t.Fatalf("bot 调用 view 不得递增阅读量，实际 %+v", cResp)
	}

	// 3. Googlebot 抓取 HTML（200 与 304 复爬）以及 OAI-SearchBot 抓取 /llms.txt、.md 与 404，忽略 /assets/*。
	doBotGet := func(urlPath, ua, ip, ifNoneMatch string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, urlPath, nil)
		r.RemoteAddr = "127.0.0.1:43210"
		r.Header.Set("EO-Connecting-IP", ip)
		r.Header.Set("User-Agent", ua)
		if ifNoneMatch != "" {
			r.Header.Set("If-None-Match", ifNoneMatch)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	r1 := doBotGet("/posts/hello.html", "Mozilla/5.0 (compatible; Googlebot/2.1)", "66.249.66.1", "")
	if r1.Code != http.StatusOK {
		t.Fatalf("Googlebot GET 预期 200，实际 %d", r1.Code)
	}
	r2 := doBotGet("/posts/hello.html", "Mozilla/5.0 (compatible; Googlebot/2.1)", "66.249.66.1", r1.Header().Get("ETag"))
	if r2.Code != http.StatusNotModified {
		t.Fatalf("Googlebot 条件复爬预期 304，实际 %d", r2.Code)
	}
	_ = doBotGet("/assets/style.css", "Mozilla/5.0 (compatible; Googlebot/2.1)", "66.249.66.1", "")
	_ = doBotGet("/llms.txt", "OAI-SearchBot/1.0; +https://openai.com/searchbot", "20.171.207.1", "")
	_ = doBotGet("/posts/hello.md", "OAI-SearchBot/1.0; +https://openai.com/searchbot", "20.171.207.1", "")
	r404 := doBotGet("/missing-page.html", "PerplexityBot/1.0", "18.97.9.1", "")
	if r404.Code != http.StatusNotFound {
		t.Fatalf("缺失页预期 404，实际 %d", r404.Code)
	}

	if err := trafficCol.Flush(ctx); err != nil {
		t.Fatalf("刷盘失败: %v", err)
	}

	ov, err := st.GetTrafficOverview(ctx, domain.TrafficRange7D, now, loc)
	if err != nil {
		t.Fatalf("查询流量概览失败: %v", err)
	}
	if ov.Summary.HumanPV != 1 || ov.Summary.HumanUV != 1 {
		t.Fatalf("真人统计异常: %+v", ov.Summary)
	}
	if ov.Summary.SearchBotHits != 2 || ov.Summary.Bot3xxHits != 1 {
		t.Fatalf("Googlebot 含 304 复爬应为 2 次，实际: %+v", ov.Summary)
	}
	if ov.Summary.AIBotHits != 3 || ov.Summary.Bot4xxHits != 1 {
		t.Fatalf("AI 爬虫统计异常（含 1 次 404）: %+v", ov.Summary)
	}
	evPage, _, err := st.ListCrawlerEvents(ctx, domain.CrawlerEventFilter{BotName: "Googlebot", Page: 1, PageSize: 10})
	if err != nil || evPage.Total != 2 || evPage.Items[0].IPAddr != "66.249.66.1" {
		t.Fatalf("EdgeOne 真实 IP 或爬虫明细记录异常: total=%d err=%v items=%+v", evPage.Total, err, evPage.Items)
	}
	if !evPage.Items[0].OccurredAt.Equal(now.UTC()) {
		t.Fatalf("爬虫明细时间应严格采用注入时钟 %v，实际 %v", now.UTC(), evPage.Items[0].OccurredAt)
	}
}

type spyTrafficCollector struct {
	mu          sync.Mutex
	humanVisits []domain.HumanVisitInput
	crawlerHits []domain.CrawlerHitInput
}

func (s *spyTrafficCollector) RecordHumanVisit(input domain.HumanVisitInput) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.humanVisits = append(s.humanVisits, input)
}

func (s *spyTrafficCollector) RecordCrawlerHit(input domain.CrawlerHitInput) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.crawlerHits = append(s.crawlerHits, input)
}

func (s *spyTrafficCollector) Flush(context.Context) error    { return nil }
func (s *spyTrafficCollector) Start(context.Context)          {}
func (s *spyTrafficCollector) Shutdown(context.Context) error { return nil }

func TestVisitIgnoresClientPostIDAndInjectsZeroTime(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "web-visit-poison.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer func() { _ = st.Close() }()

	// 在数据库写入一篇草稿，用于验证匿名访客传入该草稿 ID 无法投毒首页排行。
	draft := &domain.Post{
		Slug:        "secret-draft",
		Title:       "内部未发布草稿标题",
		ContentMD:   "draft",
		ContentHTML: "<p>draft</p>",
		Status:      domain.StatusDraft,
	}
	if err := st.CreatePost(ctx, draft, nil); err != nil {
		t.Fatalf("创建草稿失败: %v", err)
	}

	relDir := t.TempDir()
	writeTrafficFile(t, filepath.Join(relDir, "index.html"), "<html>home</html>")
	writeTrafficFile(t, filepath.Join(relDir, "posts", "hello.html"), "<html>post</html>")

	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		switch k {
		case "ZBLOG_SITE_URL":
			return "https://blog.example.com", true
		case "ZBLOG_ADMIN_PATH":
			return "/studio", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	// 1. 通过 spyTrafficCollector 精确断言：handleRecordVisit 始终传 PostID=0 且 OccurredAt 为零值；
	//    TrafficObserveMiddleware 传给 RecordCrawlerHit 的 OccurredAt 同样为零值。
	spy := &spyTrafficCollector{}
	srvSpy := NewServer(Dependencies{
		Config:  cfg,
		Store:   st,
		SSG:     &trafficStubSSG{root: relDir},
		Traffic: spy,
	})
	hSpy := srvSpy.Handler()

	browserUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"
	for _, body := range []string{
		fmt.Sprintf(`{"path":"/","referrer":"https://example.org/","post_id":%d}`, draft.ID),
		`{"path":"/posts/hello.html","post_id":999}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/visit", strings.NewReader(body))
		req.RemoteAddr = "198.51.100.10:12345"
		req.Header.Set("User-Agent", browserUA)
		req.Header.Set(UserCSRFHeaderName, UserCSRFHeaderValue)
		rec := httptest.NewRecorder()
		hSpy.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("上报 visit 预期 204，实际 %d body=%s", rec.Code, rec.Body.String())
		}
	}

	reqBot := httptest.NewRequest(http.MethodGet, "/posts/hello.html", nil)
	reqBot.RemoteAddr = "66.249.66.1:443"
	reqBot.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Googlebot/2.1)")
	recBot := httptest.NewRecorder()
	hSpy.ServeHTTP(recBot, reqBot)
	if recBot.Code != http.StatusOK {
		t.Fatalf("Googlebot GET 预期 200，实际 %d", recBot.Code)
	}

	spy.mu.Lock()
	visits := append([]domain.HumanVisitInput(nil), spy.humanVisits...)
	hits := append([]domain.CrawlerHitInput(nil), spy.crawlerHits...)
	spy.mu.Unlock()

	if len(visits) != 2 {
		t.Fatalf("预期记录 2 条真人访问，实际 %d", len(visits))
	}
	for i, v := range visits {
		if v.PostID != 0 {
			t.Fatalf("第 %d 条 visit 必须忽略客户端 post_id 并强制置 0，实际 PostID=%d (path=%q)", i+1, v.PostID, v.Path)
		}
		if !v.OccurredAt.IsZero() {
			t.Fatalf("第 %d 条 visit 必须传入零值 OccurredAt 交由 Collector 时钟采样，实际 %v", i+1, v.OccurredAt)
		}
	}
	if len(hits) != 1 {
		t.Fatalf("预期记录 1 条爬虫命中，实际 %d", len(hits))
	}
	if !hits[0].OccurredAt.IsZero() {
		t.Fatalf("TrafficObserveMiddleware 必须传入零值 OccurredAt，实际 %v", hits[0].OccurredAt)
	}
	if hits[0].DurationMs < 0 {
		t.Fatalf("DurationMs 不应为负数，实际 %d", hits[0].DurationMs)
	}

	// 2. 端到端 SQLite 验证：携带草稿 post_id 上报首页访问后，落盘与概览排行榜绝不携带该草稿 ID 或标题。
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2025, 6, 10, 9, 0, 0, 0, loc)
	col := analytics.New(analytics.Options{
		Store:       st,
		SiteURL:     cfg.SiteURL,
		AdminPath:   cfg.AdminPath,
		Timezone:    "Asia/Shanghai",
		VisitorSalt: []byte("poison-e2e-salt-1234567890"),
		Now:         func() time.Time { return now },
	})
	srvReal := NewServer(Dependencies{
		Config:  cfg,
		Store:   st,
		SSG:     &trafficStubSSG{root: relDir},
		Traffic: col,
	})
	reqPoison := httptest.NewRequest(http.MethodPost, "/api/v1/visit", strings.NewReader(fmt.Sprintf(`{"path":"/","post_id":%d}`, draft.ID)))
	reqPoison.RemoteAddr = "198.51.100.11:12345"
	reqPoison.Header.Set("User-Agent", browserUA)
	reqPoison.Header.Set(UserCSRFHeaderName, UserCSRFHeaderValue)
	recPoison := httptest.NewRecorder()
	srvReal.Handler().ServeHTTP(recPoison, reqPoison)
	if recPoison.Code != http.StatusNoContent {
		t.Fatalf("端到端 visit 上报失败: %d", recPoison.Code)
	}
	if err := col.Flush(ctx); err != nil {
		t.Fatalf("刷盘失败: %v", err)
	}
	ov, err := st.GetTrafficOverview(ctx, domain.TrafficRange7D, now, loc)
	if err != nil {
		t.Fatalf("查询概览失败: %v", err)
	}
	if len(ov.TopPaths.Human) != 1 {
		t.Fatalf("预期首页排行 1 条，实际 %+v", ov.TopPaths.Human)
	}
	top := ov.TopPaths.Human[0]
	if top.Path != "/" || top.PostID != 0 || top.Title == draft.Title {
		t.Fatalf("匿名访客伪造 post_id 不得污染首页排行或泄露草稿标题: %+v", top)
	}
}

func TestPostViewFiltersAllAutomatedUserAgents(t *testing.T) {
	cfg, err := config.LoadFromLookup(func(k string) (string, bool) {
		switch k {
		case "ZBLOG_SITE_URL":
			return "https://blog.example.com", true
		case "ZBLOG_ADMIN_PATH":
			return "/studio", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	statsStub := &stubStats{counts: map[int64]domain.PostCounts{1: {PostID: 1, Views: 10, Likes: 2}}}
	srv := NewServer(Dependencies{
		Config: cfg,
		SSG:    &trafficStubSSG{root: t.TempDir()},
		Stats:  statsStub,
	})
	h := srv.Handler()

	automatedUAs := []string{
		"",
		"curl/8.7.1",
		"python-requests/2.32.3",
		"Go-http-client/1.1",
		"CustomMonitorBot/1.0",
		"Mozilla/5.0 (compatible; AcmeCrawler/2.0)",
		"Mozilla/5.0 (compatible; DataSpider/1.0)",
		"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 HeadlessChrome/131.0.0.0 Safari/537.36",
		"OAI-SearchBot/1.0; +https://openai.com/searchbot",
	}
	for i, ua := range automatedUAs {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/posts/1/view", nil)
		req.RemoteAddr = fmt.Sprintf("198.51.100.%d:5000", 20+i)
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		req.Header.Set(UserCSRFHeaderName, UserCSRFHeaderValue)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("自动化 UA %q 调用 view 预期返回 200 只读计数，实际 %d body=%s", ua, rec.Code, rec.Body.String())
		}
		var got domain.PostCounts
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("解析 view 响应失败 (ua=%q): %v", ua, err)
		}
		if got.Views != 10 {
			t.Fatalf("自动化 UA %q 不得累加阅读量，期望 10 实际 %d", ua, got.Views)
		}
	}

	// 正常浏览器 UA 应正常递增阅读量。
	reqHuman := httptest.NewRequest(http.MethodPost, "/api/v1/posts/1/view", nil)
	reqHuman.RemoteAddr = "198.51.100.99:5000"
	reqHuman.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36")
	reqHuman.Header.Set(UserCSRFHeaderName, UserCSRFHeaderValue)
	recHuman := httptest.NewRecorder()
	h.ServeHTTP(recHuman, reqHuman)
	if recHuman.Code != http.StatusOK {
		t.Fatalf("真人浏览器调用 view 预期 200，实际 %d body=%s", recHuman.Code, recHuman.Body.String())
	}
	var gotHuman domain.PostCounts
	if err := json.Unmarshal(recHuman.Body.Bytes(), &gotHuman); err != nil || gotHuman.Views != 11 {
		t.Fatalf("真人浏览器调用 view 应累加阅读量至 11，实际 %+v err=%v", gotHuman, err)
	}
}
