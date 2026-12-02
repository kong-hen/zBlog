package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zblog/internal/domain"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "zblog.db")
	st, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("打开测试 SQLite Store 失败: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return st
}

// mustRedirectMap 基于 ListRedirects 构造路径跳转映射，供测试断言重定向状态。
func mustRedirectMap(t *testing.T, ctx context.Context, st *Store) map[string]string {
	t.Helper()
	rules, err := st.ListRedirects(ctx)
	if err != nil {
		t.Fatalf("读取重定向列表失败: %v", err)
	}
	out := make(map[string]string, len(rules))
	for _, r := range rules {
		out[r.FromPath] = r.ToPath
	}
	return out
}

// mustUpsertRedirect 直接在事务中调用内部 upsertRedirectTx，既验证扁平化/防环路与 308 逻辑，又不保留无生产调用的导出接口。
func mustUpsertRedirect(t *testing.T, ctx context.Context, st *Store, fromPath, toPath string, statusCode int) {
	t.Helper()
	tx, err := st.writeDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("开启重定向测试事务失败: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := upsertRedirectTx(ctx, tx, fromPath, toPath, statusCode); err != nil {
		t.Fatalf("写入测试重定向失败: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("提交测试重定向事务失败: %v", err)
	}
}

func TestSchemaComplianceAndIdempotentMigration(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "zblog.db")

	st1, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("首次初始化失败: %v", err)
	}
	// 验证 002 迁移已自动建好 comments 与 notification_channels 表及其索引。
	for _, tbl := range []string{"comments", "notification_channels"} {
		var cnt int
		if err := st1.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name=?", tbl).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		if cnt != 1 {
			t.Fatalf("期望迁移后存在表 %q，实际 count=%d", tbl, cnt)
		}
	}
	for _, idx := range []string{"idx_comments_target_status", "idx_comments_root", "idx_comments_status_created", "idx_comments_parent", "idx_notify_enabled_type"} {
		var cnt int
		if err := st1.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		if cnt != 1 {
			t.Fatalf("期望迁移后存在索引 %q，实际 count=%d", idx, cnt)
		}
	}
	var redundantIdxCnt int
	if err := st1.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM sqlite_master WHERE type='index' AND name='idx_comments_user'").Scan(&redundantIdxCnt); err != nil {
		t.Fatal(err)
	}
	if redundantIdxCnt != 0 {
		t.Fatalf("期望冗余索引 idx_comments_user 已在迁移中删除，实际 count=%d", redundantIdxCnt)
	}
	var migCount int
	if err := st1.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM schema_migrations").Scan(&migCount); err != nil {
		t.Fatal(err)
	}
	if migCount < 2 {
		t.Fatalf("期望至少应用 2 个版本迁移脚本，实际 %d", migCount)
	}

	// 验证 posts 表不存在废弃字段 seo_keywords。
	rows, err := st1.readDB.QueryContext(ctx, "PRAGMA table_info(posts)")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		if name == "seo_keywords" {
			t.Fatalf("架构红线违背：posts 表不得包含已废弃的 seo_keywords 字段")
		}
	}
	_ = rows.Close()

	// 验证 WAL 模式已启用。
	var journalMode string
	if err := st1.readDB.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if journalMode != "wal" {
		t.Fatalf("期望 WAL 模式，实际: %q", journalMode)
	}
	if err := st1.Ping(ctx); err != nil {
		t.Fatalf("Ping 失败: %v", err)
	}
	if err := st1.Checkpoint(ctx); err != nil {
		t.Fatalf("Checkpoint 失败: %v", err)
	}
	if err := st1.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}

	// 再次打开验证迁移幂等。
	st2, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("二次打开幂等迁移失败: %v", err)
	}
	defer func() { _ = st2.Close() }()
}

func TestPostSlugRedirectFlatteningAndCyclePrevention(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	post := &domain.Post{
		Slug:        "slug-a",
		Title:       "测试重定向文章",
		ContentMD:   "正文内容",
		ContentHTML: "<p>正文内容</p>",
		Status:      domain.StatusPublished,
	}
	if err := st.CreatePost(ctx, post, nil); err != nil {
		t.Fatalf("创建文章失败: %v", err)
	}

	// A -> B
	post.Slug = "slug-b"
	oldSnap, err := st.UpdatePost(ctx, post, nil)
	if err != nil {
		t.Fatalf("改名 A->B 失败: %v", err)
	}
	if oldSnap.Slug != "slug-a" {
		t.Fatalf("期望返回旧快照 slug-a，实际 %q", oldSnap.Slug)
	}

	// B -> C：必须将 A->B 自动扁平化为 A->C，同时写入 B->C。
	post.Slug = "slug-c"
	if _, err := st.UpdatePost(ctx, post, nil); err != nil {
		t.Fatalf("改名 B->C 失败: %v", err)
	}
	rmap := mustRedirectMap(t, ctx, st)
	if rmap["/posts/slug-a.html"] != "/posts/slug-c.html" || rmap["/posts/slug-b.html"] != "/posts/slug-c.html" {
		t.Fatalf("期望链式扁平化 A->C, B->C，实际映射: %+v", rmap)
	}
	if _, exists := rmap["/posts/slug-c.html"]; exists {
		t.Fatalf("当前生效路径 slug-c 不应存在于 redirects.from_path: %+v", rmap)
	}

	// C -> A（回退到曾用 Slug）：必须删除 /posts/slug-a.html 源跳转防环路，且将 B->A、C->A。
	post.Slug = "slug-a"
	if _, err := st.UpdatePost(ctx, post, nil); err != nil {
		t.Fatalf("改名 C->A 失败: %v", err)
	}
	rmap = mustRedirectMap(t, ctx, st)
	if _, exists := rmap["/posts/slug-a.html"]; exists {
		t.Fatalf("防环路失败：/posts/slug-a.html 不得指向自身或其他路径: %+v", rmap)
	}
	if rmap["/posts/slug-b.html"] != "/posts/slug-a.html" || rmap["/posts/slug-c.html"] != "/posts/slug-a.html" {
		t.Fatalf("回退至 A 后扁平化结果异常: %+v", rmap)
	}

	// 删除文章后应同步清理指向该文章的陈旧重定向，避免 301 -> 404。
	if _, err := st.DeletePost(ctx, post.ID); err != nil {
		t.Fatalf("删除文章失败: %v", err)
	}
	rmap = mustRedirectMap(t, ctx, st)
	if len(rmap) != 0 {
		t.Fatalf("删除文章后指向它的重定向应被清空，实际残留: %+v", rmap)
	}
}

