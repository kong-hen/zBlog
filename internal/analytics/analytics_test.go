package analytics

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"zblog/internal/domain"
)

func TestClassifyBotAndAutomatedUA(t *testing.T) {
	cases := []struct {
		ua       string
		wantOK   bool
		wantType domain.TrafficType
		wantName string
		wantRole domain.BotRole
		wantAuto bool
	}{
		{
			ua:       "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			wantOK:   true,
			wantType: domain.TrafficTypeSearchBot,
			wantName: "Googlebot",
			wantRole: domain.BotRoleSearch,
			wantAuto: true,
		},
		{
			ua:       "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; Google-Extended/1.0)",
			wantOK:   true,
			wantType: domain.TrafficTypeAIBot,
			wantName: "Google-Extended",
			wantRole: domain.BotRoleAITraining,
			wantAuto: true,
		},
		{
			ua:       "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)",
			wantOK:   true,
			wantType: domain.TrafficTypeAIBot,
			wantName: "GPTBot",
			wantRole: domain.BotRoleAITraining,
			wantAuto: true,
		},
		{
			ua:       "OAI-SearchBot/1.0; +https://openai.com/searchbot",
			wantOK:   true,
			wantType: domain.TrafficTypeAIBot,
			wantName: "OAI-SearchBot",
			wantRole: domain.BotRoleAISearch,
			wantAuto: true,
		},
		{
			ua:       "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; ChatGPT-User/1.0; +https://openai.com/bot",
			wantOK:   true,
			wantType: domain.TrafficTypeAIBot,
			wantName: "ChatGPT-User",
			wantRole: domain.BotRoleAIUser,
			wantAuto: true,
		},
		{
			ua:       "Mozilla/5.0 (compatible; PerplexityBot/1.0; +https://perplexity.ai/perplexitybot)",
			wantOK:   true,
			wantType: domain.TrafficTypeAIBot,
			wantName: "PerplexityBot",
			wantRole: domain.BotRoleAISearch,
			wantAuto: true,
		},
		{
			ua:       "ClaudeBot/1.0; +claudebot@anthropic.com",
			wantOK:   true,
			wantType: domain.TrafficTypeAIBot,
			wantName: "ClaudeBot",
			wantRole: domain.BotRoleAITraining,
			wantAuto: true,
		},
		{
			ua:       "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15 Applebot-Extended/0.1",
			wantOK:   true,
			wantType: domain.TrafficTypeAIBot,
			wantName: "Applebot-Extended",
			wantRole: domain.BotRoleAITraining,
			wantAuto: true,
		},
		{
			ua:       "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_5) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/13.1.1 Safari/605.1.15 (Applebot/0.1)",
			wantOK:   true,
			wantType: domain.TrafficTypeSearchBot,
			wantName: "Applebot",
			wantRole: domain.BotRoleSearch,
			wantAuto: true,
		},
		{
			ua:       "Mozilla/5.0 (compatible; Baiduspider/2.0; +http://www.baidu.com/search/spider.html)",
			wantOK:   true,
			wantType: domain.TrafficTypeSearchBot,
			wantName: "Baiduspider",
			wantRole: domain.BotRoleSearch,
			wantAuto: true,
		},
		{
			ua:       "Mozilla/5.0 (Linux; Android 5.0) AppleWebKit/537.36 (KHTML, like Gecko) Mobile Safari/537.36 (compatible; Bytespider; spider-feedback@bytedance.com)",
			wantOK:   true,
			wantType: domain.TrafficTypeAIBot,
			wantName: "Bytespider",
			wantRole: domain.BotRoleAITraining,
			wantAuto: true,
		},
		{
			ua:       "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
			wantOK:   false,
			wantAuto: false,
		},
		{
			ua:       "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/131.0.0.0 Safari/537.36",
			wantOK:   false,
			wantAuto: true,
		},
		{
			ua:       "curl/8.7.1",
			wantOK:   false,
			wantAuto: true,
		},
	}

	for _, tc := range cases {
		got, ok := ClassifyBot(tc.ua)
		if ok != tc.wantOK {
			t.Errorf("ClassifyBot(%q) ok=%v, want %v (got=%+v)", tc.ua, ok, tc.wantOK, got)
			continue
		}
		if ok {
			if got.TrafficType != tc.wantType || got.BotName != tc.wantName || got.BotRole != tc.wantRole {
				t.Errorf("ClassifyBot(%q) = %+v, want type=%s name=%s role=%s", tc.ua, got, tc.wantType, tc.wantName, tc.wantRole)
			}
		}
		if auto := IsAutomatedUserAgent(tc.ua); auto != tc.wantAuto {
			t.Errorf("IsAutomatedUserAgent(%q) = %v, want %v", tc.ua, auto, tc.wantAuto)
		}
	}
}

