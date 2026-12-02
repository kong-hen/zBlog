package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zblog/internal/ai"
	"zblog/internal/domain"
	"zblog/internal/markdown"
	"zblog/internal/renderer"
	"zblog/internal/storage/sqlite"
)

func TestExecuteRefreshSEO_AllOnlyEmptyRetryAndFailureIsolation(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "zblog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	oldTag, err := st.UpsertTagByName(ctx, "旧孤立标签", "old-unused")
	if err != nil {
		t.Fatal(err)
	}
	keepTag, err := st.UpsertTagByName(ctx, "Go", "go")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	p1 := &domain.Post{
		Slug:           "keep-this-slug-1",
		Title:          "Go 并发实战",
		ContentMD:      "## Goroutine 调度\n深入讲解 GMP 模型与通道协作。",
		ContentHTML:    "<h2>Goroutine 调度</h2><p>深入讲解 GMP 模型与通道协作。</p>",
		SEOTitle:       "已有标题",
		SEODescription: "已有描述",
		Status:         domain.StatusPublished,
		PublishedAt:    &now,
	}
	p2 := &domain.Post{
		Slug:        "keep-this-slug-2",
		Title:       "SQLite WAL 调优",
		ContentMD:   "## WAL 模式\n提升并发读性能与持久化安全。",
		ContentHTML: "<h2>WAL 模式</h2><p>提升并发读性能与持久化安全。</p>",
		Status:      domain.StatusDraft,
	}
	if err := st.CreatePost(ctx, p1, []int64{oldTag.ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePost(ctx, p2, []int64{keepTag.ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSettings(ctx, map[string]string{domain.SettingLastTemplateVersion: "tpl-v1"}); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		// 模拟首篇第 1 次请求偶发 502，验证重试恢复。
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"slug":"ai-should-not-overwrite","seo_title":"AI生成标题","description":"AI生成的自然流畅SEO描述语，覆盖核心主题与读者收益。","keywords":"go,SQLite WAL,并发编程,性能调优,静态博客"}`,
				},
			}},
		})
	}))
	defer srv.Close()

	aiClient := ai.New(ai.Options{HTTPClient: srv.Client()})
	aiCfg := domain.AISuggestionConfig{BaseURL: srv.URL, Model: "test-model"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. 验证 --only-empty --published-only 仅跳过已有完整 SEO 的已发布文章，且不处理草稿。
	resOnlyEmpty, err := executeRefreshSEO(ctx, st, aiClient, aiCfg, refreshSEOOptions{
		PublishedOnly:  true,
		OnlyEmpty:      true,
		PerPostTimeout: 5 * time.Second,
	}, logger)
	if err != nil {
		t.Fatalf("only-empty 执行失败: %v", err)
	}
	if resOnlyEmpty.Scanned != 1 || resOnlyEmpty.Skipped != 1 || resOnlyEmpty.Updated != 0 {
		t.Fatalf("only-empty 统计异常: %+v", resOnlyEmpty)
	}

	// 2. 全量刷新（含已发布与草稿，覆盖已有 SEO，清理孤立旧标签，清空模板版本标记，锁定原 slug）。
	resAll, err := executeRefreshSEO(ctx, st, aiClient, aiCfg, refreshSEOOptions{
		CleanUnusedTags: true,
		PerPostTimeout:  5 * time.Second,
	}, logger)
	if err != nil {
		t.Fatalf("全量 refresh-seo 失败: %v", err)
	}
	if resAll.Scanned != 2 || resAll.Updated != 2 || resAll.Failed != 0 || resAll.CleanedTags != 1 {
		t.Fatalf("全量统计异常: %+v", resAll)
	}

	got1, err := st.GetPostByID(ctx, p1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.Slug != "keep-this-slug-1" {
		t.Fatalf("绝对禁止修改文章原 slug，实际: %q", got1.Slug)
	}
	if got1.SEOTitle != "AI生成标题" || got1.SEODescription == "已有描述" || len(got1.Tags) != 5 {
		t.Fatalf("p1 SEO 或标签未正确更新: %+v", got1)
	}

	got2, err := st.GetPostByID(ctx, p2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.Slug != "keep-this-slug-2" || got2.SEOTitle != "AI生成标题" {
		t.Fatalf("草稿 p2 未正确更新 SEO 或误改 slug: %+v", got2)
	}

	tplVer, err := st.GetSetting(ctx, domain.SettingLastTemplateVersion)
	if err != nil || tplVer != "" {
		t.Fatalf("应清空模板版本标记以触发全量静态重建，实际=%q err=%v", tplVer, err)
	}

	// 3. 验证单篇持续失败不阻断其它文章且返回失败统计。
	var failCalls atomic.Int32
	partialFailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := failCalls.Add(1)
		if c <= 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"seo_title":"恢复标题","description":"恢复描述","keywords":"Go"}`,
				},
			}},
		})
	}))
	defer partialFailSrv.Close()

	aiFailClient := ai.New(ai.Options{HTTPClient: partialFailSrv.Client()})
	resPartial, partialErr := executeRefreshSEO(ctx, st, aiFailClient, domain.AISuggestionConfig{BaseURL: partialFailSrv.URL, Model: "m"}, refreshSEOOptions{
		PerPostTimeout: 5 * time.Second,
	}, logger)
	if partialErr == nil || resPartial.Failed != 1 || resPartial.Updated != 1 {
		t.Fatalf("期望 1 篇失败 1 篇成功且返回错误，实际 res=%+v err=%v", resPartial, partialErr)
	}
}