func TestFlushPostCountsPreservesContentUpdatedAt(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	fixedTime := time.Date(2026, 1, 15, 8, 30, 0, 0, time.UTC)
	post := &domain.Post{
		Slug:             "counts-test",
		Title:            "计数解耦测试",
		ContentMD:        "正文",
		ContentHTML:      "<p>正文</p>",
		Status:           domain.StatusPublished,
		PublishedAt:      &fixedTime,
		ContentUpdatedAt: fixedTime,
		CreatedAt:        fixedTime,
		UpdatedAt:        fixedTime,
	}
	if err := st.CreatePost(ctx, post, nil); err != nil {
		t.Fatal(err)
	}

	if err := st.FlushPostCounts(ctx, []domain.PostCounts{
		{PostID: post.ID, Views: 42, Likes: 7},
	}); err != nil {
		t.Fatalf("FlushPostCounts 失败: %v", err)
	}

	got, err := st.GetPostByID(ctx, post.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Views != 42 || got.Likes != 7 {
		t.Fatalf("计数累加异常: views=%d likes=%d", got.Views, got.Likes)
	}
	if !got.ContentUpdatedAt.Equal(fixedTime) || !got.UpdatedAt.Equal(fixedTime) {
		t.Fatalf("红线违背：FlushPostCounts 修改了时间戳! content_updated_at=%v updated_at=%v", got.ContentUpdatedAt, got.UpdatedAt)
	}

	// 仅切换置顶标记不应修改 content_updated_at。
	got.IsPinned = true
	if _, err := st.UpdatePost(ctx, got, nil); err != nil {
		t.Fatal(err)
	}
	afterPin, err := st.GetPostByID(ctx, post.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !afterPin.ContentUpdatedAt.Equal(fixedTime) {
		t.Fatalf("仅切换置顶不应改变 content_updated_at，实际=%v", afterPin.ContentUpdatedAt)
	}
	if afterPin.Views != 42 || afterPin.Likes != 7 {
		t.Fatalf("后台更新文章不得覆盖清零 views/likes，实际 views=%d likes=%d", afterPin.Views, afterPin.Likes)
	}

	// 修改正文必须更新 content_updated_at。
	afterPin.ContentMD = "修改后的正文"
	if _, err := st.UpdatePost(ctx, afterPin, nil); err != nil {
		t.Fatal(err)
	}
	afterEdit, err := st.GetPostByID(ctx, post.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !afterEdit.ContentUpdatedAt.After(fixedTime) {
		t.Fatalf("实质编辑正文应推进 content_updated_at，old=%v new=%v", fixedTime, afterEdit.ContentUpdatedAt)
	}
}

func TestUpdatePostFlags_OnlyUpdatesFlagsAndPreservesContentTimestamp(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	cat := &domain.Category{Name: "Python", Slug: "python", SortOrder: 1}
	if err := st.CreateCategory(ctx, cat); err != nil {
		t.Fatal(err)
	}
	tag, err := st.UpsertTagByName(ctx, "SDK", "sdk")
	if err != nil {
		t.Fatal(err)
	}

	fixedTime := time.Date(2025, 3, 10, 8, 30, 0, 0, time.UTC)
	post := &domain.Post{
		Slug:             "lanzou-python-sdk",
		Title:            "蓝奏云 python sdk库",
		ContentMD:        "```python\nimport requests\nprint('SELECT * FROM users')\n```",
		ContentHTML:      "<pre><code>...</code></pre>",
		Summary:          "摘要保持不变",
		CardMode:         domain.CardModeDefault,
		CategoryID:       &cat.ID,
		Status:           domain.StatusPublished,
		PublishedAt:      &fixedTime,
		ContentUpdatedAt: fixedTime,
		SEOTitle:         "SEO Title",
		SEODescription:   "SEO Desc",
	}
	if err := st.CreatePost(ctx, post, []int64{tag.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.writeDB.ExecContext(ctx, "UPDATE posts SET content_updated_at = ?, updated_at = ?, views = 18, likes = 5 WHERE id = ?", formatTime(fixedTime), formatTime(fixedTime), post.ID); err != nil {
		t.Fatal(err)
	}

	ptrBool := func(b bool) *bool { return &b }
	oldSnap, updated, err := st.UpdatePostFlags(ctx, post.ID, ptrBool(true), ptrBool(false), ptrBool(true))
	if err != nil {
		t.Fatalf("UpdatePostFlags 失败: %v", err)
	}
	if oldSnap.IsPinned || oldSnap.IsCarousel || oldSnap.IsFeatured {
		t.Fatalf("旧快照推荐位应均为 false，实际 %+v", oldSnap)
	}
	if !updated.IsPinned || updated.IsCarousel || !updated.IsFeatured {
		t.Fatalf("新快照推荐位未按预期更新: pinned=%v carousel=%v featured=%v", updated.IsPinned, updated.IsCarousel, updated.IsFeatured)
	}
	if updated.ContentMD != post.ContentMD || updated.Title != post.Title || updated.Slug != post.Slug {
		t.Fatalf("UpdatePostFlags 不应改动正文/标题/Slug")
	}
	if updated.Category == nil || updated.Category.ID != cat.ID || len(updated.Tags) != 1 || updated.Tags[0].ID != tag.ID {
		t.Fatalf("UpdatePostFlags 应保留并水合分类与标签，实际 cat=%+v tags=%+v", updated.Category, updated.Tags)
	}
	if !updated.ContentUpdatedAt.Equal(fixedTime) {
		t.Fatalf("UpdatePostFlags 不应修改 content_updated_at，old=%v new=%v", fixedTime, updated.ContentUpdatedAt)
	}
	if !updated.UpdatedAt.After(fixedTime) {
		t.Fatalf("UpdatePostFlags 应推进 updated_at，old=%v new=%v", fixedTime, updated.UpdatedAt)
	}
	if updated.Views != 18 || updated.Likes != 5 {
		t.Fatalf("UpdatePostFlags 不得覆盖计数，views=%d likes=%d", updated.Views, updated.Likes)
	}
}

func TestPostsQueriesTaxonomiesAdjacentRelated(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	catGo := &domain.Category{Name: "Go 工程", Slug: "go", SortOrder: 1}
	catOps := &domain.Category{Name: "运维", Slug: "ops", SortOrder: 2}
	if err := st.CreateCategory(ctx, catGo); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateCategory(ctx, catOps); err != nil {
		t.Fatal(err)
	}

	tagGo, err := st.UpsertTagByName(ctx, "Go", "go")
	if err != nil {
		t.Fatal(err)
	}
	tagSQLite, err := st.UpsertTagByName(ctx, "SQLite", "sqlite")
	if err != nil {
		t.Fatal(err)
	}
	tagUnused, err := st.UpsertTagByName(ctx, "孤立标签", "unused")
	if err != nil {
		t.Fatal(err)
	}

	t1 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)

	p1 := &domain.Post{
		Slug:        "post-1",
		Title:       "第一篇",
		CategoryID:  &catGo.ID,
		Status:      domain.StatusPublished,
		IsPinned:    true,
		IsCarousel:  true,
		IsFeatured:  true,
		CoverImages: []domain.CoverImage{{URL: "/uploads/2026/11/a.webp", Width: 1200, Height: 800}},
		PublishedAt: &t1,
		Views:       100,
	}
	p2 := &domain.Post{
		Slug:        "post-2",
		Title:       "第二篇（无封面却标轮播应被过滤）",
		CategoryID:  &catGo.ID,
		Status:      domain.StatusPublished,
		IsCarousel:  true,
		IsFeatured:  true,
		PublishedAt: &t2,
		Views:       300,
	}
	p3 := &domain.Post{
		Slug:        "post-3",
		Title:       "第三篇",
		CategoryID:  &catOps.ID,
		Status:      domain.StatusPublished,
		PublishedAt: &t3,
		Views:       50,
	}
	pDraft := &domain.Post{
		Slug:       "draft-1",
		Title:      "草稿不应计入标签统计",
		CategoryID: &catGo.ID,
		Status:     domain.StatusDraft,
	}

	if err := st.CreatePost(ctx, p1, []int64{tagGo.ID, tagSQLite.ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePost(ctx, p2, []int64{tagGo.ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePost(ctx, p3, []int64{tagSQLite.ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePost(ctx, pDraft, []int64{tagGo.ID}); err != nil {
		t.Fatal(err)
	}

	// 置顶排序检查：p1 虽发布最早，但置顶应排第一。
	allPub, err := st.ListAllPublishedPosts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(allPub) != 3 || allPub[0].ID != p1.ID || allPub[1].ID != p3.ID || allPub[2].ID != p2.ID {
		t.Fatalf("已发布列表排序异常: %+v", allPub)
	}
	if allPub[0].Category == nil || allPub[0].Category.Slug != "go" || len(allPub[0].Tags) != 2 {
		t.Fatalf("批量水合分类或标签失败: %+v", allPub[0])
	}

	// 热门按 views DESC。
	hot, err := st.ListHotPosts(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(hot) != 2 || hot[0].ID != p2.ID || hot[1].ID != p1.ID {
		t.Fatalf("热门排序异常: %+v", hot)
	}

	// 上下篇（按发布时间顺序）：p2 的 prev 应是 p1，next 应是 p3。
	prev, next, err := st.GetAdjacentPosts(ctx, p2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if prev == nil || prev.ID != p1.ID || next == nil || next.ID != p3.ID {
		t.Fatalf("上下篇查询异常: prev=%v next=%v", prev, next)
	}

	// 相关推荐：p1 与 p2 同分类+共享 Go 标签（得分 3），与 p3 仅共享 SQLite 标签（得分 2）。
	related, err := st.ListRelatedPosts(ctx, p1.ID, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(related) != 2 || related[0].ID != p2.ID || related[1].ID != p3.ID {
		t.Fatalf("相关推荐权重排序异常: %+v", related)
	}

	// TopTags：draft 不计入统计，Go 应为 2，SQLite 应为 2，unused 为 0。
	topTags, err := st.ListTopTags(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(topTags) != 3 || topTags[2].ID != tagUnused.ID || topTags[2].PostCount != 0 {
		t.Fatalf("TopTags 统计异常: %+v", topTags)
	}
	cleaned, err := st.CleanUnusedTags(ctx)
	if err != nil || cleaned != 1 {
		t.Fatalf("清理孤立标签异常: cleaned=%d err=%v", cleaned, err)
	}

	// 删除分类后文章 category_id 自动置空（ON DELETE SET NULL）。
	if err := st.DeleteCategory(ctx, catOps.ID); err != nil {
		t.Fatal(err)
	}
	p3After, err := st.GetPostByID(ctx, p3.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p3After.CategoryID != nil {
		t.Fatalf("删除分类后文章 category_id 应置空，实际=%v", *p3After.CategoryID)
	}
	// 无分类但含共享标签的文章依然能正确计算相关推荐。
	relNoCat, err := st.ListRelatedPosts(ctx, p3.ID, 4)
	if err != nil || len(relNoCat) != 1 || relNoCat[0].ID != p1.ID {
		t.Fatalf("无分类文章按共享标签查相关推荐异常: %+v err=%v", relNoCat, err)
	}
}

func TestPagesLinksMediaSettingsAdminSessions(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// 独立页创建、改名 301、草稿转发布清理旧跳转及 ContentUpdatedAt 推进测试。
	oldT := time.Date(2026, 2, 1, 8, 0, 0, 0, time.UTC)
	about := &domain.Page{
		Slug:             "about-me",
		Title:            "关于我",
		ContentMD:        "初版简介",
		Template:         domain.PageTemplatePage,
		Status:           domain.StatusPublished,
		ContentUpdatedAt: oldT,
		CreatedAt:        oldT,
		UpdatedAt:        oldT,
	}
	if err := st.CreatePage(ctx, about); err != nil {
		t.Fatal(err)
	}
	about.Slug = "about"
	if _, err := st.UpdatePage(ctx, about); err != nil {
		t.Fatal(err)
	}
	rmap := mustRedirectMap(t, ctx, st)
	if rmap["/about-me/"] != "/about/" {
		t.Fatalf("独立页改名未生成 301: %+v", rmap)
	}
	if !about.ContentUpdatedAt.After(oldT) {
		t.Fatalf("独立页改名/内容修改应推进 ContentUpdatedAt，old=%v new=%v", oldT, about.ContentUpdatedAt)
	}
	// 仅改排序不推进 ContentUpdatedAt。
	afterRenameTime := about.ContentUpdatedAt
	about.SortOrder = 9
	if _, err := st.UpdatePage(ctx, about); err != nil {
		t.Fatal(err)
	}
	if !about.ContentUpdatedAt.Equal(afterRenameTime) {
		t.Fatalf("独立页仅改排序不应推进 ContentUpdatedAt，old=%v new=%v", afterRenameTime, about.ContentUpdatedAt)
	}
	// 草稿独立页占用历史跳转源 /about-me/ 并发布时，自动清除旧重定向。
	draftReclaim := &domain.Page{
		Slug:     "about-me",
		Title:    "复用旧路径",
		Template: domain.PageTemplatePage,
		Status:   domain.StatusDraft,
	}
	if err := st.CreatePage(ctx, draftReclaim); err != nil {
		t.Fatal(err)
	}
	draftReclaim.Status = domain.StatusPublished
	if _, err := st.UpdatePage(ctx, draftReclaim); err != nil {
		t.Fatal(err)
	}
	rmap = mustRedirectMap(t, ctx, st)
	if _, exists := rmap["/about-me/"]; exists {
		t.Fatalf("独立页草稿转发布应清理同路径历史旧跳转，实际残留: %+v", rmap)
	}

	// 友链。
	if err := st.CreateLink(ctx, &domain.Link{Name: "友链1", URL: "https://example.com", IsActive: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLink(ctx, &domain.Link{Name: "隐藏友链", URL: "https://hidden.example.com", IsActive: false}); err != nil {
		t.Fatal(err)
	}
	activeLinks, err := st.ListLinks(ctx, true)
	if err != nil || len(activeLinks) != 1 {
		t.Fatalf("活跃友链过滤异常: len=%d err=%v", len(activeLinks), err)
	}

	// 媒体去重与批量尺寸查询。
	m := &domain.Media{
		Hash:        "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Filename:    "cover.png",
		StoragePath: "2026/11/0123456789abcdef.webp",
		MimeType:    "image/webp",
		SizeBytes:   20480,
		Width:       1200,
		Height:      800,
	}
	if err := st.CreateMedia(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateMedia(ctx, &domain.Media{
		Hash:        m.Hash,
		Filename:    "dup.png",
		StoragePath: "2026/11/other.webp",
		MimeType:    "image/webp",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("重复媒体 Hash 应返回 ErrConflict，实际: %v", err)
	}
	byPaths, err := st.GetMediaByStoragePaths(ctx, []string{m.StoragePath})
	if err != nil || byPaths[m.StoragePath].Width != 1200 {
		t.Fatalf("批量按路径查询媒体尺寸失败: %+v err=%v", byPaths, err)
	}
	if refs, err := st.CountMediaReferences(ctx, m.ID, ""); err != nil || refs != 0 {
		t.Fatalf("未引用媒体且空 urlPath 统计应为 0，实际 refs=%d err=%v", refs, err)
	}
	refPost := &domain.Post{
		Slug:        "media-ref-post",
		Title:       "引用媒体文章",
		ContentMD:   "配图 ![cover](" + m.URL + ")",
		CoverImages: []domain.CoverImage{{MediaID: &m.ID, URL: m.URL, Width: 1200, Height: 800}},
		Status:      domain.StatusPublished,
	}
	if err := st.CreatePost(ctx, refPost, nil); err != nil {
		t.Fatal(err)
	}
	if refs, err := st.CountMediaReferences(ctx, m.ID, m.URL); err != nil || refs != 1 {
		t.Fatalf("期望引用计数为 1，实际 refs=%d err=%v", refs, err)
	}
	// 回归测试：media_id=12 不得被 media_id=1 子串误匹配，且测试 preparePostForSave 清洗空白封面与非法 CategoryID<=0。
	mediaID12 := int64(12)
	zeroCat := int64(0)
	p12 := &domain.Post{
		Slug:       "media-id-12-check",
		Title:      "精确 JSON media_id 匹配测试",
		CategoryID: &zeroCat,
		CardMode:   domain.CardModeMultiple,
		CoverImages: []domain.CoverImage{
			{URL: "   "},
			{MediaID: &mediaID12, URL: "/uploads/2026/11/m12a.webp"},
			{URL: "/uploads/2026/11/m12b.webp"},
			{URL: "/uploads/2026/11/m12c.webp"},
		},
		Status: domain.StatusPublished,
	}
	if err := st.CreatePost(ctx, p12, nil); err != nil {
		t.Fatal(err)
	}
	if p12.CategoryID != nil {
		t.Fatalf("CategoryID<=0 应归一化为 nil，实际=%v", *p12.CategoryID)
	}
	if len(p12.CoverImages) != 3 || p12.EffectiveCardMode() != domain.CardModeMultiple {
		t.Fatalf("应先过滤空白封面再截断 3 张以保留 multiple 模式，实际 covers=%+v", p12.CoverImages)
	}
	// 仅查 mediaID=1 且不传 urlPath 时，不应误命中 media_id=12 的 p12，仅命中 m.ID(=1) 的 refPost。
	if refs, err := st.CountMediaReferences(ctx, 1, ""); err != nil || refs != 1 {
		t.Fatalf("media_id=1 不应误匹配 media_id=12，期望 refs=1，实际 refs=%d err=%v", refs, err)
	}
	if refs, err := st.CountMediaReferences(ctx, 12, ""); err != nil || refs != 1 {
		t.Fatalf("media_id=12 应精确匹配 1 次，实际 refs=%d err=%v", refs, err)
	}

	// Settings 安全校验。
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingGoogleSiteVerification: `<meta name="evil">`,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("非法站长验证 Token 应被存储层拦截，实际: %v", err)
	}
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingHeroImage: "javascript:alert(1)",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("非法 hero_image 协议应被存储层拦截，实际: %v", err)
	}
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingSiteFoundedAt: "2026-02-30",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("非法建站日期应被存储层拦截，实际: %v", err)
	}
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingShowHero: "maybe",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("非法 show_hero 枚举应被存储层拦截，实际: %v", err)
	}
	for _, badNav := range []string{
		`{bad-json`,
		`[{"id":"x","label":"恶意","url":"javascript:alert(1)"}]`,
		`[{"id":"x","label":"三级","url":"#","children":[{"id":"y","label":"二","url":"#","children":[{"id":"z","label":"三","url":"/"}]}]}]`,
		`[{"id":"x","label":"图标错","url":"/","icon":"Bad_Icon"}]`,
	} {
		if err := st.SetSettings(ctx, map[string]string{
			domain.SettingNavItemsJSON: badNav,
		}); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("非法 nav_items_json %q 应被存储层拦截，实际: %v", badNav, err)
		}
	}
	validNavJSON := `[{"id":"home","label":"首页","url":"/","icon":"color-home"},{"id":"more","label":"栏目","url":"#","icon":"color-folder","children":[{"id":"go","label":"Go","url":"/categories/go/","icon":"color-code"}]}]`
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingSiteTitle:              "我的博客",
		domain.SettingGoogleSiteVerification: "valid_token-123",
		domain.SettingShowHero:               "true",
		domain.SettingHeroImage:              "/uploads/2026/11/hero.webp",
		domain.SettingSiteFoundedAt:          "2023-06-18",
		domain.SettingNavItemsJSON:           validNavJSON,
	}); err != nil {
		t.Fatal(err)
	}
	kvAll, err := st.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parsedCfg := domain.ParseSiteConfig(kvAll, "https://blog.example.com")
	if !parsedCfg.ShowHero || parsedCfg.HeroImage != "/uploads/2026/11/hero.webp" || parsedCfg.SiteFoundedAt != "2023-06-18" {
		t.Fatalf("新配置项读写解析异常: %+v", parsedCfg)
	}
	if len(parsedCfg.NavItems) != 2 || parsedCfg.NavItems[0].Icon != "color-home" || len(parsedCfg.NavItems[1].Children) != 1 || parsedCfg.NavItems[1].Children[0].URL != "/categories/go/" {
		t.Fatalf("nav_items_json 读写解析异常: %+v", parsedCfg.NavItems)
	}
	if err := st.SetSettings(ctx, map[string]string{domain.SettingNavItemsJSON: ""}); err != nil {
		t.Fatalf("清空 nav_items_json 恢复默认导航应允许，实际: %v", err)
	}
	for _, badKV := range []map[string]string{
		{domain.SettingThemeColor: "#fff"},
		{domain.SettingThemeColor: "blue"},
		{domain.SettingNavMaxVisible: "1"},
		{domain.SettingNavMaxVisible: "13"},
		{domain.SettingNavMaxVisible: "abc"},
		{domain.SettingLoadingAnimation: "bounce"},
	} {
		if err := st.SetSettings(ctx, badKV); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("非法新配置 %+v 应被存储层拦截，实际: %v", badKV, err)
		}
	}
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingThemeColor:       "#FF5500",
		domain.SettingNavMaxVisible:    "6",
		domain.SettingLoadingAnimation: "taiji",
	}); err != nil {
		t.Fatalf("写入合法主题色/导航上限/加载动画失败: %v", err)
	}
	kvTheme, err := st.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	themeCfg := domain.ParseSiteConfig(kvTheme, "https://blog.example.com")
	if themeCfg.ThemeColor != "#ff5500" || themeCfg.NavMaxVisible != 6 || themeCfg.LoadingAnimation != "taiji" {
		t.Fatalf("主题色/导航上限/加载动画读写解析异常: color=%q maxVis=%d anim=%q", themeCfg.ThemeColor, themeCfg.NavMaxVisible, themeCfg.LoadingAnimation)
	}
	val, err := st.GetSetting(ctx, domain.SettingSiteTitle)
	if err != nil || val != "我的博客" {
		t.Fatalf("读取配置失败: val=%q err=%v", val, err)
	}

	// 单管理员约束与改密吊销全部会话。
	has, err := st.HasAdminUser(ctx)
	if err != nil || has {
		t.Fatalf("初始不应存在管理员: has=%v err=%v", has, err)
	}
	admin, err := st.CreateAdminUser(ctx, "admin", "argon2id-hash-1")
	if err != nil || admin.ID != 1 {
		t.Fatalf("创建管理员失败: %+v err=%v", admin, err)
	}
	if _, err := st.CreateAdminUser(ctx, "admin2", "hash2"); !errors.Is(err, domain.ErrSetupCompleted) {
		t.Fatalf("重复创建管理员应返回 ErrSetupCompleted，实际: %v", err)
	}

	if err := st.CreateSession(ctx, &domain.Session{
		TokenHash: "tok-active",
		UserID:    admin.ID,
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, &domain.Session{
		TokenHash: "tok-expired",
		UserID:    admin.ID,
		ExpiresAt: time.Now().UTC().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if cleaned, err := st.CleanExpiredSessions(ctx); err != nil || cleaned != 1 {
		t.Fatalf("清理过期会话异常: cleaned=%d err=%v", cleaned, err)
	}
	if err := st.UpdateAdminPassword(ctx, admin.ID, "argon2id-hash-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetSessionByTokenHash(ctx, "tok-active"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("改密后既有会话应被原子吊销，实际 err=%v", err)
	}

	// 概览统计。
	stats, err := st.GetDashboardStats(ctx)
	if err != nil || stats.Pages != 2 || stats.Media != 1 {
		t.Fatalf("GetDashboardStats 异常: %+v err=%v", stats, err)
	}
}

func TestWALConcurrentReadsAndWrites(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	post := &domain.Post{
		Slug:        "concurrent-post",
		Title:       "并发测试",
		Status:      domain.StatusPublished,
		ContentHTML: "<p>并发内容</p>",
	}
	if err := st.CreatePost(ctx, post, nil); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	// 8 个并发读协程。
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if _, err := st.ListAllPublishedPosts(ctx); err != nil {
					errCh <- fmt.Errorf("并发读文章失败: %w", err)
					return
				}
				if _, err := st.GetSettings(ctx); err != nil {
					errCh <- fmt.Errorf("并发读配置失败: %w", err)
					return
				}
			}
		}()
	}

	// 4 个并发写协程（计数刷盘与配置写入交错）。
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				if err := st.FlushPostCounts(ctx, []domain.PostCounts{{PostID: post.ID, Views: 1}}); err != nil {
					errCh <- fmt.Errorf("并发刷盘计数失败: %w", err)
					return
				}
				if err := st.SetSettings(ctx, map[string]string{
					fmt.Sprintf("bench_key_%d", worker): fmt.Sprintf("%d", j),
				}); err != nil {
					errCh <- fmt.Errorf("并发写配置失败: %w", err)
					return
				}
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	got, err := st.GetPostByID(ctx, post.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Views != 60 {
		t.Fatalf("期望 4×15=60 次阅读增量无丢失，实际 views=%d", got.Views)
	}
}

func TestCommentsAndNotificationsStorage(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// 准备关联文章与独立页。
	post := &domain.Post{
		Slug:        "comment-target-post",
		Title:       "评论目标文章",
		ContentMD:   "正文",
		ContentHTML: "<p>正文</p>",
		Status:      domain.StatusPublished,
	}
	if err := st.CreatePost(ctx, post, nil); err != nil {
		t.Fatal(err)
	}
	page := &domain.Page{
		Slug:        "guestbook",
		Title:       "留言板",
		ContentMD:   "欢迎留言",
		ContentHTML: "<p>欢迎留言</p>",
		Template:    domain.PageTemplatePage,
		Status:      domain.StatusPublished,
	}
	if err := st.CreatePage(ctx, page); err != nil {
		t.Fatal(err)
	}

	// 1. 构造评论楼层：root1 -> child1 -> grandchild1；root1 -> child2(pending)；root2(spam)；pageRoot(page)。
	t0 := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	root1 := &domain.Comment{
		TargetType:      domain.CommentTargetPost,
		TargetID:        post.ID,
		AuthorName:      "访客甲",
		AuthorEmail:     "a@example.com",
		AuthorEmailHash: "hash-a",
		AuthorURL:       "https://a.example.com",
		ContentRaw:      "第一条根评论",
		ContentHTML:     "<p>第一条根评论</p>",
		Status:          domain.CommentStatusApproved,
		IPHash:          "ip-1",
		CreatedAt:       t0,
	}
	if err := st.CreateComment(ctx, root1); err != nil {
		t.Fatalf("创建根评论失败: %v", err)
	}
	child1 := &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    post.ID,
		ParentID:    &root1.ID,
		RootID:      root1.ID,
		AuthorName:  "示例博主",
		IsAdmin:     true,
		ContentRaw:  "感谢留言",
		ContentHTML: "<p>感谢留言</p>",
		Status:      domain.CommentStatusApproved,
		CreatedAt:   t0.Add(time.Minute),
	}
	if err := st.CreateComment(ctx, child1); err != nil {
		t.Fatal(err)
	}
	grandchild1 := &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    post.ID,
		ParentID:    &child1.ID,
		RootID:      root1.ID,
		AuthorName:  "访客乙",
		ContentRaw:  "顺便追问一个细节",
		ContentHTML: "<p>顺便追问一个细节</p>",
		Status:      domain.CommentStatusApproved,
		CreatedAt:   t0.Add(2 * time.Minute),
	}
	if err := st.CreateComment(ctx, grandchild1); err != nil {
		t.Fatal(err)
	}
	child2 := &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    post.ID,
		ParentID:    &root1.ID,
		RootID:      root1.ID,
		AuthorName:  "待审访客",
		ContentRaw:  "待审核子回复",
		ContentHTML: "<p>待审核子回复</p>",
		Status:      domain.CommentStatusPending,
		CreatedAt:   t0.Add(3 * time.Minute),
	}
	if err := st.CreateComment(ctx, child2); err != nil {
		t.Fatal(err)
	}
	root2 := &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    post.ID,
		AuthorName:  "垃圾发帖机",
		ContentRaw:  "广告垃圾链接",
		ContentHTML: "<p>广告垃圾链接</p>",
		Status:      domain.CommentStatusSpam,
		CreatedAt:   t0.Add(4 * time.Minute),
	}
	if err := st.CreateComment(ctx, root2); err != nil {
		t.Fatal(err)
	}
	pageRoot := &domain.Comment{
		TargetType:  domain.CommentTargetPage,
		TargetID:    page.ID,
		AuthorName:  "留言访客",
		ContentRaw:  "独立页留言测试",
		ContentHTML: "<p>独立页留言测试</p>",
		Status:      domain.CommentStatusApproved,
		CreatedAt:   t0.Add(5 * time.Minute),
	}
	if err := st.CreateComment(ctx, pageRoot); err != nil {
		t.Fatal(err)
	}

	// 2. 验证 GetCommentByID 与联表 TargetTitle / TargetSlug / ReplyToAuthor。
	gotGC, err := st.GetCommentByID(ctx, grandchild1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotGC.TargetTitle != post.Title || gotGC.TargetSlug != post.Slug || gotGC.ReplyToAuthor != "示例博主" || gotGC.RootID != root1.ID {
		t.Fatalf("GetCommentByID 联表信息异常: %+v", gotGC)
	}

	// 3. 验证 ListPublicComments（仅返回 approved 且正序）。
	pubPost, err := st.ListPublicComments(ctx, domain.CommentTargetPost, post.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pubPost) != 3 || pubPost[0].ID != root1.ID || pubPost[1].ID != child1.ID || pubPost[2].ID != grandchild1.ID {
		t.Fatalf("ListPublicComments 结果异常: %+v", pubPost)
	}

	// 4. 验证 CountCommentsByStatus 与 ListComments 过滤/搜索。
	cStats, err := st.CountCommentsByStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cStats.Total != 6 || cStats.Approved != 4 || cStats.Pending != 1 || cStats.Spam != 1 {
		t.Fatalf("CountCommentsByStatus 异常: %+v", cStats)
	}
	listPending, err := st.ListComments(ctx, domain.CommentFilter{Status: domain.CommentStatusPending, Page: 1, PageSize: 10})
	if err != nil || listPending.Total != 1 || len(listPending.Items) != 1 || listPending.Items[0].ID != child2.ID {
		t.Fatalf("按 pending 过滤评论失败: %+v err=%v", listPending, err)
	}
	listSearch, err := st.ListComments(ctx, domain.CommentFilter{Search: "留言板", Page: 1, PageSize: 10})
	if err != nil || listSearch.Total != 1 || listSearch.Items[0].TargetSlug != "guestbook" {
		t.Fatalf("按独立页标题搜索评论失败: %+v err=%v", listSearch, err)
	}

	// 5. 验证 UpdateCommentStatus。
	updated, err := st.UpdateCommentStatus(ctx, child2.ID, domain.CommentStatusApproved)
	if err != nil || updated.Status != domain.CommentStatusApproved {
		t.Fatalf("UpdateCommentStatus 失败: %+v err=%v", updated, err)
	}
	if _, err := st.UpdateCommentStatus(ctx, 999999, domain.CommentStatusApproved); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("不存在的评论更新状态应返回 ErrNotFound，实际: %v", err)
	}

	// 6. 验证 DeleteComment 级联：删 child1 级联删除 grandchild1，但保留 root1 与 child2。
	deletedSub, err := st.DeleteComment(ctx, child1.ID)
	if err != nil || deletedSub != 2 {
		t.Fatalf("删除子回复应级联删除 2 条（自身+后代），实际 deleted=%d err=%v", deletedSub, err)
	}
	if _, err := st.GetCommentByID(ctx, grandchild1.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("grandchild1 应已被级联删除，实际 err=%v", err)
	}
	// 删根评论 root1 级联删除自身 + child2。
	deletedRoot, err := st.DeleteComment(ctx, root1.ID)
	if err != nil || deletedRoot != 2 {
		t.Fatalf("删除根评论应级联删除整楼 2 条，实际 deleted=%d err=%v", deletedRoot, err)
	}
	if _, err := st.DeleteComment(ctx, 999999); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("删除不存在评论应返回 ErrNotFound，实际: %v", err)
	}

	// 7. 通知渠道 CRUD（Telegram / WeCom / SMTP）。
	tg := &domain.NotificationChannel{
		Name:            "主力 TG 机器人",
		Type:            domain.NotifyChannelTelegram,
		Enabled:         true,
		Events:          []domain.NotifyEventType{domain.NotifyEventCommentCreated, domain.NotifyEventCommentReplied},
		ConfigEncrypted: "enc-v1-tg-payload",
	}
	if err := st.CreateNotificationChannel(ctx, tg); err != nil || tg.ID <= 0 {
		t.Fatalf("创建 Telegram 通知渠道失败: %+v err=%v", tg, err)
	}
	smtpCh := &domain.NotificationChannel{
		Name:            "备用邮箱",
		Type:            domain.NotifyChannelSMTP,
		Enabled:         false,
		Events:          []domain.NotifyEventType{domain.NotifyEventPostPublished},
		ConfigEncrypted: "enc-v1-smtp-payload",
	}
	if err := st.CreateNotificationChannel(ctx, smtpCh); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateNotificationChannel(ctx, &domain.NotificationChannel{
		Name:            "非法类型",
		Type:            "dingtalk",
		ConfigEncrypted: "enc",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("非法渠道类型应被拦截，实际: %v", err)
	}
	allCh, err := st.ListNotificationChannels(ctx, false)
	if err != nil || len(allCh) != 2 {
		t.Fatalf("查询全部渠道失败: len=%d err=%v", len(allCh), err)
	}
	enabledCh, err := st.ListNotificationChannels(ctx, true)
	if err != nil || len(enabledCh) != 1 || enabledCh[0].ID != tg.ID {
		t.Fatalf("查询启用渠道失败: %+v err=%v", enabledCh, err)
	}
	tg.Name = "主力 TG 机器人（更新）"
	tg.Events = []domain.NotifyEventType{domain.NotifyEventCommentCreated}
	if err := st.UpdateNotificationChannel(ctx, tg); err != nil {
		t.Fatal(err)
	}
	gotTG, err := st.GetNotificationChannelByID(ctx, tg.ID)
	if err != nil || gotTG.Name != "主力 TG 机器人（更新）" || len(gotTG.Events) != 1 {
		t.Fatalf("读取更新后的通知渠道异常: %+v err=%v", gotTG, err)
	}

	// 8. 验证 DashboardStats 汇总评论与启用通知渠道数量（此时还剩 root2[spam] + pageRoot[approved] = 2 条评论，1 条启用渠道）。
	dStats, err := st.GetDashboardStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dStats.TotalComments != 2 || dStats.PendingComments != 0 || dStats.EnabledNotifyChannels != 1 {
		t.Fatalf("DashboardStats 评论/通知统计异常: %+v", dStats)
	}

	// 9. 验证 DeletePost 与 DeletePage 事务内级联清理关联评论。
	if _, err := st.DeletePost(ctx, post.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetCommentByID(ctx, root2.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("删除文章后其关联评论应一并清理，实际 err=%v", err)
	}
	if _, err := st.DeletePage(ctx, page.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetCommentByID(ctx, pageRoot.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("删除独立页后其关联评论应一并清理，实际 err=%v", err)
	}

	// 删除通知渠道。
	if err := st.DeleteNotificationChannel(ctx, smtpCh.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteNotificationChannel(ctx, 999999); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("删除不存在通知渠道应返回 ErrNotFound，实际: %v", err)
	}

	// 10. 验证新博主字段与内置评论设置校验及默认值。
	for _, badKV := range []map[string]string{
		{domain.SettingAuthorGitHub: "javascript:alert(1)"},
		{domain.SettingAuthorQQ: "123"},
		{domain.SettingAuthorWechat: "bad space"},
		{domain.SettingCommentModeration: "yes"},
		{domain.SettingCommentProvider: "disqus"},
	} {
		if err := st.SetSettings(ctx, badKV); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("非法博主/评论设置 %+v 应拦截，实际: %v", badKV, err)
		}
	}
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingAuthorGitHub:      "https://github.com/example-author",
		domain.SettingAuthorQQ:          "100000001",
		domain.SettingAuthorWechat:      "demo_wechat",
		domain.SettingCommentProvider:   "builtin",
		domain.SettingCommentModeration: "true",
	}); err != nil {
		t.Fatalf("写入合法博主/评论设置失败: %v", err)
	}
	kv, err := st.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg := domain.ParseSiteConfig(kv, "https://blog.example.com")
	if cfg.AuthorName != "博主" || cfg.AuthorQQ != "100000001" || cfg.AuthorWechat != "demo_wechat" || cfg.CommentProvider != "builtin" || !cfg.CommentModeration {
		t.Fatalf("新博主/评论配置解析异常: %+v", cfg)
	}
}

func TestUsersSessionsVerificationCodesAndPostLikes(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// 1. 注册开关设置校验。
	if err := st.SetSettings(ctx, map[string]string{domain.SettingUserRegistrationEnabled: "maybe"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("非法 user_registration_enabled 应返回 ErrValidation，实际: %v", err)
	}
	if err := st.SetSettings(ctx, map[string]string{domain.SettingUserRegistrationEnabled: "false"}); err != nil {
		t.Fatalf("写入 user_registration_enabled=false 失败: %v", err)
	}

	// 2. 创建已发布文章与草稿文章用于测试点赞。
	fixedContentUpd := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	pubPost := &domain.Post{
		Slug:             "user-like-post",
		Title:            "测试点赞文章",
		ContentMD:        "正文",
		ContentHTML:      "<p>正文</p>",
		Status:           domain.StatusPublished,
		PublishedAt:      &fixedContentUpd,
		ContentUpdatedAt: fixedContentUpd,
		CreatedAt:        fixedContentUpd,
		UpdatedAt:        fixedContentUpd,
	}
	if err := st.CreatePost(ctx, pubPost, nil); err != nil {
		t.Fatal(err)
	}
	draftPost := &domain.Post{
		Slug:        "user-like-draft",
		Title:       "草稿文章",
		ContentMD:   "草稿",
		ContentHTML: "<p>草稿</p>",
		Status:      domain.StatusDraft,
	}
	if err := st.CreatePost(ctx, draftPost, nil); err != nil {
		t.Fatal(err)
	}

	// 3. 验证码创建、累加失败次数、原子核销注册与过期清理。
	now := time.Now().UTC()
	expiredCode := &domain.EmailVerificationCode{
		Email:     "Alice@Example.com",
		Purpose:   "register",
		CodeHash:  "expired-hash",
		ExpiresAt: now.Add(-time.Minute),
		IPAddr:    "198.51.100.1",
		CreatedAt: now.Add(-11 * time.Minute),
	}
	if err := st.CreateEmailVerificationCode(ctx, expiredCode); err != nil {
		t.Fatal(err)
	}
	validCode := &domain.EmailVerificationCode{
		Email:     "Alice@Example.com",
		Purpose:   "register",
		CodeHash:  "valid-code-hash",
		ExpiresAt: now.Add(10 * time.Minute),
		IPAddr:    "198.51.100.1",
		CreatedAt: now,
	}
	if err := st.CreateEmailVerificationCode(ctx, validCode); err != nil {
		t.Fatal(err)
	}
	latest, err := st.GetLatestEmailVerificationCode(ctx, "alice@example.com", "register")
	if err != nil || latest.ID != validCode.ID {
		t.Fatalf("GetLatestEmailVerificationCode 异常: %+v err=%v", latest, err)
	}
	if err := st.IncrementEmailVerificationCodeAttempts(ctx, validCode.ID); err != nil {
		t.Fatal(err)
	}

	alice := &domain.User{
		Username:     "Alice_01",
		Email:        "Alice@Example.com",
		Nickname:     "爱丽丝",
		Avatar:       "https://cdn.example.com/alice.webp",
		Website:      "https://alice.dev",
		Bio:          "热爱 Go 语言",
		PasswordHash: "$argon2id$hash1",
		Status:       domain.UserStatusActive,
	}
	aliceSess := &domain.UserSession{
		TokenHash: "user-sess-1",
		UserAgent: "TestUA",
		IPAddr:    "198.51.100.1",
		ExpiresAt: now.Add(24 * time.Hour),
		CreatedAt: now,
	}
	if err := st.RegisterUserWithVerificationCode(ctx, validCode.ID, now, alice, aliceSess); err != nil {
		t.Fatalf("RegisterUserWithVerificationCode 失败: %v", err)
	}
	if alice.ID <= 0 || aliceSess.UserID != alice.ID {
		t.Fatalf("未正确回填用户或会话 ID: user=%+v sess=%+v", alice, aliceSess)
	}

	// 清理过期验证码应仅删除 expiredCode。
	if cleaned, err := st.CleanExpiredVerificationCodes(ctx); err != nil || cleaned != 1 {
		t.Fatalf("CleanExpiredVerificationCodes 期望清理 1 条，实际 cleaned=%d err=%v", cleaned, err)
	}

	// 4. 大小写不敏感唯一索引冲突（用户名与邮箱）。
	if err := st.CreateUser(ctx, &domain.User{
		Username:     "alice_01",
		Email:        "other@example.com",
		Nickname:     "重复用户名",
		PasswordHash: "h",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("大小写重复用户名应返回 ErrConflict，实际: %v", err)
	}
	if err := st.CreateUser(ctx, &domain.User{
		Username:     "bob_02",
		Email:        "ALICE@example.com",
		Nickname:     "重复邮箱",
		PasswordHash: "h",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("大小写重复邮箱应返回 ErrConflict，实际: %v", err)
	}

	// 创建第二个用户 Bob。
	bob := &domain.User{
		Username:     "Bob_02",
		Email:        "bob@example.com",
		Nickname:     "鲍勃",
		PasswordHash: "h2",
	}
	if err := st.CreateUser(ctx, bob); err != nil {
		t.Fatal(err)
	}

	// 5. 用户资料更新、改密原子吊销会话、登录时间更新。
	updatedAlice, err := st.UpdateUserProfile(ctx, alice.ID, domain.UserProfileInput{
		Nickname: "爱丽丝改名",
		Avatar:   "/uploads/2026/11/a.webp",
		Website:  "https://alice.example.org",
		Bio:      "更新后的简介",
	})
	if err != nil || updatedAlice.Nickname != "爱丽丝改名" || updatedAlice.Avatar != "/uploads/2026/11/a.webp" {
		t.Fatalf("UpdateUserProfile 失败: %+v err=%v", updatedAlice, err)
	}
	if err := st.UpdateUserLastLogin(ctx, alice.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateUserPassword(ctx, alice.ID, "$argon2id$hash2"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetUserSessionByTokenHash(ctx, "user-sess-1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("改密后旧会话应被原子吊销，实际 err=%v", err)
	}

	// 重新签发有效会话与过期会话，测试过期清理。
	if err := st.CreateUserSession(ctx, &domain.UserSession{
		TokenHash: "user-sess-active",
		UserID:    alice.ID,
		ExpiresAt: now.Add(time.Hour),
		CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUserSession(ctx, &domain.UserSession{
		TokenHash: "user-sess-expired",
		UserID:    alice.ID,
		ExpiresAt: now.Add(-time.Hour),
		CreatedAt: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if cleaned, err := st.CleanExpiredUserSessions(ctx); err != nil || cleaned != 1 {
		t.Fatalf("CleanExpiredUserSessions 期望 1，实际 cleaned=%d err=%v", cleaned, err)
	}

	// 6. 点赞 Toggle 与关联评论计数，严禁修改文章更新时间。
	beforePost, err := st.GetPostByID(ctx, pubPost.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.TogglePostLike(ctx, alice.ID, draftPost.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("点赞草稿文章应返回 ErrNotFound，实际: %v", err)
	}
	counts, liked, err := st.TogglePostLike(ctx, alice.ID, pubPost.ID)
	if err != nil || !liked || counts.Likes != 1 {
		t.Fatalf("首次点赞异常: counts=%+v liked=%v err=%v", counts, liked, err)
	}
	if _, _, err := st.TogglePostLike(ctx, bob.ID, pubPost.ID); err != nil {
		t.Fatal(err)
	}
	likedIDs, err := st.ListUserLikedPostIDs(ctx, alice.ID, []int64{pubPost.ID, draftPost.ID})
	if err != nil || len(likedIDs) != 1 || likedIDs[0] != pubPost.ID {
		t.Fatalf("ListUserLikedPostIDs 异常: %v err=%v", likedIDs, err)
	}
	afterLikePost, err := st.GetPostByID(ctx, pubPost.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !afterLikePost.ContentUpdatedAt.Equal(beforePost.ContentUpdatedAt) || !afterLikePost.UpdatedAt.Equal(beforePost.UpdatedAt) {
		t.Fatalf("点赞不得修改文章时间戳: before=(%v,%v) after=(%v,%v)",
			beforePost.ContentUpdatedAt, beforePost.UpdatedAt, afterLikePost.ContentUpdatedAt, afterLikePost.UpdatedAt)
	}

	// 绑定评论到 Alice 并校验存储与列表统计。
	cmt := &domain.Comment{
		TargetType:   domain.CommentTargetPost,
		TargetID:     pubPost.ID,
		UserID:       &alice.ID,
		AuthorName:   updatedAlice.Nickname,
		AuthorAvatar: updatedAlice.Avatar,
		ContentRaw:   "注册用户评论",
		ContentHTML:  "<p>注册用户评论</p>",
		Status:       domain.CommentStatusApproved,
	}
	if err := st.CreateComment(ctx, cmt); err != nil {
		t.Fatal(err)
	}
	gotCmt, err := st.GetCommentByID(ctx, cmt.ID)
	if err != nil || gotCmt.UserID == nil || *gotCmt.UserID != alice.ID || gotCmt.AuthorAvatar != updatedAlice.Avatar {
		t.Fatalf("评论用户绑定读取异常: %+v err=%v", gotCmt, err)
	}

	// 7. ListUsers、CountUsersByStatus 与 DashboardStats。
	uPage, err := st.ListUsers(ctx, domain.UserFilter{Search: "Alice", Page: 1, PageSize: 10})
	if err != nil || uPage.Total != 1 || uPage.Items[0].CommentCount != 1 || uPage.Items[0].LikeCount != 1 {
		t.Fatalf("ListUsers 统计异常: %+v err=%v", uPage, err)
	}
	dStats, err := st.GetDashboardStats(ctx)
	if err != nil || dStats.TotalUsers != 2 || dStats.ActiveUsers != 2 {
		t.Fatalf("DashboardStats 用户统计异常: %+v err=%v", dStats, err)
	}

	// 8. 禁用 Alice：同事务清理会话，且禁止点赞。
	disabledAlice, err := st.UpdateUserStatus(ctx, alice.ID, domain.UserStatusDisabled)
	if err != nil || disabledAlice.Status != domain.UserStatusDisabled {
		t.Fatalf("UpdateUserStatus 禁用失败: %+v err=%v", disabledAlice, err)
	}
	if _, err := st.GetUserSessionByTokenHash(ctx, "user-sess-active"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("禁用用户后其会话应被清空，实际 err=%v", err)
	}
	if _, _, err := st.TogglePostLike(ctx, alice.ID, pubPost.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("已禁用用户点赞应返回 ErrForbidden，实际: %v", err)
	}
	uStats, err := st.CountUsersByStatus(ctx)
	if err != nil || uStats.Total != 2 || uStats.Active != 1 || uStats.Disabled != 1 {
		t.Fatalf("CountUsersByStatus 异常: %+v err=%v", uStats, err)
	}

	// 9. 删除 Alice：同事务回减 posts.likes（2->1）且不改时间戳，保留评论并置 user_id=NULL。
	if err := st.DeleteUser(ctx, alice.ID); err != nil {
		t.Fatalf("DeleteUser 失败: %v", err)
	}
	afterDelPost, err := st.GetPostByID(ctx, pubPost.ID)
	if err != nil || afterDelPost.Likes != 1 {
		t.Fatalf("删除用户后文章 likes 期望回减为 1，实际: %+v err=%v", afterDelPost, err)
	}
	if !afterDelPost.ContentUpdatedAt.Equal(beforePost.ContentUpdatedAt) || !afterDelPost.UpdatedAt.Equal(beforePost.UpdatedAt) {
		t.Fatalf("DeleteUser 回减点赞不得修改文章时间戳")
	}
	orphanCmt, err := st.GetCommentByID(ctx, cmt.ID)
	if err != nil || orphanCmt.UserID != nil {
		t.Fatalf("删除用户后评论应保留且 user_id 置空: %+v err=%v", orphanCmt, err)
	}
}

func TestUserNotificationsCommentsAndLikesActivity(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)

	// 1. 准备 3 名用户（2 名正常、1 名后续禁用）及 1 篇已发布文章 + 1 篇草稿文章。
	alice := &domain.User{
		Username:     "act_alice",
		Email:        "act-alice@example.com",
		Nickname:     "Alice",
		PasswordHash: "$argon2id$alice",
		Status:       domain.UserStatusActive,
		CreatedAt:    now,
	}
	bob := &domain.User{
		Username:     "act_bob",
		Email:        "act-bob@example.com",
		Nickname:     "Bob",
		PasswordHash: "$argon2id$bob",
		Status:       domain.UserStatusActive,
		CreatedAt:    now,
	}
	charlie := &domain.User{
		Username:     "act_charlie",
		Email:        "act-charlie@example.com",
		Nickname:     "Charlie",
		PasswordHash: "$argon2id$charlie",
		Status:       domain.UserStatusActive,
		CreatedAt:    now,
	}
	for _, u := range []*domain.User{alice, bob, charlie} {
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatalf("创建测试用户 %s 失败: %v", u.Username, err)
		}
	}
	if _, err := st.UpdateUserStatus(ctx, charlie.ID, domain.UserStatusDisabled); err != nil {
		t.Fatalf("禁用用户 Charlie 失败: %v", err)
	}

	pubAt := now
	pubPost := &domain.Post{
		Slug:        "activity-pub-post",
		Title:       "活动记录测试已发布文章",
		ContentMD:   "正文内容",
		ContentHTML: "<p>正文内容</p>",
		Summary:     "摘要信息",
		CoverImages: []domain.CoverImage{{URL: "/uploads/2026/11/cover.webp"}},
		Status:      domain.StatusPublished,
		PublishedAt: &pubAt,
	}
	draftPost := &domain.Post{
		Slug:        "activity-draft-post",
		Title:       "未发布草稿文章",
		ContentMD:   "草稿",
		ContentHTML: "<p>草稿</p>",
		Status:      domain.StatusDraft,
	}
	if err := st.CreatePost(ctx, pubPost, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePost(ctx, draftPost, nil); err != nil {
		t.Fatal(err)
	}

	// 2. 创建评论并测试 HasUserNotificationForComment 去重。
	aliceRoot := &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    pubPost.ID,
		UserID:      &alice.ID,
		AuthorName:  alice.Nickname,
		ContentRaw:  "Alice 的根评论",
		ContentHTML: "<p>Alice 的根评论</p>",
		Status:      domain.CommentStatusApproved,
		CreatedAt:   now,
	}
	if err := st.CreateComment(ctx, aliceRoot); err != nil {
		t.Fatal(err)
	}
	bobReply := &domain.Comment{
		TargetType:    domain.CommentTargetPost,
		TargetID:      pubPost.ID,
		ParentID:      &aliceRoot.ID,
		RootID:        aliceRoot.ID,
		UserID:        &bob.ID,
		AuthorName:    bob.Nickname,
		ContentRaw:    "Bob 的楼内回复",
		ContentHTML:   "<p>Bob 的楼内回复</p>",
		Status:        domain.CommentStatusApproved,
		ReplyToAuthor: alice.Nickname,
		CreatedAt:     now.Add(time.Minute),
	}
	if err := st.CreateComment(ctx, bobReply); err != nil {
		t.Fatal(err)
	}
	pendingCmt := &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    draftPost.ID,
		UserID:      &alice.ID,
		AuthorName:  alice.Nickname,
		ContentRaw:  "草稿上的待审评论",
		ContentHTML: "<p>草稿上的待审评论</p>",
		Status:      domain.CommentStatusPending,
		CreatedAt:   now.Add(2 * time.Minute),
	}
	if err := st.CreateComment(ctx, pendingCmt); err != nil {
		t.Fatal(err)
	}

	if has, err := st.HasUserNotificationForComment(ctx, alice.ID, bobReply.ID, domain.UserNotifyCommentReply); err != nil || has {
		t.Fatalf("通知写入前 HasUserNotificationForComment 应为 false: has=%v err=%v", has, err)
	}
	replyNote := &domain.UserNotification{
		UserID:    alice.ID,
		Type:      domain.UserNotifyCommentReply,
		Title:     "Bob 回复了你的评论",
		Content:   "Bob 的楼内回复",
		LinkURL:   fmt.Sprintf("/posts/%s.html#comment-%d", pubPost.Slug, bobReply.ID),
		ActorName: bob.Nickname,
		CommentID: &bobReply.ID,
		CreatedAt: now.Add(time.Minute),
	}
	if err := st.CreateUserNotification(ctx, replyNote); err != nil || replyNote.ID <= 0 || replyNote.IsRead {
		t.Fatalf("CreateUserNotification 失败: %+v err=%v", replyNote, err)
	}
	if has, err := st.HasUserNotificationForComment(ctx, alice.ID, bobReply.ID, domain.UserNotifyCommentReply); err != nil || !has {
		t.Fatalf("写入后同类型去重检查应为 true: has=%v err=%v", has, err)
	}
	if has, err := st.HasUserNotificationForComment(ctx, alice.ID, bobReply.ID, domain.UserNotifyCommentApproved); err != nil || has {
		t.Fatalf("不同通知类型去重检查应为 false: has=%v err=%v", has, err)
	}

	// 3. 全站广播通知仅发送给 active 用户，排除 disabled 用户。
	sentCount, err := st.BroadcastUserNotification(ctx, domain.UserNotification{
		Type:      domain.UserNotifySystem,
		Title:     "全站维护公告",
		Content:   "系统功能已升级",
		LinkURL:   "/account/#messages",
		ActorName: "全站公告",
		CreatedAt: now.Add(3 * time.Minute),
	})
	if err != nil || sentCount != 2 {
		t.Fatalf("BroadcastUserNotification 期望送达 2 名 active 用户，实际 count=%d err=%v", sentCount, err)
	}
	if cnt, err := st.CountUserUnreadNotifications(ctx, charlie.ID); err != nil || cnt != 0 {
		t.Fatalf("禁用用户 Charlie 不应收到广播通知: cnt=%d err=%v", cnt, err)
	}

	// 4. 分页列表、仅未读筛选、单条已读、跨用户越权隔离、全读与删除。
	pagedAll, unreadAll, err := st.ListUserNotifications(ctx, domain.UserNotificationFilter{
		UserID:   alice.ID,
		Page:     1,
		PageSize: 10,
	})
	if err != nil || pagedAll.Total != 2 || unreadAll != 2 || len(pagedAll.Items) != 2 {
		t.Fatalf("Alice 通知列表不符预期: paged=%+v unread=%d err=%v", pagedAll, unreadAll, err)
	}
	if _, err := st.MarkUserNotificationRead(ctx, bob.ID, replyNote.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Bob 标记 Alice 通知已读应返回 ErrNotFound，实际: %v", err)
	}
	unreadAfterOne, err := st.MarkUserNotificationRead(ctx, alice.ID, replyNote.ID)
	if err != nil || unreadAfterOne != 1 {
		t.Fatalf("MarkUserNotificationRead 返回未读数应为 1，实际 %d err=%v", unreadAfterOne, err)
	}
	pagedUnread, unreadOnlyCnt, err := st.ListUserNotifications(ctx, domain.UserNotificationFilter{
		UserID:     alice.ID,
		OnlyUnread: true,
		Page:       1,
		PageSize:   10,
	})
	if err != nil || pagedUnread.Total != 1 || unreadOnlyCnt != 1 || pagedUnread.Items[0].Type != domain.UserNotifySystem {
		t.Fatalf("OnlyUnread 筛选结果异常: %+v cnt=%d err=%v", pagedUnread, unreadOnlyCnt, err)
	}
	sysID := pagedUnread.Items[0].ID
	if marked, err := st.MarkAllUserNotificationsRead(ctx, alice.ID); err != nil || marked != 1 {
		t.Fatalf("MarkAllUserNotificationsRead 期望更新 1 条，实际 marked=%d err=%v", marked, err)
	}
	if _, err := st.DeleteUserNotification(ctx, bob.ID, sysID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Bob 删除 Alice 消息应返回 ErrNotFound，实际: %v", err)
	}
	if unreadAfterDel, err := st.DeleteUserNotification(ctx, alice.ID, sysID); err != nil || unreadAfterDel != 0 {
		t.Fatalf("Alice 删除通知失败: unread=%d err=%v", unreadAfterDel, err)
	}

	// 5. ListUserComments 与 DeleteUserOwnComment（含草稿无死链、状态筛选、他人评论 403 且不误含禁用词、级联删子回复）。
	aliceCmts, err := st.ListUserComments(ctx, domain.UserCommentFilter{UserID: alice.ID, Page: 1, PageSize: 10})
	if err != nil || aliceCmts.Total != 2 {
		t.Fatalf("Alice 评论列表应有 2 条，实际: %+v err=%v", aliceCmts, err)
	}
	if aliceCmts.Items[0].Status != domain.CommentStatusPending || aliceCmts.Items[0].TargetURL != "" {
		t.Fatalf("草稿上的评论不应生成死链 TargetURL: %+v", aliceCmts.Items[0])
	}
	approvedOnly, err := st.ListUserComments(ctx, domain.UserCommentFilter{
		UserID: alice.ID,
		Status: domain.CommentStatusApproved,
		Page:   1, PageSize: 10,
	})
	if err != nil || approvedOnly.Total != 1 || !strings.Contains(approvedOnly.Items[0].TargetURL, "/posts/activity-pub-post.html#comment-") {
		t.Fatalf("已通过评论筛选或链接异常: %+v err=%v", approvedOnly, err)
	}
	if _, err := st.DeleteUserOwnComment(ctx, bob.ID, aliceRoot.ID); !errors.Is(err, domain.ErrForbidden) || strings.Contains(err.Error(), "账号已被禁用") || !strings.Contains(err.Error(), "无权删除他人发表的评论") {
		t.Fatalf("Bob 删除他人评论应返回 ErrForbidden（他人）而非账号禁用错误，实际: %v", err)
	}
	if _, err := st.DeleteUserOwnComment(ctx, alice.ID, 999999); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("删除不存在评论应返回 ErrNotFound，实际: %v", err)
	}
	if deletedRows, err := st.DeleteUserOwnComment(ctx, alice.ID, aliceRoot.ID); err != nil || deletedRows != 2 {
		t.Fatalf("Alice 删除自己根评论应级联删除子回复（共 2 条），实际 deleted=%d err=%v", deletedRows, err)
	}
	if _, err := st.GetCommentByID(ctx, bobReply.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("级联清理后 Bob 子回复应已删除，实际 err=%v", err)
	}

	// 6. 点赞记录查询、账号概览与幂等 UnlikePost（不碰触文章时间戳且不负扣）。
	if _, liked, err := st.TogglePostLike(ctx, alice.ID, pubPost.ID); err != nil || !liked {
		t.Fatalf("Alice 点赞失败: liked=%v err=%v", liked, err)
	}
	summary, err := st.GetUserAccountSummary(ctx, alice.ID)
	if err != nil || summary.TotalNotifications != 1 || summary.UnreadNotifications != 0 || summary.TotalComments != 1 || summary.TotalLikes != 1 {
		t.Fatalf("GetUserAccountSummary 数据不符预期: %+v err=%v", summary, err)
	}
	likedPage, err := st.ListUserLikedPosts(ctx, alice.ID, 1, 10)
	if err != nil || likedPage.Total != 1 || likedPage.Items[0].PostID != pubPost.ID || likedPage.Items[0].CoverImage != "/uploads/2026/11/cover.webp" {
		t.Fatalf("ListUserLikedPosts 结果异常: %+v err=%v", likedPage, err)
	}

	beforePost, err := st.GetPostByID(ctx, pubPost.ID)
	if err != nil {
		t.Fatal(err)
	}
	c1, rem1, err := st.UnlikePost(ctx, alice.ID, pubPost.ID)
	if err != nil || !rem1 || c1.Likes != 0 {
		t.Fatalf("首次 UnlikePost 失败: counts=%+v removed=%v err=%v", c1, rem1, err)
	}
	c2, rem2, err := st.UnlikePost(ctx, alice.ID, pubPost.ID)
	if err != nil || rem2 || c2.Likes != 0 {
		t.Fatalf("重复 UnlikePost 应保持幂等且不扣为负数: counts=%+v removed=%v err=%v", c2, rem2, err)
	}
	afterPost, err := st.GetPostByID(ctx, pubPost.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !afterPost.ContentUpdatedAt.Equal(beforePost.ContentUpdatedAt) || !afterPost.UpdatedAt.Equal(beforePost.UpdatedAt) {
		t.Fatalf("UnlikePost 不得修改文章更新时间")
	}
}

func TestSubcategoriesHierarchyAndParentAggregation(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// 1. 验证 005 迁移已添加 parent_id 列与索引。
	var idxCnt int
	if err := st.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM sqlite_master WHERE type='index' AND name='idx_categories_parent'").Scan(&idxCnt); err != nil {
		t.Fatal(err)
	}
	if idxCnt != 1 {
		t.Fatalf("期望存在索引 idx_categories_parent，实际=%d", idxCnt)
	}

	// 2. 创建一级与二级分类，并校验层级红线。
	catTech := &domain.Category{Name: "技术", Slug: "tech", SortOrder: 1}
	catLife := &domain.Category{Name: "随笔", Slug: "life", SortOrder: 2}
	if err := st.CreateCategory(ctx, catTech); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateCategory(ctx, catLife); err != nil {
		t.Fatal(err)
	}

	catGo := &domain.Category{ParentID: &catTech.ID, Name: "Go 语言", Slug: "go", SortOrder: 1}
	catRust := &domain.Category{ParentID: &catTech.ID, Name: "Rust", Slug: "rust", SortOrder: 2}
	if err := st.CreateCategory(ctx, catGo); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateCategory(ctx, catRust); err != nil {
		t.Fatal(err)
	}

	// 禁止创建三级子分类。
	if err := st.CreateCategory(ctx, &domain.Category{ParentID: &catGo.ID, Name: "Gin", Slug: "gin"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("期望拒绝三级子分类，实际 err=%v", err)
	}
	// 禁止不存在的父分类。
	badParent := int64(99999)
	if err := st.CreateCategory(ctx, &domain.Category{ParentID: &badParent, Name: "Bad", Slug: "bad"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("期望拒绝不存在的父分类，实际 err=%v", err)
	}
	// 禁止自引用。
	if err := st.UpdateCategory(ctx, &domain.Category{ID: catGo.ID, ParentID: &catGo.ID, Name: "Go 语言", Slug: "go"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("期望拒绝自引用，实际 err=%v", err)
	}
	// 禁止已有子分类的一级分类降级为二级分类。
	if err := st.UpdateCategory(ctx, &domain.Category{ID: catTech.ID, ParentID: &catLife.ID, Name: "技术", Slug: "tech"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("期望拒绝将已有子分类的一级分类降级，实际 err=%v", err)
	}

	// 3. 创建文章并验证父分类聚合统计与列表查询。
	now := time.Now().UTC()
	posts := []*domain.Post{
		{Slug: "tech-root", Title: "技术架构总览", CategoryID: &catTech.ID, Status: domain.StatusPublished, PublishedAt: &now},
		{Slug: "go-1", Title: "Go 并发模式", CategoryID: &catGo.ID, Status: domain.StatusPublished, PublishedAt: &now},
		{Slug: "go-2", Title: "Go 内存模型", CategoryID: &catGo.ID, Status: domain.StatusPublished, PublishedAt: &now},
		{Slug: "rust-1", Title: "Rust 所有权", CategoryID: &catRust.ID, Status: domain.StatusPublished, PublishedAt: &now},
		{Slug: "go-draft", Title: "Go 草稿", CategoryID: &catGo.ID, Status: domain.StatusDraft},
	}
	for _, p := range posts {
		if err := st.CreatePost(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
	}

	cats, err := st.ListCategories(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(cats) != 4 {
		t.Fatalf("期望 4 个分类，实际 %d", len(cats))
	}
	// 验证树形前序排序：tech -> go -> rust -> life。
	if cats[0].Slug != "tech" || cats[1].Slug != "go" || cats[2].Slug != "rust" || cats[3].Slug != "life" {
		t.Fatalf("树形前序排列异常: %+v", cats)
	}
	if cats[0].DirectPostCount != 1 || cats[0].PostCount != 4 || cats[0].ChildCount != 2 || len(cats[0].Children) != 2 {
		t.Fatalf("父分类聚合统计异常: %+v", cats[0])
	}
	if cats[1].Parent == nil || cats[1].Parent.Slug != "tech" || cats[1].PostCount != 2 {
		t.Fatalf("子分类父摘要或计数异常: %+v", cats[1])
	}
	if _, err := json.Marshal(cats); err != nil {
		t.Fatalf("分类树序列化 JSON 失败（疑似循环引用）: %v", err)
	}

	// 验证按父分类 ID / Slug 查询聚合全部子分类文章。
	byParentID, err := st.ListPosts(ctx, domain.PostFilter{Status: domain.StatusPublished, CategoryID: &catTech.ID, Page: 1, PageSize: 20})
	if err != nil || byParentID.Total != 4 {
		t.Fatalf("按父分类 ID 筛选应返回 4 篇聚合文章，实际 total=%d err=%v", byParentID.Total, err)
	}
	byParentSlug, err := st.ListPosts(ctx, domain.PostFilter{Status: domain.StatusPublished, CategorySlug: "tech", Page: 1, PageSize: 20})
	if err != nil || byParentSlug.Total != 4 {
		t.Fatalf("按父分类 Slug 筛选应返回 4 篇聚合文章，实际 total=%d err=%v", byParentSlug.Total, err)
	}
	byChildSlug, err := st.ListPosts(ctx, domain.PostFilter{Status: domain.StatusPublished, CategorySlug: "go", Page: 1, PageSize: 20})
	if err != nil || byChildSlug.Total != 2 {
		t.Fatalf("按子分类 Slug 筛选应仅返回 2 篇文章，实际 total=%d err=%v", byChildSlug.Total, err)
	}
	for _, p := range byChildSlug.Items {
		if p.Category == nil || p.Category.Parent == nil || p.Category.Parent.Slug != "tech" {
			t.Fatalf("hydratePosts 未回填父分类信息: %+v", p.Category)
		}
	}

	// 4. 删除父分类后，子分类自动提升为一级分类且子分类文章不丢失。
	if err := st.DeleteCategory(ctx, catTech.ID); err != nil {
		t.Fatal(err)
	}
	goAfter, err := st.GetCategoryByID(ctx, catGo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if goAfter.ParentID != nil || goAfter.Parent != nil || goAfter.PostCount != 2 {
		t.Fatalf("删除父分类后子分类应自动提升为一级并保留文章数，实际: %+v", goAfter)
	}
}

func TestStore_RejectReservedSlugsOnPostAndPageSave(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	err := st.CreatePost(ctx, &domain.Post{
		Slug:        "index",
		Title:       "冲突文章",
		ContentMD:   "正文",
		ContentHTML: "<p>正文</p>",
		Status:      domain.StatusPublished,
	}, nil)
	if !errors.Is(err, domain.ErrReservedSlug) {
		t.Fatalf("CreatePost 使用保留字 index 期望 ErrReservedSlug，实际: %v", err)
	}

	err = st.CreatePage(ctx, &domain.Page{
		Slug:        "archives",
		Title:       "冲突独立页",
		ContentMD:   "正文",
		ContentHTML: "<p>正文</p>",
		Status:      domain.StatusPublished,
	})
	if !errors.Is(err, domain.ErrReservedSlug) {
		t.Fatalf("CreatePage 使用保留字 archives 期望 ErrReservedSlug，实际: %v", err)
	}
}

func TestStore_RejectUnsafeURLsInLinksCoversAndSettings(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	if err := st.CreateLink(ctx, &domain.Link{Name: "Bad", URL: "javascript:alert(1)"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("CreateLink 非法 URL 期望 ErrValidation，实际: %v", err)
	}
	if err := st.CreateLink(ctx, &domain.Link{Name: "BadAvatar", URL: "https://example.com", Avatar: "data:text/html,<script>"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("CreateLink 非法 Avatar 期望 ErrValidation，实际: %v", err)
	}

	if err := st.CreatePost(ctx, &domain.Post{
		Slug:        "bad-cover-post",
		Title:       "封面校验",
		ContentMD:   "正文",
		ContentHTML: "<p>正文</p>",
		CoverImages: []domain.CoverImage{{URL: "javascript:alert(1)"}},
	}, nil); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("CreatePost 非法 CoverImages 期望 ErrValidation，实际: %v", err)
	}

	for _, bad := range []map[string]string{
		{domain.SettingSiteLogo: "javascript:alert(1)"},
		{domain.SettingPostsPerPage: "999"},
		{domain.SettingAuthorSameAs: `["javascript:evil()"]`},
	} {
		if err := st.SetSettings(ctx, bad); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("SetSettings(%v) 期望 ErrValidation，实际: %v", bad, err)
		}
	}
}

func TestUpsertRedirectTx_PreservesExistingForwardChainAnd308(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	mustUpsertRedirect(t, ctx, st, "/b", "/c", 301)
	mustUpsertRedirect(t, ctx, st, "/a", "/b", 301)
	mustUpsertRedirect(t, ctx, st, "/perm-old", "/perm-new", 308)

	rules, err := st.ListRedirects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byFrom := make(map[string]domain.Redirect, len(rules))
	for _, r := range rules {
		byFrom[r.FromPath] = r
	}
	if byFrom["/b/"].ToPath != "/c/" || byFrom["/a/"].ToPath != "/c/" {
		t.Fatalf("新增 A->B 不得删除既有 B->C 并应扁平化为 A->C, B->C，实际: %+v", rules)
	}
	if byFrom["/perm-old/"].ToPath != "/perm-new/" || byFrom["/perm-old/"].StatusCode != 308 {
		t.Fatalf("308 状态码应被完整保留，实际: %+v", byFrom["/perm-old/"])
	}
}

func TestAssembleCategoryHierarchy_CycleAndThreeLevelFallback(t *testing.T) {
	p1 := int64(1)
	p2 := int64(2)
	p4 := int64(4)
	p5 := int64(5)
	got := assembleCategoryHierarchy([]domain.Category{
		{ID: 1, Name: "R1", Slug: "r1"},
		{ID: 2, Name: "C1", Slug: "c1", ParentID: &p1},
		{ID: 3, Name: "Grand", Slug: "grand", ParentID: &p2},
		{ID: 4, Name: "CycleA", Slug: "cycle-a", ParentID: &p5},
		{ID: 5, Name: "CycleB", Slug: "cycle-b", ParentID: &p4},
	})
	if len(got) != 5 {
		t.Fatalf("环路或三级异常数据应全部兜底输出不丢失，实际 len=%d: %+v", len(got), got)
	}
}

func TestUpdatePost_FirstPublishAlignsTimestampAndNoopFlags(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	oldTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	p := &domain.Post{
		Slug:             "draft-to-pub-ts",
		Title:            "草稿首发布",
		ContentMD:        "正文",
		ContentHTML:      "<p>正文</p>",
		Status:           domain.StatusDraft,
		ContentUpdatedAt: oldTime,
	}
	if err := st.CreatePost(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.writeDB.ExecContext(ctx, "UPDATE posts SET content_updated_at = ? WHERE id = ?", formatTime(oldTime), p.ID); err != nil {
		t.Fatal(err)
	}

	p.Status = domain.StatusPublished
	p.ContentUpdatedAt = oldTime
	if _, err := st.UpdatePost(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	if !p.ContentUpdatedAt.After(oldTime) {
		t.Fatalf("草稿首次发布应推进 content_updated_at，实际=%v old=%v", p.ContentUpdatedAt, oldTime)
	}

	// 无变化的 UpdatePostFlags 不应推进 updated_at。
	beforeFlags, err := st.GetPostByID(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	_, afterNoop, err := st.UpdatePostFlags(ctx, p.ID, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !afterNoop.UpdatedAt.Equal(beforeFlags.UpdatedAt) {
		t.Fatalf("无变化 UpdatePostFlags 不应推进 updated_at: before=%v after=%v", beforeFlags.UpdatedAt, afterNoop.UpdatedAt)
	}
}

func TestUpdatePage_WithdrawToDraftClearsRedirects(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	mustUpsertRedirect(t, ctx, st, "/unrelated-old/", "/unrelated-new/", 301)

	// 场景 1：已发布独立页改名生成 301 后直接撤回草稿（Slug 不变）。
	p1 := &domain.Page{
		Slug:     "terms-v1",
		Title:    "服务条款",
		Template: domain.PageTemplatePage,
		Status:   domain.StatusPublished,
	}
	if err := st.CreatePage(ctx, p1); err != nil {
		t.Fatal(err)
	}
	p1.Slug = "terms-v2"
	if _, err := st.UpdatePage(ctx, p1); err != nil {
		t.Fatal(err)
	}
	rmap := mustRedirectMap(t, ctx, st)
	if rmap["/terms-v1/"] != "/terms-v2/" {
		t.Fatalf("撤回前应存在 /terms-v1/ -> /terms-v2/ 重定向: %+v", rmap)
	}
	p1.Status = domain.StatusDraft
	if _, err := st.UpdatePage(ctx, p1); err != nil {
		t.Fatal(err)
	}
	rmap = mustRedirectMap(t, ctx, st)
	if _, exists := rmap["/terms-v1/"]; exists {
		t.Fatalf("独立页同路径撤回草稿后重定向未清理: %+v", rmap)
	}

	// 场景 2：已发布独立页改名并同时撤回为草稿，应同时清理指向 oldPage.URLPath() 与 page.URLPath() 的重定向。
	p2 := &domain.Page{
		Slug:     "policy-v1",
		Title:    "隐私政策",
		Template: domain.PageTemplatePage,
		Status:   domain.StatusPublished,
	}
	if err := st.CreatePage(ctx, p2); err != nil {
		t.Fatal(err)
	}
	p2.Slug = "policy-v2"
	if _, err := st.UpdatePage(ctx, p2); err != nil {
		t.Fatal(err)
	}
	mustUpsertRedirect(t, ctx, st, "/policy-alias/", "/policy-v3/", 301)
	p2.Slug = "policy-v3"
	p2.Status = domain.StatusDraft
	if _, err := st.UpdatePage(ctx, p2); err != nil {
		t.Fatal(err)
	}
	rmap = mustRedirectMap(t, ctx, st)
	if _, exists := rmap["/policy-v1/"]; exists {
		t.Fatalf("独立页改名并撤回草稿后指向旧路径的重定向未清理: %+v", rmap)
	}
	if _, exists := rmap["/policy-alias/"]; exists {
		t.Fatalf("独立页改名并撤回草稿后指向新路径的重定向未清理: %+v", rmap)
	}
	if rmap["/unrelated-old/"] != "/unrelated-new/" {
		t.Fatalf("独立页撤回草稿不应误删无关重定向: %+v", rmap)
	}
}