func TestResourceTypeAndReferrerHelpers(t *testing.T) {
	if got := ClassifyResourceType("/llms.txt"); got != domain.ResourceTypeLLMs {
		t.Fatalf("llms.txt 分类错误: %s", got)
	}
	if got := ClassifyResourceType("/posts/hello-world.md"); got != domain.ResourceTypeMarkdown {
		t.Fatalf(".md 镜像分类错误: %s", got)
	}
	if got := ClassifyResourceType("/sitemap-1.xml"); got != domain.ResourceTypeSitemap {
		t.Fatalf("sitemap 分片分类错误: %s", got)
	}
	if got := ClassifyResourceType("/rss.xml"); got != domain.ResourceTypeFeed {
		t.Fatalf("rss.xml 分类错误: %s", got)
	}
	if got := ClassifyResourceType("/posts/hello.html"); got != domain.ResourceTypeHTML {
		t.Fatalf("html 分类错误: %s", got)
	}
	if got := ClassifyResourceType("/categories/tech/"); got != domain.ResourceTypeHTML {
		t.Fatalf("目录页分类错误: %s", got)
	}

	if got := NormalizeReferrerHost("", "blog.example.com"); got != "direct" {
		t.Fatalf("空来源应为 direct，实际 %q", got)
	}
	if got := NormalizeReferrerHost("https://www.blog.example.com/posts/a.html", "blog.example.com"); got != "" {
		t.Fatalf("同站来源应跳过，实际 %q", got)
	}
	if got := NormalizeReferrerHost("https://www.google.com/search?q=zblog", "blog.example.com"); got != "google.com" {
		t.Fatalf("外站来源规整失败: %q", got)
	}
}

type mockTrafficStore struct {
	mu      sync.Mutex
	failErr error
	batches []domain.TrafficFlushBatch
}

func (m *mockTrafficStore) FlushTrafficBatch(_ context.Context, batch domain.TrafficFlushBatch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failErr != nil {
		return m.failErr
	}
	m.batches = append(m.batches, batch)
	return nil
}

