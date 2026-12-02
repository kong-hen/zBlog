package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"zblog/internal/domain"
)

func TestTrafficAnalyticsFlushOverviewEventsAndCleanup(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "analytics.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer func() { _ = st.Close() }()

	// 创建一篇已发布文章以验证热门受访路径标题关联。
	pubAt := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	post := &domain.Post{
		Slug:        "edgeone-cdn-guide",
		Title:       "EdgeOne CDN 实战指南",
		ContentMD:   "hello",
		ContentHTML: "<p>hello</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &pubAt,
	}
	if err := st.CreatePost(ctx, post, nil); err != nil {
		t.Fatalf("创建测试文章失败: %v", err)
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 2, 22, 30, 0, 0, loc)
	today := "2026-12-02"
	hourBucket := "2026-12-02T22"
	oldDay := "2026-10-15"
	oldTime := now.AddDate(0, 0, -45).UTC()

	batch := domain.TrafficFlushBatch{
		Summaries: []domain.TrafficSummaryDelta{
			{Day: today, TrafficType: domain.TrafficTypeHuman, Hits: 5, Status2xx: 5},
			{Day: today, TrafficType: domain.TrafficTypeSearchBot, BotName: "Googlebot", BotRole: domain.BotRoleSearch, Hits: 4, Status2xx: 2, Status3xx: 1, Status4xx: 1},
			{Day: today, TrafficType: domain.TrafficTypeAIBot, BotName: "OAI-SearchBot", BotRole: domain.BotRoleAISearch, Hits: 3, Status2xx: 3},
			{Day: today, TrafficType: domain.TrafficTypeAIBot, BotName: "GPTBot", BotRole: domain.BotRoleAITraining, Hits: 2, Status2xx: 2},
			{Day: "2026-11-24", TrafficType: domain.TrafficTypeHuman, Hits: 2, Status2xx: 2}, // 上个 7 天周期基数
		},
		Visitors: []domain.TrafficVisitorDelta{
			{Day: today, VisitorHash: "vis-a"},
			{Day: today, VisitorHash: "vis-b"},
			{Day: today, VisitorHash: "vis-a"}, // 重复哈希不应重复增 UV
		},
		Hourly: []domain.TrafficHourlyDelta{
			{HourBucket: hourBucket, TrafficType: domain.TrafficTypeHuman, Hits: 5},
			{HourBucket: hourBucket, TrafficType: domain.TrafficTypeSearchBot, Hits: 4},
			{HourBucket: hourBucket, TrafficType: domain.TrafficTypeAIBot, Hits: 5},
			{HourBucket: "2026-10-15T10", TrafficType: domain.TrafficTypeHuman, Hits: 1},
		},
		Paths: []domain.TrafficPathDelta{
			{Day: today, Path: "/posts/edgeone-cdn-guide.html", TrafficType: domain.TrafficTypeHuman, ResourceType: domain.ResourceTypeHTML, PostID: post.ID, Hits: 4},
			{Day: today, Path: "/posts/edgeone-cdn-guide.md", TrafficType: domain.TrafficTypeAIBot, ResourceType: domain.ResourceTypeMarkdown, Hits: 3},
			{Day: today, Path: "/llms.txt", TrafficType: domain.TrafficTypeAIBot, ResourceType: domain.ResourceTypeLLMs, Hits: 2},
			{Day: today, Path: "/broken-old-link", TrafficType: domain.TrafficTypeSearchBot, ResourceType: domain.ResourceTypeOther, Hits: 1, ErrorHits: 1},
		},
		Referrers: []domain.TrafficReferrerDelta{
			{Day: today, ReferrerHost: "google.com", Hits: 3},
			{Day: today, ReferrerHost: "direct", Hits: 2},
		},
		Events: []domain.CrawlerEvent{
			{
				OccurredAt:   now.UTC().Add(-10 * time.Minute),
				TrafficType:  domain.TrafficTypeSearchBot,
				BotName:      "Googlebot",
				BotRole:      domain.BotRoleSearch,
				Method:       "GET",
				Path:         "/posts/edgeone-cdn-guide.html",
				ResourceType: domain.ResourceTypeHTML,
				StatusCode:   304,
				IPAddr:       "66.249.66.1",
				UserAgent:    "Mozilla/5.0 (compatible; Googlebot/2.1)",
				DurationMs:   3,
			},
			{
				OccurredAt:   now.UTC().Add(-5 * time.Minute),
				TrafficType:  domain.TrafficTypeAIBot,
				BotName:      "OAI-SearchBot",
				BotRole:      domain.BotRoleAISearch,
				Method:       "GET",
				Path:         "/posts/edgeone-cdn-guide.md",
				ResourceType: domain.ResourceTypeMarkdown,
				StatusCode:   200,
				IPAddr:       "20.171.207.1",
				UserAgent:    "OAI-SearchBot/1.0",
				DurationMs:   5,
			},
			{
				OccurredAt:   oldTime,
				TrafficType:  domain.TrafficTypeAIBot,
				BotName:      "GPTBot",
				BotRole:      domain.BotRoleAITraining,
				Method:       "GET",
				Path:         "/llms.txt",
				ResourceType: domain.ResourceTypeLLMs,
				StatusCode:   200,
				IPAddr:       "20.171.207.2",
				UserAgent:    "GPTBot/1.2",
				DurationMs:   8,
			},
		},
	}

	if err := st.FlushTrafficBatch(ctx, batch); err != nil {
		t.Fatalf("首次刷盘失败: %v", err)
	}
	// 再次刷入同日同一访客哈希，确保 UV 不重复叠加。
	if err := st.FlushTrafficBatch(ctx, domain.TrafficFlushBatch{
		Visitors: []domain.TrafficVisitorDelta{{Day: today, VisitorHash: "vis-a"}, {Day: oldDay, VisitorHash: "vis-old"}},
	}); err != nil {
		t.Fatalf("二次刷盘失败: %v", err)
	}

	todaySum, err := st.GetTrafficTodaySummary(ctx, today)
	if err != nil {
		t.Fatalf("查询今日摘要失败: %v", err)
	}
	if todaySum.HumanPV != 5 || todaySum.HumanUV != 2 || todaySum.SearchBotHits != 4 || todaySum.AIBotHits != 5 {
		t.Fatalf("今日摘要不符合预期: %+v", todaySum)
	}

	ov7d, err := st.GetTrafficOverview(ctx, domain.TrafficRange7D, now, loc)
	if err != nil {
		t.Fatalf("查询 7d 看板失败: %v", err)
	}
	if len(ov7d.Trend) != 7 || ov7d.Summary.HumanPV != 5 || ov7d.Summary.HumanUV != 2 || ov7d.Summary.PrevHumanPV != 2 {
		t.Fatalf("7d 概览异常: trend=%d summary=%+v", len(ov7d.Trend), ov7d.Summary)
	}
	if ov7d.Summary.AISearchHits != 3 || ov7d.Summary.AITrainingHits != 2 || ov7d.Summary.BotErrorHits != 1 || ov7d.Summary.Bot3xxHits != 1 || ov7d.Summary.SearchBot3xxHits != 1 {
		t.Fatalf("7d AI/状态码汇总异常: %+v", ov7d.Summary)
	}
	if len(ov7d.TopPaths.AIBot) == 0 || ov7d.TopPaths.AIBot[0].Title != "EdgeOne CDN 实战指南" {
		t.Fatalf("Markdown 镜像路径应正确反查文章标题，实际: %+v", ov7d.TopPaths.AIBot)
	}
	if len(ov7d.ErrorPaths) != 1 || ov7d.ErrorPaths[0].Path != "/broken-old-link" {
		t.Fatalf("异常路径榜单异常: %+v", ov7d.ErrorPaths)
	}

	ov24h, err := st.GetTrafficOverview(ctx, domain.TrafficRange24H, now, loc)
	if err != nil {
		t.Fatalf("查询 24h 看板失败: %v", err)
	}
	if len(ov24h.Trend) != 24 || ov24h.Granularity != "hour" {
		t.Fatalf("24h 趋势桶数或粒度错误: len=%d gran=%s", len(ov24h.Trend), ov24h.Granularity)
	}
	if ov24h.Summary.SearchBot3xxHits != 1 || ov24h.Summary.Bot3xxHits != 1 {
		t.Fatalf("24h 搜索引擎 3xx 统计异常: %+v", ov24h.Summary)
	}

	eventsPage, bots, err := st.ListCrawlerEvents(ctx, domain.CrawlerEventFilter{
		TrafficType: string(domain.TrafficTypeSearchBot),
		StatusClass: "3xx",
		Page:        1,
		PageSize:    10,
	})
	if err != nil {
		t.Fatalf("筛选爬虫明细失败: %v", err)
	}
	if eventsPage.Total != 1 || len(eventsPage.Items) != 1 || eventsPage.Items[0].StatusCode != 304 {
		t.Fatalf("3xx 爬虫明细筛选结果异常: %+v", eventsPage)
	}
	if len(bots) != 1 || bots[0] != "Googlebot" {
		t.Fatalf("按 search_bot 筛选时可用 Bot 列表应仅包含 Googlebot，实际 %+v", bots)
	}

	_, allBots, err := st.ListCrawlerEvents(ctx, domain.CrawlerEventFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("查询全量爬虫明细失败: %v", err)
	}
	if len(allBots) != 3 {
		t.Fatalf("全量筛选时可用 Bot 列表应含 3 项，实际 %+v", allBots)
	}

	deleted, err := st.CleanExpiredTrafficData(ctx, 30, now, loc)
	if err != nil {
		t.Fatalf("清理 30 天前过期明细失败: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("预期删除 1 条 45 天前过期爬虫明细，实际 %d", deleted)
	}
}

func TestTrafficAnalyticsSecurityConsistencyAndUVFallback(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "analytics-fixes.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer func() { _ = st.Close() }()

	// 1. 确认零命中索引 idx_traffic_daily_summary_type_day 已从 007 迁移移除。
	var deadIdx int
	if err := st.readDB.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM sqlite_master
		WHERE type = 'index' AND name = 'idx_traffic_daily_summary_type_day'`,
	).Scan(&deadIdx); err != nil {
		t.Fatalf("查询索引失败: %v", err)
	}
	if deadIdx != 0 {
		t.Fatalf("零命中索引 idx_traffic_daily_summary_type_day 不应被创建，实际 count=%d", deadIdx)
	}

	// 2. 创建已发布文章与草稿文章，验证 enrichPathTitles 不泄露草稿标题且 post_id 不被覆盖。
	pubAt := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	pubPost := &domain.Post{
		Slug:        "public-post",
		Title:       "公开正式文章",
		ContentMD:   "public",
		ContentHTML: "<p>public</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &pubAt,
	}
	if err := st.CreatePost(ctx, pubPost, nil); err != nil {
		t.Fatalf("创建已发布文章失败: %v", err)
	}
	draftPost := &domain.Post{
		Slug:        "secret-draft",
		Title:       "未发布机密草稿",
		ContentMD:   "secret",
		ContentHTML: "<p>secret</p>",
		Status:      domain.StatusDraft,
	}
	if err := st.CreatePost(ctx, draftPost, nil); err != nil {
		t.Fatalf("创建草稿文章失败: %v", err)
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 2, 22, 30, 0, 0, loc)
	today := "2026-12-02"
	yesterday := "2026-12-01"
	expiredDay := "2026-11-28"

	// 首次刷盘写入合法 post_id；二次刷盘试图用草稿 post_id 覆盖同一路径，应被保留原值。
	if err := st.FlushTrafficBatch(ctx, domain.TrafficFlushBatch{
		Paths: []domain.TrafficPathDelta{
			{Day: today, Path: "/posts/public-post.html", TrafficType: domain.TrafficTypeHuman, ResourceType: domain.ResourceTypeHTML, PostID: pubPost.ID, Hits: 3},
			{Day: today, Path: "/posts/secret-draft.html", TrafficType: domain.TrafficTypeHuman, ResourceType: domain.ResourceTypeHTML, PostID: draftPost.ID, Hits: 2},
			{Day: today, Path: "/", TrafficType: domain.TrafficTypeHuman, ResourceType: domain.ResourceTypeHTML, PostID: pubPost.ID, Hits: 1},
		},
		Summaries: []domain.TrafficSummaryDelta{
			{Day: today, TrafficType: domain.TrafficTypeSearchBot, BotName: "Googlebot", BotRole: domain.BotRoleSearch, Hits: 5, Status2xx: 3, Status3xx: 2},
			{Day: today, TrafficType: domain.TrafficTypeAIBot, BotName: "OAI-SearchBot", BotRole: domain.BotRoleAISearch, Hits: 4, Status2xx: 1, Status3xx: 3},
			{Day: today, TrafficType: domain.TrafficTypeHuman, Hits: 5, Status2xx: 5},
			{Day: yesterday, TrafficType: domain.TrafficTypeHuman, Hits: 10, Status2xx: 10},
			{Day: expiredDay, TrafficType: domain.TrafficTypeHuman, Hits: 100, Status2xx: 100},
		},
		Visitors: []domain.TrafficVisitorDelta{
			{Day: today, VisitorHash: "v-1"},
			{Day: today, VisitorHash: "v-2"},
			{Day: yesterday, VisitorHash: "v-1"},
			{Day: yesterday, VisitorHash: "v-2"},
			{Day: yesterday, VisitorHash: "v-old-1"},
			{Day: yesterday, VisitorHash: "v-old-2"},
			{Day: yesterday, VisitorHash: "v-old-3"},
			{Day: yesterday, VisitorHash: "v-old-4"},
		},
		Hourly: []domain.TrafficHourlyDelta{
			{HourBucket: "2026-12-02T22", TrafficType: domain.TrafficTypeHuman, Hits: 5},
			{HourBucket: "2026-12-02T22", TrafficType: domain.TrafficTypeSearchBot, Hits: 1},
			{HourBucket: "2026-12-02T22", TrafficType: domain.TrafficTypeAIBot, Hits: 1},
		},
		Events: []domain.CrawlerEvent{
			// 刻意插入多于小时表总数（1+1=2）的异常事件与 3xx 事件，验证 24h 口径钳位防健康率为负。
			{OccurredAt: now.UTC().Add(-20 * time.Minute), TrafficType: domain.TrafficTypeSearchBot, BotName: "Googlebot", BotRole: domain.BotRoleSearch, Method: "GET", Path: "/bad-1", ResourceType: domain.ResourceTypeOther, StatusCode: 404},
			{OccurredAt: now.UTC().Add(-15 * time.Minute), TrafficType: domain.TrafficTypeSearchBot, BotName: "Googlebot", BotRole: domain.BotRoleSearch, Method: "GET", Path: "/bad-2", ResourceType: domain.ResourceTypeOther, StatusCode: 500},
			{OccurredAt: now.UTC().Add(-10 * time.Minute), TrafficType: domain.TrafficTypeAIBot, BotName: "OAI-SearchBot", BotRole: domain.BotRoleAISearch, Method: "GET", Path: "/bad-3", ResourceType: domain.ResourceTypeOther, StatusCode: 404},
			{OccurredAt: now.UTC().Add(-8 * time.Minute), TrafficType: domain.TrafficTypeSearchBot, BotName: "Googlebot", BotRole: domain.BotRoleSearch, Method: "GET", Path: "/redir", ResourceType: domain.ResourceTypeHTML, StatusCode: 304},
			{OccurredAt: now.UTC().Add(-5 * time.Minute), TrafficType: domain.TrafficTypeAIBot, BotName: "OAI-SearchBot", BotRole: domain.BotRoleAISearch, Method: "GET", Path: "/ai-redir", ResourceType: domain.ResourceTypeHTML, StatusCode: 304},
		},
	}); err != nil {
		t.Fatalf("刷盘测试数据失败: %v", err)
	}
	if err := st.FlushTrafficBatch(ctx, domain.TrafficFlushBatch{
		Paths: []domain.TrafficPathDelta{
			{Day: today, Path: "/posts/public-post.html", TrafficType: domain.TrafficTypeHuman, ResourceType: domain.ResourceTypeHTML, PostID: draftPost.ID, Hits: 1},
		},
	}); err != nil {
		t.Fatalf("二次刷盘失败: %v", err)
	}

	// 验证 traffic_daily_paths.post_id 未被后续非法值覆盖。
	var storedPostID int64
	if err := st.readDB.QueryRowContext(ctx, `
		SELECT post_id FROM traffic_daily_paths
		WHERE day = ? AND path = '/posts/public-post.html' AND traffic_type = 'human'`, today,
	).Scan(&storedPostID); err != nil {
		t.Fatalf("读取 post_id 失败: %v", err)
	}
	if storedPostID != pubPost.ID {
		t.Fatalf("已有 post_id 不应被后续刷盘覆盖，预期 %d，实际 %d", pubPost.ID, storedPostID)
	}

	// 模拟 expiredDay 已超出访客表保留期（仅有按日汇总 unique_visitors=50，无 traffic_daily_visitors 记录）。
	if _, err := st.writeDB.ExecContext(ctx, `
		UPDATE traffic_daily_summary SET unique_visitors = 50
		WHERE day = ? AND traffic_type = 'human'`, expiredDay,
	); err != nil {
		t.Fatalf("设置过期日期 UV 失败: %v", err)
	}

	// 3. 验证 7d 概览：SearchBot3xxHits 仅含搜索蜘蛛 3xx、多日 UV 补偿过期天不骤降、草稿标题不泄露。
	ov7d, err := st.GetTrafficOverview(ctx, domain.TrafficRange7D, now, loc)
	if err != nil {
		t.Fatalf("查询 7d 概览失败: %v", err)
	}
	if ov7d.Summary.SearchBot3xxHits != 2 || ov7d.Summary.Bot3xxHits != 5 {
		t.Fatalf("SearchBot3xxHits 应仅统计搜索蜘蛛 3xx(=2)，Bot3xxHits=5，实际: %+v", ov7d.Summary)
	}
	// today+yesterday 去重 UV=6（v-1, v-2, v-old-1..4），expiredDay 补偿 50 -> 56（未骤降为 6）。
	if ov7d.Summary.HumanUV != 56 {
		t.Fatalf("部分日期缺失访客表时多日 UV 应补偿过期天为 56，实际 %d", ov7d.Summary.HumanUV)
	}

	titles := make(map[string]string)
	for _, p := range ov7d.TopPaths.Human {
		titles[p.Path] = p.Title
	}
	if titles["/posts/public-post.html"] != "公开正式文章" {
		t.Fatalf("已发布文章应反查标题，实际: %q", titles["/posts/public-post.html"])
	}
	if titles["/posts/secret-draft.html"] != "/posts/secret-draft.html" {
		t.Fatalf("草稿文章标题严禁泄露，实际: %q", titles["/posts/secret-draft.html"])
	}
	if titles["/"] != "站点首页" {
		t.Fatalf("非文章路径即使遗留 post_id 也应返回站点首页，实际: %q", titles["/"])
	}

	// 4. 验证 24h 概览口径一致性：BotErrorHits 不超过总抓取数；昨日在 24h 窗口无 PV 时不引入昨日噪音 UV。
	ov24h, err := st.GetTrafficOverview(ctx, domain.TrafficRange24H, now, loc)
	if err != nil {
		t.Fatalf("查询 24h 概览失败: %v", err)
	}
	totalBots24h := ov24h.Summary.SearchBotHits + ov24h.Summary.AIBotHits
	if ov24h.Summary.BotErrorHits > totalBots24h {
		t.Fatalf("24h BotErrorHits(%d) 不得超过总抓取数(%d)", ov24h.Summary.BotErrorHits, totalBots24h)
	}
	if ov24h.Summary.Bot4xxHits+ov24h.Summary.Bot5xxHits != ov24h.Summary.BotErrorHits {
		t.Fatalf("24h 4xx+5xx 应等于 BotErrorHits: %+v", ov24h.Summary)
	}
	if ov24h.Summary.SearchBot3xxHits > ov24h.Summary.SearchBotHits {
		t.Fatalf("24h SearchBot3xxHits 不得超过 SearchBotHits: %+v", ov24h.Summary)
	}
	// 昨日在 2026-12-01T23 无流量，24h 窗口全部真人访问在今日（2 个访客），不应被昨日 6 个访客拉高到 5。
	if ov24h.Summary.HumanUV != 2 {
		t.Fatalf("24h 窗口昨日无小时流量时 HumanUV 应精确为今日 2，实际 %d", ov24h.Summary.HumanUV)
	}

	// 再向 2026-12-01T23 写入 1 条真人 PV：跨天两日均有流量时，UV 上限应受 endDayUV(2)+startDayHumanPV(1)=3 约束。
	if err := st.FlushTrafficBatch(ctx, domain.TrafficFlushBatch{
		Hourly: []domain.TrafficHourlyDelta{
			{HourBucket: "2026-12-01T23", TrafficType: domain.TrafficTypeHuman, Hits: 1},
		},
	}); err != nil {
		t.Fatalf("写入跨日小时流量失败: %v", err)
	}
	ov24hCross, err := st.GetTrafficOverview(ctx, domain.TrafficRange24H, now, loc)
	if err != nil {
		t.Fatalf("查询跨日 24h 概览失败: %v", err)
	}
	if ov24hCross.Summary.HumanUV != 3 {
		t.Fatalf("24h 跨日均有流量时 HumanUV 应受 endDayUV+startDayHumanPV=3 上限约束，实际 %d", ov24hCross.Summary.HumanUV)
	}

	// 5. 验证 ListCrawlerEvents 按 ai_bot 筛选时 availableBots 仅含 AI 爬虫，且 LIKE 转义复用 escapeSQLLike 生效。
	aiPage, aiBots, err := st.ListCrawlerEvents(ctx, domain.CrawlerEventFilter{
		TrafficType: string(domain.TrafficTypeAIBot),
		Query:       "ai-redir",
		Page:        1,
		PageSize:    10,
	})
	if err != nil {
		t.Fatalf("查询 AI 爬虫明细失败: %v", err)
	}
	if aiPage.Total != 1 || len(aiBots) != 1 || aiBots[0] != "OAI-SearchBot" {
		t.Fatalf("ai_bot 筛选结果或 availableBots 异常: total=%d bots=%+v", aiPage.Total, aiBots)
	}
}