func TestExecuteRefreshSEO_SummaryFillAndOverwrite(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "zblog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	now := time.Now().UTC()
	pWithSummary := &domain.Post{
		Slug:        "with-summary",
		Title:       "已有摘要的文章",
		Summary:     "原有手工摘要内容",
		ContentMD:   "正文内容 1",
		ContentHTML: "<p>正文内容 1</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &now,
	}
	pEmptySummary := &domain.Post{
		Slug:        "empty-summary",
		Title:       "无摘要的文章",
		Summary:     "",
		ContentMD:   "正文内容 2",
		ContentHTML: "<p>正文内容 2</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &now,
	}
	if err := st.CreatePost(ctx, pWithSummary, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePost(ctx, pEmptySummary, nil); err != nil {
		t.Fatal(err)
	}

	var returnEmptySummary atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sum := "AI生成的GEO核心结论摘要"
		if returnEmptySummary.Load() {
			sum = ""
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"seo_title":"新SEO标题","description":"新SEO描述内容","keywords":"Go","summary":"` + sum + `"}`,
				},
			}},
		})
	}))
	defer srv.Close()

	aiClient := ai.New(ai.Options{HTTPClient: srv.Client()})
	aiCfg := domain.AISuggestionConfig{BaseURL: srv.URL, Model: "test-model"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. 默认 OverwriteSummary=false：仅补齐空摘要，保留已有非空摘要。
	res1, err := executeRefreshSEO(ctx, st, aiClient, aiCfg, refreshSEOOptions{
		PerPostTimeout: 5 * time.Second,
	}, logger)
	if err != nil || res1.Updated != 2 {
		t.Fatalf("默认摘要补齐执行异常: res=%+v err=%v", res1, err)
	}
	got1, err := st.GetPostByID(ctx, pWithSummary.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.Summary != "原有手工摘要内容" {
		t.Fatalf("未开启 OverwriteSummary 时不应覆盖已有摘要，实际: %q", got1.Summary)
	}
	got2, err := st.GetPostByID(ctx, pEmptySummary.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.Summary != "AI生成的GEO核心结论摘要" {
		t.Fatalf("空摘要文章应自动补齐 AI 摘要，实际: %q", got2.Summary)
	}

	// 2. 开启 OverwriteSummary=true 且 AI 返回空摘要：不清空既有摘要。
	returnEmptySummary.Store(true)
	if _, err := executeRefreshSEO(ctx, st, aiClient, aiCfg, refreshSEOOptions{
		OverwriteSummary: true,
		PerPostTimeout:   5 * time.Second,
	}, logger); err != nil {
		t.Fatalf("空摘要返回测试执行失败: %v", err)
	}
	got1AfterEmpty, err := st.GetPostByID(ctx, pWithSummary.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1AfterEmpty.Summary != "原有手工摘要内容" {
		t.Fatalf("AI 返回空摘要时不应覆盖原有摘要，实际: %q", got1AfterEmpty.Summary)
	}

	// 3. 开启 OverwriteSummary=true 且 AI 返回非空摘要：覆盖已有摘要。
	returnEmptySummary.Store(false)
	res3, err := executeRefreshSEO(ctx, st, aiClient, aiCfg, refreshSEOOptions{
		OverwriteSummary: true,
		PerPostTimeout:   5 * time.Second,
	}, logger)
	if err != nil || res3.Updated != 2 {
		t.Fatalf("开启 OverwriteSummary 执行异常: res=%+v err=%v", res3, err)
	}
	got1Overwritten, err := st.GetPostByID(ctx, pWithSummary.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1Overwritten.Summary != "AI生成的GEO核心结论摘要" {
		t.Fatalf("开启 OverwriteSummary 后应覆盖已有摘要，实际: %q", got1Overwritten.Summary)
	}

	// 4. 空白 AI 推荐标签不得清空既有文章标签。
	tagKeep, err := st.UpsertTagByName(ctx, "保留标签", "keep-tag")
	if err != nil {
		t.Fatal(err)
	}
	resolvedIDs, err := resolveRefreshTagIDs(ctx, st, []domain.Tag{*tagKeep}, []string{" ", "\t"})
	if err != nil {
		t.Fatal(err)
	}
	if len(resolvedIDs) != 1 || resolvedIDs[0] != tagKeep.ID {
		t.Fatalf("空白 AI 推荐标签应保留原有标签，实际: %v", resolvedIDs)
	}

	// 5. 第 1 篇更新成功后、第 2 篇中途取消时不得静默返回 nil，且仍应使用独立上下文清理模板版本标记。
	_ = st.SetSettings(ctx, map[string]string{domain.SettingLastTemplateVersion: "tpl-v1"})
	canceledCtx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	cancelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) >= 2 {
			cancel()
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"seo_title":"新标题","seo_description":"新描述","summary":"新摘要","tags":["Go"]}`,
				},
			}},
		})
	}))
	defer cancelSrv.Close()
	_, cancelErr := executeRefreshSEO(canceledCtx, st, ai.New(ai.Options{HTTPClient: cancelSrv.Client()}), domain.AISuggestionConfig{
		BaseURL: cancelSrv.URL,
		Model:   "test-model",
	}, refreshSEOOptions{PerPostTimeout: 5 * time.Second}, logger)
	if cancelErr == nil {
		t.Fatal("上下文中断退出时 executeRefreshSEO 必须返回非 nil 错误")
	}
	verAfterCancel, _ := st.GetSetting(context.Background(), domain.SettingLastTemplateVersion)
	if verAfterCancel != "" {
		t.Fatalf("中断收尾仍应使用独立上下文清空模板版本标记，实际: %q", verAfterCancel)
	}
}