func TestCollectorAggregationDedupAndRollback(t *testing.T) {
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC) // Asia/Shanghai = 2026-12-02 22:30
	curNow := now
	st := &mockTrafficStore{}

	col := New(Options{
		Store:            st,
		SiteURL:          "https://blog.example.com",
		AdminPath:        "/admin",
		Timezone:         "Asia/Shanghai",
		VisitorSalt:      []byte("unit-test-salt-32-bytes-12345678"),
		HumanDedupWindow: 30 * time.Second,
		Now:              func() time.Time { return curNow },
	})

	humanUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"

	// 同一真人 30 秒内连刷同一页去重，但跨页和超窗口后恢复计数。
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/posts/hello.html?utm=1",
		Referrer:  "https://chatgpt.com/c/123",
		PostID:    12,
		ClientIP:  "203.0.113.10",
		UserAgent: humanUA,
	})
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/posts/hello.html",
		Referrer:  "https://chatgpt.com/c/123",
		PostID:    12,
		ClientIP:  "203.0.113.10",
		UserAgent: humanUA,
	})
	// Bot UA 伪造调用真人上报应被过滤。
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/posts/hello.html",
		ClientIP:  "66.249.66.1",
		UserAgent: "Googlebot/2.1",
	})
	// 换页应记 1 次 PV，但不重复记 UV。
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/",
		Referrer:  "https://blog.example.com/posts/hello.html",
		ClientIP:  "203.0.113.10",
		UserAgent: humanUA,
	})

	// 爬虫抓取（包含 304 复爬、AI 抓取 .md 镜像与 404 异常）。
	col.RecordCrawlerHit(domain.CrawlerHitInput{
		Method:     http.MethodGet,
		Path:       "/posts/hello.html",
		StatusCode: http.StatusNotModified,
		ClientIP:   "66.249.66.1",
		UserAgent:  "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
		DurationMs: 4,
	})
	col.RecordCrawlerHit(domain.CrawlerHitInput{
		Method:     http.MethodGet,
		Path:       "/posts/hello.md",
		StatusCode: http.StatusOK,
		ClientIP:   "20.171.207.1",
		UserAgent:  "OAI-SearchBot/1.0; +https://openai.com/searchbot",
		DurationMs: 6,
	})
	col.RecordCrawlerHit(domain.CrawlerHitInput{
		Method:     http.MethodGet,
		Path:       "/assets/style.css",
		StatusCode: http.StatusOK,
		ClientIP:   "66.249.66.1",
		UserAgent:  "Googlebot/2.1",
	})

	// 模拟首次刷盘失败回滚，再成功刷盘。
	st.failErr = errors.New("db busy")
	if err := col.Flush(context.Background()); err == nil {
		t.Fatal("预期刷盘失败")
	}
	st.failErr = nil
	if err := col.Flush(context.Background()); err != nil {
		t.Fatalf("重试刷盘应成功: %v", err)
	}

	if len(st.batches) != 1 {
		t.Fatalf("预期刷盘 1 批次，实际 %d", len(st.batches))
	}
	b := st.batches[0]
	if len(b.Visitors) != 1 {
		t.Fatalf("同一真人当日多次访问应仅 1 个 UV 哈希，实际 %d", len(b.Visitors))
	}
	if len(b.Events) != 2 {
		t.Fatalf("预期记录 2 条爬虫明细（已忽略 /assets/*），实际 %d", len(b.Events))
	}
	if len(b.Referrers) != 1 || b.Referrers[0].ReferrerHost != "chatgpt.com" || b.Referrers[0].Hits != 1 {
		t.Fatalf("外部来源聚合异常: %+v", b.Referrers)
	}

	var humanHits, google3xx, oai2xx int64
	for _, s := range b.Summaries {
		if s.TrafficType == domain.TrafficTypeHuman {
			humanHits = s.Hits
		}
		if s.BotName == "Googlebot" {
			google3xx = s.Status3xx
		}
		if s.BotName == "OAI-SearchBot" {
			oai2xx = s.Status2xx
		}
	}
	if humanHits != 2 || google3xx != 1 || oai2xx != 1 {
		t.Fatalf("按日汇总异常: human=%d google3xx=%d oai2xx=%d summaries=%+v", humanHits, google3xx, oai2xx, b.Summaries)
	}
}

func TestShouldIgnorePathCaseInsensitiveAdminAndPathTraversal(t *testing.T) {
	// 1. ShouldIgnorePath 对 adminPath 大小写不敏感，且不误伤相似前缀路径。
	ignoreCases := []struct {
		raw       string
		adminPath string
		want      bool
	}{
		{"/admin", "/admin", true},
		{"/ADMIN", "/admin", true},
		{"/Admin/", "/admin", true},
		{"/ADMIN/api/posts", "/admin", true},
		{"/myadmin/login", "/MyAdmin/", true},
		{"/admin-guide.html", "/admin", false},
		{"/assets/../../index.html", "/admin", true},
		{"/uploads/../secret.png", "/admin", true},
		{"/API/v1/visit", "/admin", true},
		{"/posts/hello.html", "/admin", false},
	}
	for _, tc := range ignoreCases {
		if got := ShouldIgnorePath(tc.raw, tc.adminPath); got != tc.want {
			t.Errorf("ShouldIgnorePath(%q, %q) = %v, want %v", tc.raw, tc.adminPath, got, tc.want)
		}
	}

	// 2. Collector 在路径规范化前与规范化后双重校验 ShouldIgnorePath，防止路径穿越 404 污染统计。
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	st := &mockTrafficStore{}
	col := New(Options{
		Store:       st,
		SiteURL:     "https://blog.example.com",
		AdminPath:   "/admin",
		Timezone:    "Asia/Shanghai",
		VisitorSalt: []byte("traversal-test-salt-123456789012"),
		Now:         func() time.Time { return now },
	})
	humanUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"
	botUA := "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"

	ignoredPaths := []string{
		"/assets/../../index.html",
		"/assets/../../index.html?x=1#top",
		"/uploads/../secret.txt?v=2",
		"/ADMIN/",
		"/ADMIN/../../index.html",
		"/posts/../../admin/settings",
		"/posts/../../assets/app.js",
	}
	for _, p := range ignoredPaths {
		col.RecordCrawlerHit(domain.CrawlerHitInput{
			Method:     http.MethodGet,
			Path:       p,
			StatusCode: http.StatusNotFound,
			ClientIP:   "66.249.66.1",
			UserAgent:  botUA,
		})
		col.RecordHumanVisit(domain.HumanVisitInput{
			Path:      p,
			ClientIP:  "203.0.113.20",
			UserAgent: humanUA,
		})
	}
	// 正常文章路径仍应正常入账。
	col.RecordCrawlerHit(domain.CrawlerHitInput{
		Method:     http.MethodGet,
		Path:       "/posts/valid.html?ref=1",
		StatusCode: http.StatusOK,
		ClientIP:   "66.249.66.1",
		UserAgent:  botUA,
	})
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/posts/valid.html?ref=1",
		PostID:    42,
		ClientIP:  "203.0.113.20",
		UserAgent: humanUA,
	})

	if err := col.Flush(context.Background()); err != nil {
		t.Fatalf("刷盘失败: %v", err)
	}
	if len(st.batches) != 1 {
		t.Fatalf("预期刷盘 1 批次，实际 %d", len(st.batches))
	}
	b := st.batches[0]
	if len(b.Events) != 1 || b.Events[0].Path != "/posts/valid.html" {
		t.Fatalf("路径穿越请求应被全部过滤，实际事件: %+v", b.Events)
	}
	if len(b.Paths) != 2 {
		t.Fatalf("预期仅保留真人和蜘蛛各 1 条合法路径，实际 %+v", b.Paths)
	}
}

