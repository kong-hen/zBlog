package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"zblog/internal/admin"
	"zblog/internal/analytics"
	"zblog/internal/domain"
)

func TestAnalyticsEndpointsAndDashboardTodaySummary(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := env.now.In(loc)
	today := now.Format("2006-01-02")

	// 写入测试流量数据（包含一条 40 天前的过期明细用于验证清理接口）。
	col := analytics.New(analytics.Options{
		Store:       env.store,
		SiteURL:     env.cfg.SiteURL,
		AdminPath:   env.cfg.AdminPath,
		Timezone:    "Asia/Shanghai",
		VisitorSalt: []byte("admin-analytics-test-salt-123456"),
		Now:         func() time.Time { return env.now },
	})
	col.RecordHumanVisit(domain.HumanVisitInput{
		Path:       "/posts/hello.html",
		Referrer:   "https://www.google.com/search?q=zblog",
		ClientIP:   "198.51.100.1",
		UserAgent:  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36",
		OccurredAt: now,
	})
	col.RecordCrawlerHit(domain.CrawlerHitInput{
		Method:     http.MethodGet,
		Path:       "/posts/hello.html",
		StatusCode: http.StatusNotModified,
		ClientIP:   "66.249.66.1",
		UserAgent:  "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
		DurationMs: 4,
		OccurredAt: now,
	})
	col.RecordCrawlerHit(domain.CrawlerHitInput{
		Method:     http.MethodGet,
		Path:       "/llms.txt",
		StatusCode: http.StatusOK,
		ClientIP:   "20.171.207.1",
		UserAgent:  "OAI-SearchBot/1.0; +https://openai.com/searchbot",
		DurationMs: 6,
		OccurredAt: now,
	})
	col.RecordCrawlerHit(domain.CrawlerHitInput{
		Method:     http.MethodGet,
		Path:       "/old-entry.html",
		StatusCode: http.StatusNotFound,
		ClientIP:   "20.171.207.2",
		UserAgent:  "GPTBot/1.2",
		DurationMs: 3,
		OccurredAt: now.AddDate(0, 0, -40),
	})
	if err := col.Flush(context.Background()); err != nil {
		t.Fatalf("刷盘测试流量数据失败: %v", err)
	}

	// 1. 未登录请求必须返回 401。
	unauthReq := httptest.NewRequest(http.MethodGet, env.cfg.AdminPath+"/api/analytics/overview", nil)
	unauthRec := httptest.NewRecorder()
	env.handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录访问流量分析预期 401，实际 %d", unauthRec.Code)
	}

	// 2. 概览页 /api/dashboard 应返回今日流量摘要 traffic_today。
	dashReq := httptest.NewRequest(http.MethodGet, env.cfg.AdminPath+"/api/dashboard", nil)
	dashReq.AddCookie(cookie)
	dashRec := httptest.NewRecorder()
	env.handler.ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("查询 dashboard 失败: %d %s", dashRec.Code, dashRec.Body.String())
	}
	var dashBody struct {
		TrafficToday domain.TrafficTodaySummary `json:"traffic_today"`
	}
	if err := json.Unmarshal(dashRec.Body.Bytes(), &dashBody); err != nil {
		t.Fatalf("解析 dashboard 响应失败: %v", err)
	}
	if dashBody.TrafficToday.Day != today || dashBody.TrafficToday.HumanPV != 1 || dashBody.TrafficToday.SearchBotHits != 1 || dashBody.TrafficToday.AIBotHits != 1 {
		t.Fatalf("dashboard 今日流量摘要不符合预期: %+v", dashBody.TrafficToday)
	}

	// 3. 流量看板概览接口 /api/analytics/overview?range=7d。
	ovReq := httptest.NewRequest(http.MethodGet, env.cfg.AdminPath+"/api/analytics/overview?range=7d", nil)
	ovReq.AddCookie(cookie)
	ovRec := httptest.NewRecorder()
	env.handler.ServeHTTP(ovRec, ovReq)
	if ovRec.Code != http.StatusOK {
		t.Fatalf("查询流量分析概览失败: %d %s", ovRec.Code, ovRec.Body.String())
	}
	var ovBody struct {
		Range         string                         `json:"range"`
		RetentionDays int                            `json:"retention_days"`
		Summary       domain.TrafficSummaryMetrics   `json:"summary"`
		Trend         []domain.TrafficTrendPoint     `json:"trend"`
		AIBots        []domain.BotBreakdownItem      `json:"ai_bots"`
		SearchBots    []domain.BotBreakdownItem      `json:"search_bots"`
		Resources     []domain.ResourceBreakdownItem `json:"resources"`
		CDNHint       struct {
			RealIPHeader   string `json:"real_ip_header"`
			TrustedProxies string `json:"trusted_proxies"`
		} `json:"cdn_hint"`
	}
	if err := json.Unmarshal(ovRec.Body.Bytes(), &ovBody); err != nil {
		t.Fatalf("解析流量概览失败: %v", err)
	}
	if ovBody.Range != "7d" || ovBody.RetentionDays != 30 || len(ovBody.Trend) != 7 {
		t.Fatalf("流量概览基础字段异常: %+v", ovBody)
	}
	if ovBody.Summary.HumanPV != 1 || ovBody.Summary.HumanUV != 1 || ovBody.Summary.SearchBotHits != 1 || ovBody.Summary.SearchBot3xxHits != 1 || ovBody.Summary.AIBotHits != 1 {
		t.Fatalf("流量概览统计数字异常: %+v", ovBody.Summary)
	}
	if strings.TrimSpace(ovBody.CDNHint.TrustedProxies) == "" || !strings.Contains(ovBody.CDNHint.TrustedProxies, "127.0.0.1/32") {
		t.Fatalf("cdn_hint.trusted_proxies 应返回有效代理白名单文本，实际: %+v", ovBody.CDNHint)
	}

	// 4. 爬虫明细筛选接口 /api/analytics/events?type=ai_bot（仅返回 ai_bot 分类下的 Bot 清单）。
	evReq := httptest.NewRequest(http.MethodGet, env.cfg.AdminPath+"/api/analytics/events?type=ai_bot&page=1&page_size=10", nil)
	evReq.AddCookie(cookie)
	evRec := httptest.NewRecorder()
	env.handler.ServeHTTP(evRec, evReq)
	if evRec.Code != http.StatusOK {
		t.Fatalf("查询爬虫明细失败: %d %s", evRec.Code, evRec.Body.String())
	}
	var evBody struct {
		Total         int                   `json:"total"`
		Items         []domain.CrawlerEvent `json:"items"`
		AvailableBots []string              `json:"available_bots"`
	}
	if err := json.Unmarshal(evRec.Body.Bytes(), &evBody); err != nil {
		t.Fatalf("解析爬虫明细失败: %v", err)
	}
	if evBody.Total != 2 || len(evBody.AvailableBots) != 2 {
		t.Fatalf("AI 爬虫明细查询结果异常（available_bots 应仅含 2 个 AI Bot）: %+v", evBody)
	}

	// 不带 type 参数时应返回全部 3 个 Bot。
	allEvReq := httptest.NewRequest(http.MethodGet, env.cfg.AdminPath+"/api/analytics/events?page=1&page_size=10", nil)
	allEvReq.AddCookie(cookie)
	allEvRec := httptest.NewRecorder()
	env.handler.ServeHTTP(allEvRec, allEvReq)
	if allEvRec.Code != http.StatusOK {
		t.Fatalf("查询全量爬虫明细失败: %d %s", allEvRec.Code, allEvRec.Body.String())
	}
	var allEvBody struct {
		AvailableBots []string `json:"available_bots"`
	}
	if err := json.Unmarshal(allEvRec.Body.Bytes(), &allEvBody); err != nil {
		t.Fatalf("解析全量爬虫明细失败: %v", err)
	}
	if len(allEvBody.AvailableBots) != 3 {
		t.Fatalf("全量爬虫明细 available_bots 应含 3 项，实际: %+v", allEvBody.AvailableBots)
	}

	// 5. 保留期设置与清理接口 /api/analytics/cleanup（校验 CSRF 与非法边界，再正常清理 40 天前记录）。
	badClean := httptest.NewRequest(http.MethodPost, env.cfg.AdminPath+"/api/analytics/cleanup", bytes.NewBufferString(`{"retention_days":3}`))
	badClean.AddCookie(cookie)
	badClean.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	badRec := httptest.NewRecorder()
	env.handler.ServeHTTP(badRec, badClean)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("非法保留天数 3 预期 400，实际 %d %s", badRec.Code, badRec.Body.String())
	}

	okClean := httptest.NewRequest(http.MethodPost, env.cfg.AdminPath+"/api/analytics/cleanup", bytes.NewBufferString(`{"retention_days":30}`))
	okClean.AddCookie(cookie)
	okClean.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	okRec := httptest.NewRecorder()
	env.handler.ServeHTTP(okRec, okClean)
	if okRec.Code != http.StatusOK {
		t.Fatalf("执行保留期清理失败: %d %s", okRec.Code, okRec.Body.String())
	}
	var cleanResp struct {
		RetentionDays int    `json:"retention_days"`
		DeletedEvents int64  `json:"deleted_events"`
		Message       string `json:"message"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &cleanResp); err != nil {
		t.Fatalf("解析清理响应失败: %v", err)
	}
	if cleanResp.RetentionDays != 30 || cleanResp.DeletedEvents != 1 || cleanResp.Message != "已保存保留期为 30 天，本次清理过期爬虫明细 1 条" {
		t.Fatalf("预期保留 30 天并清理 1 条 40 天前记录，实际 %+v", cleanResp)
	}
}

func TestAnalyticsCleanupChunkedEmptyBodyAndMessage(t *testing.T) {
	env := newTestEnv(t, nil)
	cookie := env.setupAndLogin()

	// 先设置保留期为 14 天，再写入一条 20 天前的爬虫明细。
	if err := env.store.SetSettings(context.Background(), map[string]string{
		domain.SettingAnalyticsRetentionDays: "14",
	}); err != nil {
		t.Fatalf("设置保留期失败: %v", err)
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := env.now.In(loc)
	col := analytics.New(analytics.Options{
		Store:       env.store,
		SiteURL:     env.cfg.SiteURL,
		AdminPath:   env.cfg.AdminPath,
		Timezone:    "Asia/Shanghai",
		VisitorSalt: []byte("cleanup-chunked-test-salt-123456"),
		Now:         func() time.Time { return env.now },
	})
	col.RecordCrawlerHit(domain.CrawlerHitInput{
		Method:     http.MethodGet,
		Path:       "/expired-20d.html",
		StatusCode: http.StatusOK,
		ClientIP:   "20.171.207.2",
		UserAgent:  "GPTBot/1.2",
		OccurredAt: now.AddDate(0, 0, -20),
	})
	if err := col.Flush(context.Background()); err != nil {
		t.Fatalf("刷盘失败: %v", err)
	}

	// 1. Transfer-Encoding: chunked 空 body（ContentLength = -1 且读到 io.EOF）应按当前保留期执行清理并返回准确文案。
	chunkedReq := httptest.NewRequest(http.MethodPost, env.cfg.AdminPath+"/api/analytics/cleanup", io.NopCloser(strings.NewReader("")))
	chunkedReq.ContentLength = -1
	chunkedReq.TransferEncoding = []string{"chunked"}
	chunkedReq.AddCookie(cookie)
	chunkedReq.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	chunkedRec := httptest.NewRecorder()
	env.handler.ServeHTTP(chunkedRec, chunkedReq)
	if chunkedRec.Code != http.StatusOK {
		t.Fatalf("chunked 空请求体清理预期 200，实际 %d %s", chunkedRec.Code, chunkedRec.Body.String())
	}
	var chunkedResp struct {
		RetentionDays int    `json:"retention_days"`
		DeletedEvents int64  `json:"deleted_events"`
		Message       string `json:"message"`
	}
	if err := json.Unmarshal(chunkedRec.Body.Bytes(), &chunkedResp); err != nil {
		t.Fatalf("解析 chunked 清理响应失败: %v", err)
	}
	if chunkedResp.RetentionDays != 14 || chunkedResp.DeletedEvents != 1 || chunkedResp.Message != "已按当前保留期 14 天执行清理，本次清理过期爬虫明细 1 条" {
		t.Fatalf("chunked 空请求体清理响应异常: %+v", chunkedResp)
	}

	// 2. 空对象 {} 同样按当前保留期执行清理。
	emptyObjReq := httptest.NewRequest(http.MethodPost, env.cfg.AdminPath+"/api/analytics/cleanup", bytes.NewBufferString(`{}`))
	emptyObjReq.AddCookie(cookie)
	emptyObjReq.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	emptyObjRec := httptest.NewRecorder()
	env.handler.ServeHTTP(emptyObjRec, emptyObjReq)
	if emptyObjRec.Code != http.StatusOK {
		t.Fatalf("空 JSON 对象清理预期 200，实际 %d %s", emptyObjRec.Code, emptyObjRec.Body.String())
	}
	var emptyObjResp struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(emptyObjRec.Body.Bytes(), &emptyObjResp); err != nil {
		t.Fatalf("解析空对象清理响应失败: %v", err)
	}
	if emptyObjResp.Message != "已按当前保留期 14 天执行清理，本次清理过期爬虫明细 0 条" {
		t.Fatalf("未传 retention_days 时响应文案异常: %q", emptyObjResp.Message)
	}

	// 3. 非法 JSON 仍必须返回 400。
	badJSONReq := httptest.NewRequest(http.MethodPost, env.cfg.AdminPath+"/api/analytics/cleanup", bytes.NewBufferString(`{bad`))
	badJSONReq.ContentLength = -1
	badJSONReq.AddCookie(cookie)
	badJSONReq.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	badJSONRec := httptest.NewRecorder()
	env.handler.ServeHTTP(badJSONRec, badJSONReq)
	if badJSONRec.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 预期 400，实际 %d %s", badJSONRec.Code, badJSONRec.Body.String())
	}
}