func TestExecuteRefreshSEO_AppendFAQAndIdempotency(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "zblog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	now := time.Now().UTC()
	longBody := "## 部署指南\n\n" +
		"本文详细记录 Go 与 SQLite 静态博客的生产环境构建、反向代理配置、缓存策略、TLS 证书自动续期与双缓冲增量构建机制，包含完整的参数校验、容器权限控制、WAL 日志检查点与常见问题排查说明，适合个人站点与技术文档长期稳定维护使用。"
	shortBody := "简短上线通知，欢迎大家访问。"
	existingFAQBody := "## 正文介绍\n\n这里是一篇已经手写了常见问题章节的文章，长度也足够超过阈值，用来验证重复运行不会再次追加。\n\n## 常见问题\n\n### 已有问题？\n\n已有答案内容。"

	pLong := &domain.Post{
		Slug:        "long-geo-post",
		Title:       "Go 静态博客生产部署",
		ContentMD:   longBody,
		ContentHTML: "<h2>部署指南</h2><p>旧HTML</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &now,
	}
	pShort := &domain.Post{
		Slug:        "short-note",
		Title:       "简短公告",
		ContentMD:   shortBody,
		ContentHTML: "<p>" + shortBody + "</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &now,
	}
	pExisting := &domain.Post{
		Slug:        "already-has-faq",
		Title:       "已有FAQ的文章",
		ContentMD:   existingFAQBody,
		ContentHTML: "<p>已有HTML</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &now,
	}
	for _, p := range []*domain.Post{pLong, pShort, pExisting} {
		if err := st.CreatePost(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"seo_title":"新SEO标题","description":"新SEO描述内容","keywords":"Go,SQLite","summary":"基于 Go 与 SQLite 构建的纯静态博客支持原子发布。","faqs":[{"question":"如何保证发布不断流？","answer":"采用双缓冲构建目录与原子软链切换保证零停机。"},{"question":"支持增量更新吗？","answer":"单篇正文改动走 L1 Patch，全局结构变更走 L2 全量重建。"}]}`,
				},
			}},
		})
	}))
	defer srv.Close()

	aiClient := ai.New(ai.Options{HTTPClient: srv.Client()})
	aiCfg := domain.AISuggestionConfig{BaseURL: srv.URL, Model: "test-model"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mdRenderer := markdown.New(markdown.Options{})

	opts := refreshSEOOptions{
		PublishedOnly:    true,
		OverwriteSummary: true,
		AppendFAQ:        true,
		MinFAQRunes:      120,
		MarkdownRenderer: mdRenderer,
		PerPostTimeout:   5 * time.Second,
	}

	res1, err := executeRefreshSEO(ctx, st, aiClient, aiCfg, opts, logger)
	if err != nil {
		t.Fatalf("首次 AppendFAQ 执行失败: %v", err)
	}
	if res1.Scanned != 3 || res1.Updated != 3 || res1.FAQAppended != 1 {
		t.Fatalf("首次执行统计异常: %+v", res1)
	}

	gotLong, err := st.GetPostByID(ctx, pLong.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !renderer.HasFAQSection(gotLong.ContentMD) {
		t.Fatalf("长文章应已追加常见问题章节:\n%s", gotLong.ContentMD)
	}
	if gotLong.Summary == "" || gotLong.WordCount <= 0 || len(gotLong.TOC) < 3 {
		t.Fatalf("长文章摘要与重渲染元数据异常: summary=%q words=%d toc=%d", gotLong.Summary, gotLong.WordCount, len(gotLong.TOC))
	}
	if gotLong.ContentHTML == "<h2>部署指南</h2><p>旧HTML</p>" {
		t.Fatal("长文章 ContentHTML 应随追加 FAQ 同步重渲染")
	}

	gotShort, err := st.GetPostByID(ctx, pShort.ID)
	if err != nil {
		t.Fatal(err)
	}
	if renderer.HasFAQSection(gotShort.ContentMD) {
		t.Fatalf("过短文章不应追加 FAQ:\n%s", gotShort.ContentMD)
	}
	if gotShort.Summary == "" {
		t.Fatal("过短文章仍应补全 GEO 摘要")
	}

	gotExisting, err := st.GetPostByID(ctx, pExisting.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotExisting.ContentMD != existingFAQBody {
		t.Fatalf("已有常见问题章节的文章正文不应被修改:\n%s", gotExisting.ContentMD)
	}

	// 幂等性验证：再次执行不应重复追加 FAQ。
	res2, err := executeRefreshSEO(ctx, st, aiClient, aiCfg, opts, logger)
	if err != nil {
		t.Fatalf("第二次 AppendFAQ 执行失败: %v", err)
	}
	if res2.FAQAppended != 0 {
		t.Fatalf("重复执行应保持幂等不重复追加，实际 FAQAppended=%d", res2.FAQAppended)
	}
}

func TestExecuteRefreshSEO_AppendFAQValidationAndSanitization(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "zblog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	now := time.Now().UTC()
	// 1. 仅在 4 反引号围栏和缩进代码块中出现 `## 常见问题`，不属于真实 FAQ 章节，应允许追加。
	fencedFakeBody := "## 部署示例\n\n" +
		"````markdown\n```text\n```\n## 常见问题\n\n### 示例假问题\n````\n\n" +
		"    ## FAQ\n\n" +
		"这是一篇详细介绍纯静态博客构建流水线、反向代理缓存头设置、TLS 证书自动续期、增量构建锁控制以及内容迁移实践的完整教程，正文字符数超过一百二十字以满足自动补充问答门槛。"
	// 2. 正文已有内联粗体常见问题标题，应识别为已有 FAQ 并跳过追加。
	boldFAQBody := "## 正文概述\n\n这是一篇已经包含内联粗体常见问题标题的文章，长度超过一百二十字用于验证不会重复追加。\n\n## **常见问题**\n\n### 已有问题？\n\n已有答案。"
	// 3. 正文已有包含「常见问答」子串的标题，同样应识别并跳过追加。
	subFAQBody := "## 正文概述\n\n这是一篇已经包含常见问答子串标题的文章，长度超过一百二十字用于验证不会重复追加。\n\n## 部署常见问答汇总\n\n### 如何回滚？\n\n切回旧软链目录即可。"

	pFenced := &domain.Post{
		Slug:        "fenced-fake-faq",
		Title:       "围栏示例文章",
		ContentMD:   fencedFakeBody,
		ContentHTML: "<p>旧HTML</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &now,
	}
	pBold := &domain.Post{
		Slug:        "bold-faq-heading",
		Title:       "粗体 FAQ 标题文章",
		ContentMD:   boldFAQBody,
		ContentHTML: "<p>旧HTML</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &now,
	}
	pSub := &domain.Post{
		Slug:        "substring-faq-heading",
		Title:       "常见问答子串标题文章",
		ContentMD:   subFAQBody,
		ContentHTML: "<p>旧HTML</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &now,
	}
	for _, p := range []*domain.Post{pFenced, pBold, pSub} {
		if err := st.CreatePost(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
	}

	var aiCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		aiCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"seo_title":"新标题","description":"新描述","keywords":"Go","summary":"摘要内容","faqs":[{"question":"### 如何\r\n  部署到 Linux？\n支持 Docker 吗？","answer":"直接运行单二进制或容器镜像即可。"},{"question":"# ## C# 与 Go\n如何互通？","answer":"通过 HTTP 或 gRPC 接口通信。"},{"question":"###   \n\t","answer":"仅井号的非法问题应被跳过。"}]}`,
				},
			}},
		})
	}))
	defer srv.Close()

	aiClient := ai.New(ai.Options{HTTPClient: srv.Client()})
	aiCfg := domain.AISuggestionConfig{BaseURL: srv.URL, Model: "test-model"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// A. AppendFAQ=true 且 MarkdownRenderer=nil 必须直接返回明确校验错误，避免 MD 更新而 HTML 失步。
	_, valErr := executeRefreshSEO(ctx, st, aiClient, aiCfg, refreshSEOOptions{
		PublishedOnly:    true,
		AppendFAQ:        true,
		MinFAQRunes:      120,
		MarkdownRenderer: nil,
		PerPostTimeout:   5 * time.Second,
	}, logger)
	if !errors.Is(valErr, domain.ErrValidation) {
		t.Fatalf("AppendFAQ=true 且缺少 MarkdownRenderer 时应返回 ErrValidation，实际: %v", valErr)
	}
	if aiCalls.Load() != 0 {
		t.Fatalf("前置校验失败后不应发起 AI 请求，实际调用次数=%d", aiCalls.Load())
	}

	// B. 配置 MarkdownRenderer 后执行，验证围栏伪标题文章正常追加且问题清洗正确，粗体/常见问答子串文章不被重复追加。
	res, err := executeRefreshSEO(ctx, st, aiClient, aiCfg, refreshSEOOptions{
		PublishedOnly:    true,
		AppendFAQ:        true,
		MinFAQRunes:      120,
		MarkdownRenderer: markdown.New(markdown.Options{}),
		PerPostTimeout:   5 * time.Second,
	}, logger)
	if err != nil {
		t.Fatalf("配置渲染器后执行失败: %v", err)
	}
	if res.FAQAppended != 1 {
		t.Fatalf("期望仅围栏伪标题文章追加 FAQ（FAQAppended=1），实际 %+v", res)
	}

	gotFenced, err := st.GetPostByID(ctx, pFenced.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotFenced.ContentMD, "\n### 如何 部署到 Linux？ 支持 Docker 吗？\n\n") {
		t.Fatalf("问题中的换行符与前导 # 未正确清洗:\n%s", gotFenced.ContentMD)
	}
	if !strings.Contains(gotFenced.ContentMD, "\n### C# 与 Go 如何互通？\n\n") {
		t.Fatalf("剥离前导 # 时不应误伤 C# 等正文中井号:\n%s", gotFenced.ContentMD)
	}
	if strings.Contains(gotFenced.ContentMD, "仅井号的非法问题应被跳过") {
		t.Fatalf("清洗后为空的问题应跳过追加:\n%s", gotFenced.ContentMD)
	}
	if gotFenced.ContentHTML == "<p>旧HTML</p>" || !strings.Contains(gotFenced.ContentHTML, "常见问题") {
		t.Fatalf("追加 FAQ 后 ContentHTML 应同步重渲染:\n%s", gotFenced.ContentHTML)
	}

	gotBold, err := st.GetPostByID(ctx, pBold.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotBold.ContentMD != boldFAQBody {
		t.Fatalf("已有内联粗体常见问题标题的文章不应重复追加:\n%s", gotBold.ContentMD)
	}

	gotSub, err := st.GetPostByID(ctx, pSub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotSub.ContentMD != subFAQBody {
		t.Fatalf("已有常见问答子串标题的文章不应重复追加:\n%s", gotSub.ContentMD)
	}
}