func TestCollectorCardinalityCapsAndPostIDDefense(t *testing.T) {
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	st := &mockTrafficStore{}
	col := New(Options{
		Store:               st,
		SiteURL:             "https://blog.example.com",
		AdminPath:           "/admin",
		Timezone:            "Asia/Shanghai",
		VisitorSalt:         []byte("cap-test-salt-123456789012345678"),
		HumanDedupWindow:    30 * time.Second,
		MaxPendingPaths:     2,
		MaxPendingReferrers: 2,
		Now:                 func() time.Time { return now },
	})
	humanUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"
	botUA := "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"

	// 1. 纵深防 PostID 投毒：非 /posts/*.html 路径传入 PostID 必须置 0，合法文章路径保留 PostID。
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/",
		PostID:    99,
		Referrer:  "https://google.com/search?q=1",
		ClientIP:  "198.51.100.1",
		UserAgent: humanUA,
	})
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/posts/article-a.html",
		PostID:    101,
		Referrer:  "https://bing.com/search?q=2",
		ClientIP:  "198.51.100.2",
		UserAgent: humanUA,
	})
	// 此时 paths 已达上限 2，继续上报非文章/文章路径应归并至 "/__other__" 且 PostID 置 0；
	// referrers 也已达上限 2，新来源应归并至 "other"。
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/posts/article-b.html",
		PostID:    202,
		Referrer:  "https://chatgpt.com/c/1",
		ClientIP:  "198.51.100.3",
		UserAgent: humanUA,
	})
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/archives/",
		PostID:    303,
		Referrer:  "https://perplexity.ai/search",
		ClientIP:  "198.51.100.4",
		UserAgent: humanUA,
	})
	// 命中已存在的 referrer（google.com）应继续计入原键。
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/",
		Referrer:  "https://www.google.com/search?q=again",
		ClientIP:  "198.51.100.5",
		UserAgent: humanUA,
	})
	// 爬虫新路径在 paths 已满时同样归并至 "/__other__"，且保留 Hits 与 ErrorHits。
	col.RecordCrawlerHit(domain.CrawlerHitInput{
		Method:     http.MethodGet,
		Path:       "/scan-404-a",
		StatusCode: http.StatusNotFound,
		ClientIP:   "66.249.66.1",
		UserAgent:  botUA,
	})
	col.RecordCrawlerHit(domain.CrawlerHitInput{
		Method:     http.MethodGet,
		Path:       "/scan-200-b",
		StatusCode: http.StatusOK,
		ClientIP:   "66.249.66.1",
		UserAgent:  botUA,
	})

	// 2. 验证 rollbackPending 回滚合并同样遵守基数上限，不致无限增长。
	day := now.In(col.loc).Format("2006-01-02")
	col.rollbackPending(domain.TrafficFlushBatch{
		Paths: []domain.TrafficPathDelta{
			{Day: day, Path: "/rollback-extra-1", TrafficType: domain.TrafficTypeSearchBot, ResourceType: domain.ResourceTypeHTML, PostID: 77, Hits: 3, ErrorHits: 1},
			{Day: day, Path: "/rollback-extra-2", TrafficType: domain.TrafficTypeSearchBot, ResourceType: domain.ResourceTypeHTML, PostID: 88, Hits: 2, ErrorHits: 2},
		},
		Referrers: []domain.TrafficReferrerDelta{
			{Day: day, ReferrerHost: "rollback-a.example", Hits: 4},
			{Day: day, ReferrerHost: "rollback-b.example", Hits: 5},
		},
	})

	if err := col.Flush(context.Background()); err != nil {
		t.Fatalf("刷盘失败: %v", err)
	}
	if len(st.batches) != 1 {
		t.Fatalf("预期刷盘 1 批次，实际 %d", len(st.batches))
	}
	b := st.batches[0]

	pathByKey := make(map[string]domain.TrafficPathDelta)
	for _, p := range b.Paths {
		pathByKey[string(p.TrafficType)+"|"+p.Path] = p
	}
	if home, ok := pathByKey["human|/"]; !ok || home.PostID != 0 || home.Hits != 2 {
		t.Fatalf("首页路径 PostID 必须被置 0 且累计 2 次命中，实际: %+v", home)
	}
	if postA, ok := pathByKey["human|/posts/article-a.html"]; !ok || postA.PostID != 101 || postA.Hits != 1 {
		t.Fatalf("合法文章路径应保留 PostID=101，实际: %+v", postA)
	}
	if humanOther, ok := pathByKey["human|/__other__"]; !ok || humanOther.ResourceType != domain.ResourceTypeOther || humanOther.PostID != 0 || humanOther.Hits != 2 {
		t.Fatalf("真人溢出路径应归并至 /__other__（other/PostID=0/Hits=2），实际: %+v", humanOther)
	}
	if botOther, ok := pathByKey["search_bot|/__other__"]; !ok || botOther.ResourceType != domain.ResourceTypeOther || botOther.PostID != 0 || botOther.Hits != 7 || botOther.ErrorHits != 4 {
		t.Fatalf("爬虫溢出与回滚路径应归并至 /__other__（Hits=7/ErrorHits=4），实际: %+v", botOther)
	}
	if len(b.Paths) != 4 {
		t.Fatalf("路径键总数应受上限约束（2 原键 + 真人/蜘蛛各 1 个 /__other__），实际 %d: %+v", len(b.Paths), b.Paths)
	}

	refByHost := make(map[string]int64)
	for _, r := range b.Referrers {
		refByHost[r.ReferrerHost] = r.Hits
	}
	if refByHost["google.com"] != 2 || refByHost["bing.com"] != 1 || refByHost["other"] != 11 || len(refByHost) != 3 {
		t.Fatalf("来源域名基数上限与回滚合并异常: %+v", refByHost)
	}
}

func TestRecordHumanVisitIgnoresPostIDForMarkdownPath(t *testing.T) {
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	st := &mockTrafficStore{}
	col := New(Options{
		Store:       st,
		SiteURL:     "https://blog.example.com",
		AdminPath:   "/admin",
		Timezone:    "Asia/Shanghai",
		VisitorSalt: []byte("md-postid-test-salt-123456789012"),
		Now:         func() time.Time { return now },
	})
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:      "/posts/hello.md",
		PostID:    55,
		ClientIP:  "198.51.100.9",
		UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36",
	})
	if err := col.Flush(context.Background()); err != nil {
		t.Fatalf("刷盘失败: %v", err)
	}
	if len(st.batches) != 1 || len(st.batches[0].Paths) != 1 {
		t.Fatalf("刷盘结果异常: %+v", st.batches)
	}
	if st.batches[0].Paths[0].PostID != 0 {
		t.Fatalf(".md 路径不应接受外部 PostID，实际 %d", st.batches[0].Paths[0].PostID)
	}
}
