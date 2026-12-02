package ssg

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"

	"zblog/internal/config"
	"zblog/internal/domain"
	"zblog/internal/renderer"
	"zblog/internal/storage/sqlite"
)

// fakeRenderer 为 SSG 单元测试提供确定性、轻量的模板与资产渲染实现。
type fakeRenderer struct {
	mu           sync.RWMutex
	version      string
	delay        time.Duration
	assets       domain.AssetManifest
	lastHome     *domain.HomePageData
	lastPostByID map[int64]domain.PostPageData
	lastList     *domain.ListPageData
	lastArchives *domain.ArchivesPageData
	lastLinks    *domain.LinksPageData
}

func newFakeRenderer(version string) *fakeRenderer {
	css := []byte("body{margin:0;color:#303133}")
	js := []byte("console.log('zblog');")
	commentsJS := []byte("console.log('zblog-comments');")
	return &fakeRenderer{
		version:      version,
		lastPostByID: make(map[int64]domain.PostPageData),
		assets: domain.AssetManifest{
			StyleCSS:  "/assets/style.a1b2c3d4.css",
			AppJS:     "/assets/app.11223344.js",
			HomeJS:    "/assets/home.55667788.js",
			PostJS:    "/assets/post.99aabbcc.js",
			SpriteSVG: "/assets/sprite.ddeeff00.svg",
			Files: []domain.AssetFile{
				{Name: "style.css", HashedName: "style.a1b2c3d4.css", URLPath: "/assets/style.a1b2c3d4.css", Content: css},
				{Name: "app.js", HashedName: "app.11223344.js", URLPath: "/assets/app.11223344.js", Content: js},
				{Name: "comments.js", HashedName: "comments.aabbccdd.js", URLPath: "/assets/comments.aabbccdd.js", Content: commentsJS},
			},
		},
	}
}

func (r *fakeRenderer) AssetManifest() domain.AssetManifest { return r.assets }

func (r *fakeRenderer) TemplateVersion() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.version
}

func (r *fakeRenderer) SetVersion(v string) {
	r.mu.Lock()
	r.version = v
	r.mu.Unlock()
}

func (r *fakeRenderer) SetDelay(d time.Duration) {
	r.mu.Lock()
	r.delay = d
	r.mu.Unlock()
}

func (r *fakeRenderer) sleepIfNeeded() {
	r.mu.RLock()
	d := r.delay
	r.mu.RUnlock()
	if d > 0 {
		time.Sleep(d)
	}
}

func (r *fakeRenderer) RenderHome(w io.Writer, data domain.HomePageData) error {
	r.sleepIfNeeded()
	if data.Pagination.CurrentPage == 1 {
		r.mu.Lock()
		cp := data
		r.lastHome = &cp
		r.mu.Unlock()
	}
	_, err := fmt.Fprintf(w, "<!doctype html><html data-theme=\"light\"><head><title>%s</title><meta name=\"robots\" content=\"%s\"><link rel=\"canonical\" href=\"%s\"></head><body><h1>%s</h1><p>page=%d/%d posts=%d carousel=%d featured=%d isHome=%v navItems=%d showHero=%v heroImage=%s foundedAt=%s</p></body></html>",
		data.Meta.Title, data.Meta.Robots, data.Meta.Canonical, data.Site.SiteTitle,
		data.Pagination.CurrentPage, data.Pagination.TotalPages, len(data.Posts),
		len(data.CarouselPosts), len(data.FeaturedPosts), data.Meta.IsHome,
		len(data.Site.NavItems), data.Site.ShowHero, data.Site.HeroImage, data.Site.SiteFoundedAt,
	)
	return err
}

func (r *fakeRenderer) RenderPost(w io.Writer, data domain.PostPageData) error {
	r.sleepIfNeeded()
	r.mu.Lock()
	r.lastPostByID[data.Post.ID] = data
	r.mu.Unlock()
	var prevSlug, nextSlug string
	if data.PrevPost != nil {
		prevSlug = data.PrevPost.Slug
	}
	if data.NextPost != nil {
		nextSlug = data.NextPost.Slug
	}
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title><meta name=\"description\" content=\"%s\"><meta name=\"robots\" content=\"%s\"><link rel=\"canonical\" href=\"%s\"></head><body><h1>%s</h1><article>%s</article><nav data-prev=\"%s\" data-next=\"%s\" data-related=\"%d\"></nav></body></html>",
		data.Meta.Title, data.Meta.Description, data.Meta.Robots, data.Meta.Canonical,
		data.Post.Title, data.Post.ContentHTML, prevSlug, nextSlug, len(data.RelatedPosts),
	)
	return err
}

func (r *fakeRenderer) RenderList(w io.Writer, data domain.ListPageData) error {
	r.mu.Lock()
	cp := data
	r.lastList = &cp
	r.mu.Unlock()
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title><meta name=\"robots\" content=\"%s\"><link rel=\"canonical\" href=\"%s\"></head><body><h1>%s</h1><p>kind=%s page=%d count=%d</p></body></html>",
		data.Meta.Title, data.Meta.Robots, data.Meta.Canonical, data.Heading, data.Kind, data.Pagination.CurrentPage, len(data.Posts),
	)
	return err
}

func (r *fakeRenderer) RenderArchives(w io.Writer, data domain.ArchivesPageData) error {
	r.mu.Lock()
	cp := data
	r.lastArchives = &cp
	r.mu.Unlock()
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title><meta name=\"robots\" content=\"%s\"></head><body><h1>归档</h1><p>total=%d groups=%d</p></body></html>",
		data.Meta.Title, data.Meta.Robots, data.TotalPosts, len(data.Groups),
	)
	return err
}

func (r *fakeRenderer) RenderPage(w io.Writer, data domain.StaticPageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title><meta name=\"robots\" content=\"%s\"></head><body><h1>%s</h1><div>%s</div></body></html>",
		data.Meta.Title, data.Meta.Robots, data.Page.Title, data.Page.ContentHTML,
	)
	return err
}

func (r *fakeRenderer) RenderLinks(w io.Writer, data domain.LinksPageData) error {
	r.mu.Lock()
	cp := data
	r.lastLinks = &cp
	r.mu.Unlock()
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title><meta name=\"robots\" content=\"%s\"></head><body><h1>%s</h1><p>links=%d navItems=%d</p></body></html>",
		data.Meta.Title, data.Meta.Robots, data.Page.Title, len(data.Links), len(data.Site.NavItems),
	)
	return err
}

func (r *fakeRenderer) RenderSearch(w io.Writer, data domain.SearchPageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title><meta name=\"robots\" content=\"%s\"></head><body><h1>搜索</h1></body></html>",
		data.Meta.Title, data.Meta.Robots,
	)
	return err
}

func (r *fakeRenderer) RenderAccount(w io.Writer, data domain.AccountPageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title><meta name=\"robots\" content=\"%s\"></head><body><h1>个人中心</h1></body></html>",
		data.Meta.Title, data.Meta.Robots,
	)
	return err
}

func (r *fakeRenderer) RenderNotFound(w io.Writer, data domain.NotFoundPageData) error {
	_, err := fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title><meta name=\"robots\" content=\"%s\"></head><body><h1>404</h1></body></html>",
		data.Meta.Title, data.Meta.Robots,
	)
	return err
}

type fakeIndexNow struct {
	mu   sync.Mutex
	urls []string
}

func (n *fakeIndexNow) Notify(urls ...string) {
	n.mu.Lock()
	n.urls = append(n.urls, urls...)
	n.mu.Unlock()
}

func (n *fakeIndexNow) Shutdown(context.Context) error { return nil }

func (n *fakeIndexNow) Snapshot() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]string, len(n.urls))
	copy(out, n.urls)
	return out
}

func newTestEnv(t *testing.T, adminPath, indexNowKey string) (*config.Config, *sqlite.Store, *fakeRenderer, *fakeIndexNow) {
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
		case "ZBLOG_INDEXNOW_KEY":
			return indexNowKey, true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("加载测试配置失败: %v", err)
	}
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatalf("初始化目录失败: %v", err)
	}
	store, err := sqlite.Open(context.Background(), cfg.DBPath())
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return cfg, store, newFakeRenderer("tpl-v1"), &fakeIndexNow{}
}

func mustGunzip(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 .gz 文件失败 %s: %v", path, err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("创建 gzip reader 失败 %s: %v", path, err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("解压 .gz 失败 %s: %v", path, err)
	}
	return out
}

func mustUnbrotli(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 .br 文件失败 %s: %v", path, err)
	}
	out, err := io.ReadAll(brotli.NewReader(bytes.NewReader(raw)))
	if err != nil {
		t.Fatalf("解压 .br 失败 %s: %v", path, err)
	}
	return out
}

func seedBlogData(t *testing.T, store *sqlite.Store) (catGo *domain.Category, tagRich *domain.Tag, tagThin *domain.Tag) {
	t.Helper()
	ctx := context.Background()
	if err := store.SetSettings(ctx, map[string]string{
		domain.SettingSiteTitle:        "测试博客",
		domain.SettingSiteSubtitle:     "静态与速度",
		domain.SettingPostsPerPage:     "2",
		domain.SettingTagIndexMinPosts: "3",
	}); err != nil {
		t.Fatalf("写入站点设置失败: %v", err)
	}

	catGo = &domain.Category{Name: "Go 语言", Slug: "go", Description: "Go 实战", SortOrder: 1}
	if err := store.CreateCategory(ctx, catGo); err != nil {
		t.Fatalf("创建分类失败: %v", err)
	}
	catEmpty := &domain.Category{Name: "空分类", Slug: "empty-cat", SortOrder: 2}
	if err := store.CreateCategory(ctx, catEmpty); err != nil {
		t.Fatalf("创建空分类失败: %v", err)
	}

	var err error
	tagRich, err = store.UpsertTagByName(ctx, "Golang", "golang")
	if err != nil {
		t.Fatalf("创建标签失败: %v", err)
	}
	tagThin, err = store.UpsertTagByName(ctx, "冷门标签", "thin-tag")
	if err != nil {
		t.Fatalf("创建冷门标签失败: %v", err)
	}

	baseTime := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 3; i++ {
		pub := baseTime.Add(time.Duration(i) * 24 * time.Hour)
		catID := catGo.ID
		tagIDs := []int64{tagRich.ID}
		if i == 1 {
			tagIDs = append(tagIDs, tagThin.ID)
		}
		p := &domain.Post{
			Slug:             fmt.Sprintf("post-%d", i),
			Title:            fmt.Sprintf("文章 %d", i),
			ContentMD:        fmt.Sprintf("这是第 %d 篇文章的正文内容。", i),
			ContentHTML:      fmt.Sprintf("<p>这是第 %d 篇文章的正文内容。</p>", i),
			Summary:          fmt.Sprintf("第 %d 篇摘要", i),
			CategoryID:       &catID,
			Status:           domain.StatusPublished,
			IsCarousel:       i == 3,
			IsFeatured:       i >= 2,
			CoverImages:      []domain.CoverImage{{URL: "/uploads/2026/11/cover.webp", Width: 1200, Height: 630, Alt: "封面"}},
			PublishedAt:      &pub,
			ContentUpdatedAt: pub.Add(time.Hour),
		}
		if err := store.CreatePost(ctx, p, tagIDs); err != nil {
			t.Fatalf("创建文章 %d 失败: %v", i, err)
		}
	}

	// 额外创建一篇草稿（绝对不可出现在静态页面或 Sitemap 中）。
	draft := &domain.Post{
		Slug:        "secret-draft",
		Title:       "未发布草稿",
		ContentMD:   "草稿内容",
		ContentHTML: "<p>草稿内容</p>",
		Status:      domain.StatusDraft,
	}
	if err := store.CreatePost(ctx, draft, nil); err != nil {
		t.Fatalf("创建草稿失败: %v", err)
	}

	// 独立页与友链页。
	about := &domain.Page{
		Slug:        "about",
		Title:       "关于我",
		ContentHTML: "<p>关于页内容</p>",
		Template:    domain.PageTemplatePage,
		Status:      domain.StatusPublished,
		ShowInNav:   true,
	}
	if err := store.CreatePage(ctx, about); err != nil {
		t.Fatalf("创建关于页失败: %v", err)
	}
	linksPage := &domain.Page{
		Slug:        "links",
		Title:       "友情链接",
		ContentHTML: "<p>欢迎互链</p>",
		Template:    domain.PageTemplateLinks,
		Status:      domain.StatusPublished,
		ShowInNav:   true,
	}
	if err := store.CreatePage(ctx, linksPage); err != nil {
		t.Fatalf("创建友链页失败: %v", err)
	}
	if err := store.CreateLink(ctx, &domain.Link{Name: "友站", URL: "https://friend.example.com", IsActive: true}); err != nil {
		t.Fatalf("创建友链失败: %v", err)
	}
	return catGo, tagRich, tagThin
}

func TestFullBuild_SEOArtifacts_RobotsHiddenAdmin_AndPrecompression(t *testing.T) {
	indexNowKey := "zblog-indexnow-key-1234567890abcdef"
	cfg, store, renderer, notifier := newTestEnv(t, "/studio-x9k", indexNowKey)
	seedBlogData(t, store)

	eng := NewEngine(cfg, store, renderer, notifier, WithPruneDelay(10*time.Millisecond))
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	ctx := context.Background()
	if err := eng.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("初始全量构建失败: %v", err)
	}

	activeRoot := eng.ActiveReleaseRoot()
	if activeRoot == "" {
		t.Fatal("ActiveReleaseRoot 不应为空")
	}

	// 1. 验证 www/current 必须是相对软链（releases/build-...）。
	linkTarget, err := os.Readlink(cfg.CurrentLinkPath())
	if err != nil {
		t.Fatalf("读取 current 软链失败: %v", err)
	}
	if filepath.IsAbs(linkTarget) || !strings.HasPrefix(linkTarget, "releases"+string(os.PathSeparator)) {
		t.Fatalf("www/current 必须为相对路径软链，实际为 %q", linkTarget)
	}

	// 2. 验证核心产物及 .gz/.br 预压缩字节一致性。
	for _, rel := range []string{
		"index.html",
		"page/2/index.html",
		"posts/post-1.html",
		"posts/post-3.html",
		"categories/go/index.html",
		"tags/golang/index.html",
		"tags/thin-tag/index.html",
		"archives/index.html",
		"about/index.html",
		"links/index.html",
		"search/index.html",
		"account/index.html",
		"account/settings/index.html",
		"404.html",
		"assets/style.a1b2c3d4.css",
		"search-index.json",
		"sitemap.xml",
		"rss.xml",
		"atom.xml",
		"robots.txt",
		indexNowKey + ".txt",
	} {
		full := filepath.Join(activeRoot, filepath.FromSlash(rel))
		raw, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("缺少静态产物 %s: %v", rel, err)
		}
		if got := mustGunzip(t, full+".gz"); !bytes.Equal(raw, got) {
			t.Fatalf("产物 %s 的 .gz 解压内容与原文不一致", rel)
		}
		if got := mustUnbrotli(t, full+".br"); !bytes.Equal(raw, got) {
			t.Fatalf("产物 %s 的 .br 解压内容与原文不一致", rel)
		}
	}

	// 草稿绝不可生成静态文件。
	if _, err := os.Stat(filepath.Join(activeRoot, "posts", "secret-draft.html")); !os.IsNotExist(err) {
		t.Fatal("草稿文章不应生成静态页")
	}

	// 3. 验证 Sitemap 严格排除 noindex 页面（分页、薄标签、空分类、搜索、404、草稿）。
	sitemapRaw, err := os.ReadFile(filepath.Join(activeRoot, "sitemap.xml"))
	if err != nil {
		t.Fatalf("读取 sitemap.xml 失败: %v", err)
	}
	var parsed xmlURLSet
	if err := xml.Unmarshal(sitemapRaw, &parsed); err != nil {
		t.Fatalf("sitemap.xml 不是合法 XML: %v", err)
	}
	locs := make(map[string]string, len(parsed.URLs))
	for _, u := range parsed.URLs {
		locs[u.Loc] = u.LastMod
	}
	for _, mustHave := range []string{
		"https://blog.example.com/",
		"https://blog.example.com/posts/post-1.html",
		"https://blog.example.com/posts/post-3.html",
		"https://blog.example.com/categories/go/",
		"https://blog.example.com/tags/golang/",
		"https://blog.example.com/archives/",
		"https://blog.example.com/about/",
		"https://blog.example.com/links/",
	} {
		if _, ok := locs[mustHave]; !ok {
			t.Errorf("sitemap.xml 缺失应收录的 URL: %s", mustHave)
		}
	}
	for _, mustNotHave := range []string{
		"https://blog.example.com/page/2/",
		"https://blog.example.com/tags/thin-tag/",
		"https://blog.example.com/categories/empty-cat/",
		"https://blog.example.com/search/",
		"https://blog.example.com/account/",
		"https://blog.example.com/404.html",
		"https://blog.example.com/posts/secret-draft.html",
	} {
		if _, ok := locs[mustNotHave]; ok {
			t.Errorf("sitemap.xml 不应包含 noindex/草稿/空分类 URL: %s", mustNotHave)
		}
	}

	// 验证薄标签与第 2 页 HTML 中 robots 为 noindex, follow。
	thinTagHTML, _ := os.ReadFile(filepath.Join(activeRoot, "tags/thin-tag/index.html"))
	if !strings.Contains(string(thinTagHTML), `content="noindex, follow"`) {
		t.Errorf("文章数低于阈值的标签页必须标记 noindex, follow，实际: %s", string(thinTagHTML))
	}
	page2HTML, _ := os.ReadFile(filepath.Join(activeRoot, "page/2/index.html"))
	if !strings.Contains(string(page2HTML), `content="noindex, follow"`) || !strings.Contains(string(page2HTML), `href="https://blog.example.com/page/2/"`) {
		t.Errorf("首页第 2 页应为 noindex, follow 且 canonical 指向自身，实际: %s", string(page2HTML))
	}

	// 4. 验证隐蔽后台路径 /studio-x9k 绝不写入 robots.txt。
	robotsRaw, _ := os.ReadFile(filepath.Join(activeRoot, "robots.txt"))
	robotsText := string(robotsRaw)
	if strings.Contains(robotsText, "studio-x9k") || strings.Contains(robotsText, "/admin/") {
		t.Fatalf("自定义隐蔽后台路径绝不可泄露至 robots.txt，实际:\n%s", robotsText)
	}
	if !strings.Contains(robotsText, "Disallow: /account/") {
		t.Fatalf("robots.txt 缺少 Disallow: /account/:\n%s", robotsText)
	}
	if !strings.Contains(robotsText, "Sitemap: https://blog.example.com/sitemap.xml") {
		t.Fatalf("robots.txt 缺少 Sitemap 声明:\n%s", robotsText)
	}

	// 5. 验证 IndexNow 密钥文件内容精确等于密钥。
	keyRaw, _ := os.ReadFile(filepath.Join(activeRoot, indexNowKey+".txt"))
	if string(keyRaw) != indexNowKey {
		t.Fatalf("IndexNow 密钥文件内容不匹配: got %q", string(keyRaw))
	}

	// 6. 验证 /search-index.json 结构与条目数。
	var searchItems []domain.SearchIndexItem
	searchRaw, _ := os.ReadFile(filepath.Join(activeRoot, "search-index.json"))
	if err := json.Unmarshal(searchRaw, &searchItems); err != nil {
		t.Fatalf("解析 search-index.json 失败: %v", err)
	}
	if len(searchItems) != 3 {
		t.Fatalf("search-index.json 应含 3 篇已发布文章，实际 %d", len(searchItems))
	}
}

func TestRobotsTxt_DefaultAdminPathIncluded(t *testing.T) {
	cfg, store, renderer, _ := newTestEnv(t, "/admin", "")
	eng := NewEngine(cfg, store, renderer, nil)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	if err := eng.EnsureInitialBuild(context.Background()); err != nil {
		t.Fatalf("初始构建失败: %v", err)
	}
	robotsRaw, err := os.ReadFile(filepath.Join(eng.ActiveReleaseRoot(), "robots.txt"))
	if err != nil {
		t.Fatalf("读取 robots.txt 失败: %v", err)
	}
	if !strings.Contains(string(robotsRaw), "Disallow: /admin/") {
		t.Fatalf("默认 /admin 路径应在 robots.txt 声明 Disallow: /admin/，实际:\n%s", string(robotsRaw))
	}
}

func TestSitemapSharding(t *testing.T) {
	oldLimit := maxSitemapURLs
	maxSitemapURLs = 2
	t.Cleanup(func() { maxSitemapURLs = oldLimit })

	entries := []sitemapEntry{
		{Loc: "https://blog.example.com/", LastMod: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{Loc: "https://blog.example.com/posts/a.html", LastMod: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)},
		{Loc: "https://blog.example.com/posts/b.html", LastMod: time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)},
		{Loc: "https://blog.example.com/posts/c.html", LastMod: time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)},
		{Loc: "https://blog.example.com/archives/", LastMod: time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)},
	}
	files, err := buildSitemapFiles("https://blog.example.com", entries)
	if err != nil {
		t.Fatalf("生成分片 Sitemap 失败: %v", err)
	}
	if len(files) != 4 { // sitemap.xml + sitemap-1/2/3.xml
		t.Fatalf("期望 4 个 Sitemap 文件，实际 %d", len(files))
	}
	var idx xmlSitemapIndex
	if err := xml.Unmarshal(files["sitemap.xml"], &idx); err != nil {
		t.Fatalf("解析 sitemapindex 失败: %v", err)
	}
	if len(idx.Sitemaps) != 3 {
		t.Fatalf("期望 3 个分片条目，实际 %d", len(idx.Sitemaps))
	}
}

func TestCanUsePatchBuild_EffectiveSummaryGuard(t *testing.T) {
	pub := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	catID := int64(1)
	base := &domain.Post{
		ID:          1,
		Slug:        "hello",
		Title:       "标题",
		ContentHTML: "<p>第一段内容不变。</p><p>第二段内容。</p>",
		Summary:     "固定自定义摘要",
		CardMode:    domain.CardModeDefault,
		CategoryID:  &catID,
		Tags:        []domain.Tag{{ID: 1, Name: "Go"}},
		Status:      domain.StatusPublished,
		PublishedAt: &pub,
	}

	// 1. 有自定义摘要，仅改正文与 SEO 描述 → 允许 L1 Patch。
	sameSummary := *base
	sameSummary.ContentHTML = "<p>改写全部正文</p>"
	sameSummary.SEODescription = "新 SEO 描述"
	if !CanUsePatchBuild(base, &sameSummary) {
		t.Fatal("自定义摘要未变且仅改正文/SEO 应允许 L1 Patch")
	}

	// 2. 无自定义摘要且首段改动导致 EffectiveSummary 变化 → 必须升级 L2。
	autoOld := *base
	autoOld.Summary = ""
	autoNew := autoOld
	autoNew.ContentHTML = "<p>完全不同的首段文字导致生效摘要变更。</p>"
	if CanUsePatchBuild(&autoOld, &autoNew) {
		t.Fatal("summary 为空且正文首段变化导致生效摘要改变，必须拒绝 L1 Patch 升级 L2")
	}

	// 3. 改标题 → 必须升级 L2。
	titleChanged := *base
	titleChanged.Title = "新标题"
	if CanUsePatchBuild(base, &titleChanged) {
		t.Fatal("标题变更必须拒绝 L1 Patch")
	}
}

func TestL1PatchBuild_InPlaceUpdateAndAtomicity(t *testing.T) {
	indexNowKey := "zblog-indexnow-key-1234567890abcdef"
	cfg, store, renderer, notifier := newTestEnv(t, "/admin", indexNowKey)
	seedBlogData(t, store)

	eng := NewEngine(cfg, store, renderer, notifier)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	ctx := context.Background()
	if err := eng.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("初始构建失败: %v", err)
	}
	initialRelease := eng.ActiveReleaseRoot()

	// 仅修改 post-1 的正文与 SEO 描述（保持 summary 与其他元数据不变）。
	post1, err := store.GetPostBySlug(ctx, "post-1")
	if err != nil {
		t.Fatalf("查询 post-1 失败: %v", err)
	}
	oldSnap := *post1
	post1.ContentHTML = "<p>L1 增量更新后的全新正文内容！</p>"
	post1.SEODescription = "L1 增量更新后的描述"
	var tagIDs []int64
	for _, tg := range post1.Tags {
		tagIDs = append(tagIDs, tg.ID)
	}
	if _, err := store.UpdatePost(ctx, post1, tagIDs); err != nil {
		t.Fatalf("更新 post-1 失败: %v", err)
	}
	if !CanUsePatchBuild(&oldSnap, post1) {
		t.Fatal("预期允许 L1 Patch")
	}

	if err := eng.TriggerAndWait(ctx, domain.BuildEvent{
		Kind:     domain.BuildKindPatch,
		PostSlug: "post-1",
		Reason:   "unit-test-patch",
	}, 5*time.Second); err != nil {
		t.Fatalf("L1 Patch 失败: %v", err)
	}

	// L1 Patch 原地刷新，活跃 release 目录不切换。
	if eng.ActiveReleaseRoot() != initialRelease {
		t.Fatalf("L1 Patch 不应切换 release 目录: before=%s after=%s", initialRelease, eng.ActiveReleaseRoot())
	}
	if st := eng.Status(); st.LastKind != domain.BuildKindPatch {
		t.Fatalf("期望 LastKind=patch，实际 %s", st.LastKind)
	}

	// 校验三元组原文件、.gz、.br 均更新为新内容且 ModTime 合法。
	target := filepath.Join(initialRelease, "posts", "post-1.html")
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("读取更新后的文章 HTML 失败: %v", err)
	}
	if !strings.Contains(string(raw), "L1 增量更新后的全新正文内容！") {
		t.Fatalf("文章 HTML 未包含新正文: %s", string(raw))
	}
	if !bytes.Equal(raw, mustGunzip(t, target+".gz")) {
		t.Fatal("L1 Patch 后 .gz 与原 HTML 不一致")
	}
	if !bytes.Equal(raw, mustUnbrotli(t, target+".br")) {
		t.Fatal("L1 Patch 后 .br 与原 HTML 不一致")
	}
	rawInfo, _ := os.Stat(target)
	brInfo, _ := os.Stat(target + ".br")
	gzInfo, _ := os.Stat(target + ".gz")
	if brInfo.ModTime().Before(rawInfo.ModTime()) || gzInfo.ModTime().Before(rawInfo.ModTime()) {
		t.Fatalf("伴生文件 ModTime 不得早于原文件: raw=%v gz=%v br=%v", rawInfo.ModTime(), gzInfo.ModTime(), brInfo.ModTime())
	}

	// 验证 IndexNow 收到文章变更通知。
	pushed := notifier.Snapshot()
	found := false
	for _, u := range pushed {
		if u == "https://blog.example.com/posts/post-1.html" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("IndexNow 应收到 post-1 的推送，实际: %v", pushed)
	}
}

func TestCoalescer_MergesPatchesAndUpgradesToFull_AndPrunesOldReleases(t *testing.T) {
	cfg, store, renderer, notifier := newTestEnv(t, "/admin", "zblog-indexnow-key-1234567890abcdef")
	seedBlogData(t, store)

	eng := NewEngine(cfg, store, renderer, notifier, WithPruneDelay(20*time.Millisecond))
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	ctx := context.Background()
	if err := eng.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("初始构建失败: %v", err)
	}

	// 注入渲染延时，使后续事件在队列中排队并触发合并器。
	renderer.SetDelay(20 * time.Millisecond)

	var wg sync.WaitGroup
	errs := make(chan error, 3)

	// 先触发一个 Full 构建占据 Worker。
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs <- eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindFull, Reason: "first"}, 5*time.Second)
	}()
	time.Sleep(15 * time.Millisecond)

	// 在首个构建进行期间投入两个不同文章的 Patch，应合并并升级为 1 次 L2 Full。
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs <- eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindPatch, PostSlug: "post-1", ChangedURLs: []string{"/posts/post-1.html"}}, 5*time.Second)
	}()
	go func() {
		defer wg.Done()
		errs <- eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindPatch, PostSlug: "post-2", ChangedURLs: []string{"/posts/post-2.html"}}, 5*time.Second)
	}()

	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("并发合并构建失败: %v", err)
		}
	}

	st := eng.Status()
	if st.LastKind != domain.BuildKindFull {
		t.Fatalf("多篇不同 Patch 合并后应升级为 Full，实际 %s", st.LastKind)
	}
	// 初始构建 1 次 + 首个 Full 1 次 + 合并后的 Full 1 次 = 最多 3 次（不会跑 4 次）。
	if st.TotalBuilds > 3 {
		t.Fatalf("事件未正确合并，TotalBuilds=%d", st.TotalBuilds)
	}

	// 再执行一次 Full，验证历史 release 延迟清理只保留最近 2 个。
	renderer.SetDelay(0)
	if err := eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindFull, Reason: "fourth"}, 5*time.Second); err != nil {
		t.Fatalf("第 4 次构建失败: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var entries []os.DirEntry
	var err error
	for {
		entries, err = os.ReadDir(cfg.ReleasesDir())
		if err != nil {
			t.Fatalf("读取 releases 目录失败: %v", err)
		}
		if len(entries) == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(entries) != 2 {
		t.Fatalf("旧 release 清理后应精确保留 2 个版本，实际 %d", len(entries))
	}
}

func TestStartupReuseAndTemplateUpgradeRebuild(t *testing.T) {
	cfg, store, renderer1, _ := newTestEnv(t, "/admin", "")
	seedBlogData(t, store)

	ctx := context.Background()
	eng1 := NewEngine(cfg, store, renderer1, nil)
	if err := eng1.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("首次构建失败: %v", err)
	}
	firstRelease := eng1.ActiveReleaseRoot()
	_ = eng1.Shutdown(ctx)

	// 相同模板版本重启：应复用现有 release，不触发重建。
	eng2 := NewEngine(cfg, store, newFakeRenderer("tpl-v1"), nil)
	if err := eng2.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("二次启动自检失败: %v", err)
	}
	if eng2.ActiveReleaseRoot() != firstRelease {
		t.Fatalf("模板版本未变应复用原 release: want=%s got=%s", firstRelease, eng2.ActiveReleaseRoot())
	}
	if eng2.Status().TotalBuilds != 0 {
		t.Fatalf("复用时不应触发新构建，TotalBuilds=%d", eng2.Status().TotalBuilds)
	}
	_ = eng2.Shutdown(ctx)

	// 模板版本升级为 tpl-v2：应自动触发 L2 全量重建。
	eng3 := NewEngine(cfg, store, newFakeRenderer("tpl-v2"), nil)
	if err := eng3.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("升级模板版本冷启动失败: %v", err)
	}
	if eng3.ActiveReleaseRoot() == firstRelease {
		t.Fatal("模板版本变化后应生成新 release 目录")
	}
	if eng3.Status().TotalBuilds != 1 {
		t.Fatalf("升级重启应执行 1 次 L2 构建，实际 %d", eng3.Status().TotalBuilds)
	}
	thirdRelease := eng3.ActiveReleaseRoot()
	_ = eng3.Shutdown(ctx)

	// 站点域名 SiteURL 变更后重启：即使模板版本仍为 tpl-v2，也不得复用旧 release。
	cfgDomainChanged := *cfg
	cfgDomainChanged.SiteURL = "https://renamed.example.com"
	eng4 := NewEngine(&cfgDomainChanged, store, newFakeRenderer("tpl-v2"), nil)
	t.Cleanup(func() { _ = eng4.Shutdown(ctx) })
	if err := eng4.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("SiteURL 变更后冷启动失败: %v", err)
	}
	if eng4.ActiveReleaseRoot() == thirdRelease || eng4.Status().TotalBuilds != 1 {
		t.Fatalf("SiteURL 变更后应触发 L2 重建而非复用旧目录: old=%s got=%s builds=%d", thirdRelease, eng4.ActiveReleaseRoot(), eng4.Status().TotalBuilds)
	}
}

func TestRSSAndAtomFullContentToggle(t *testing.T) {
	cfg, store, renderer, _ := newTestEnv(t, "/admin", "")
	seedBlogData(t, store)
	ctx := context.Background()

	if err := store.SetSettings(ctx, map[string]string{
		domain.SettingFeedFullContent: "true",
	}); err != nil {
		t.Fatalf("设置全文 Feed 失败: %v", err)
	}
	p, _ := store.GetPostBySlug(ctx, "post-3")
	p.ContentHTML = "<p>全文含特殊]]>结束符\x0b测试</p>"
	_, _ = store.UpdatePost(ctx, p, []int64{p.Tags[0].ID})

	eng := NewEngine(cfg, store, renderer, nil)
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })
	if err := eng.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("构建失败: %v", err)
	}

	rssRaw, _ := os.ReadFile(filepath.Join(eng.ActiveReleaseRoot(), "rss.xml"))
	if !strings.Contains(string(rssRaw), "<content:encoded>") {
		t.Fatalf("RSS 全文模式缺少 content:encoded:\n%s", string(rssRaw))
	}
	var parsedRSS struct {
		Channel struct {
			Items []struct {
				Link           string `xml:"link"`
				ContentEncoded string `xml:"http://purl.org/rss/1.0/modules/content/ encoded"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(rssRaw, &parsedRSS); err != nil {
		t.Fatalf("RSS XML 反序列化失败: %v\n%s", err, string(rssRaw))
	}
	var matchedContent string
	for _, it := range parsedRSS.Channel.Items {
		if strings.HasSuffix(it.Link, "/posts/post-3.html") {
			matchedContent = it.ContentEncoded
			break
		}
	}
	if matchedContent != "<p>全文含特殊]]>结束符测试</p>" {
		t.Fatalf("RSS CDATA 反序列化正文受损，got=%q", matchedContent)
	}
	atomRaw, _ := os.ReadFile(filepath.Join(eng.ActiveReleaseRoot(), "atom.xml"))
	if !strings.Contains(string(atomRaw), `<content type="html">`) {
		t.Fatalf("Atom 全文模式应输出 HTML content:\n%s", string(atomRaw))
	}
}

func TestSlugRenameRedirectReload_TimeoutAsync_AndShutdown(t *testing.T) {
	cfg, store, renderer, _ := newTestEnv(t, "/admin", "")
	seedBlogData(t, store)
	ctx := context.Background()

	eng := NewEngine(cfg, store, renderer, nil)
	if err := eng.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("初始构建失败: %v", err)
	}

	// 1. 已发布文章修改 Slug 后执行 L2，自动刷新内存 301 映射。
	p, err := store.GetPostBySlug(ctx, "post-1")
	if err != nil {
		t.Fatalf("查询 post-1 失败: %v", err)
	}
	p.Slug = "post-1-renamed"
	var tagIDs []int64
	for _, tg := range p.Tags {
		tagIDs = append(tagIDs, tg.ID)
	}
	if _, err := store.UpdatePost(ctx, p, tagIDs); err != nil {
		t.Fatalf("改名失败: %v", err)
	}
	if err := eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindFull, Reason: "rename"}, 5*time.Second); err != nil {
		t.Fatalf("改名后 L2 构建失败: %v", err)
	}
	if target, code, ok := eng.LookupRedirectRule("/posts/post-1.html"); !ok || target != "/posts/post-1-renamed.html" || code != 301 {
		t.Fatalf("改名后内存 301 快照未刷新: ok=%v target=%q code=%d", ok, target, code)
	}

	// 2. 等待超时返回包装 context.DeadlineExceeded 的错误，后台构建仍继续完成。
	renderer.SetDelay(30 * time.Millisecond)
	err = eng.Trigger(ctx, domain.BuildEvent{Kind: domain.BuildKindFull, Reason: "slow"}, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "后台异步") {
		t.Fatalf("等待超时应提示已转后台异步: got %v", err)
	}
	renderer.SetDelay(0)

	// 3. Shutdown 等待在途构建安全结束，且后续 Trigger 返回 ErrEngineClosed。
	if err := eng.Shutdown(ctx); err != nil {
		t.Fatalf("优雅关闭 SSG 失败: %v", err)
	}
	if err := eng.Trigger(ctx, domain.BuildEvent{Kind: domain.BuildKindFull}, time.Second); err != ErrEngineClosed {
		t.Fatalf("关闭后 Trigger 应返回 ErrEngineClosed，实际 %v", err)
	}
}

func TestCustomNav_NoFooterLinks_FeaturedLimit6_HeroSettings_AndRichPostFields(t *testing.T) {
	cfg, store, renderer, _ := newTestEnv(t, "/admin", "")
	ctx := context.Background()

	// 配置 Hero 横幅、Hero 背景图与建站日期。
	if err := store.SetSettings(ctx, map[string]string{
		domain.SettingSiteTitle:     "橙风博客",
		domain.SettingShowHero:      "true",
		domain.SettingHeroImage:     "/uploads/2026/11/hero-banner.webp",
		domain.SettingSiteFoundedAt: "2024-06-01",
		domain.SettingPostsPerPage:  "10",
	}); err != nil {
		t.Fatalf("写入 Hero/建站日期配置失败: %v", err)
	}

	cat := &domain.Category{Name: "架构设计", Slug: "arch", SortOrder: 1}
	if err := store.CreateCategory(ctx, cat); err != nil {
		t.Fatalf("创建分类失败: %v", err)
	}
	tag, err := store.UpsertTagByName(ctx, "Go", "go")
	if err != nil {
		t.Fatalf("创建标签失败: %v", err)
	}

	// 创建独立友链页及 2 条启用友链 + 1 条禁用友链：
	// 全站页脚不再注入 FooterLinks，但独立友链页 /links/ 仍完整渲染已启用的友链。
	if err := store.CreatePage(ctx, &domain.Page{
		Slug:        "links",
		Title:       "友情链接",
		ContentHTML: "<p>欢迎互链</p>",
		Template:    domain.PageTemplateLinks,
		Status:      domain.StatusPublished,
		ShowInNav:   true,
	}); err != nil {
		t.Fatalf("创建友链独立页失败: %v", err)
	}
	if err := store.CreateLink(ctx, &domain.Link{Name: "友链A", URL: "https://a.example.com", SortOrder: 1, IsActive: true}); err != nil {
		t.Fatalf("创建友链A失败: %v", err)
	}
	if err := store.CreateLink(ctx, &domain.Link{Name: "友链B", URL: "https://b.example.com", SortOrder: 2, IsActive: true}); err != nil {
		t.Fatalf("创建友链B失败: %v", err)
	}
	if err := store.CreateLink(ctx, &domain.Link{Name: "禁用友链", URL: "https://disabled.example.com", SortOrder: 3, IsActive: false}); err != nil {
		t.Fatalf("创建禁用友链失败: %v", err)
	}

	// 创建 7 篇推荐且带封面、分类、标签与阅读量的文章，验证首页 FeaturedPosts 上限为 6、HotPosts 上限为 5、RelatedPosts 上限为 4 且字段齐全。
	baseTime := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	var firstPostID int64
	for i := 1; i <= 7; i++ {
		pub := baseTime.Add(time.Duration(i) * 24 * time.Hour)
		catID := cat.ID
		p := &domain.Post{
			Slug:             fmt.Sprintf("feat-%d", i),
			Title:            fmt.Sprintf("精选文章 %d", i),
			ContentMD:        fmt.Sprintf("正文 %d", i),
			ContentHTML:      fmt.Sprintf("<p>正文 %d</p>", i),
			Summary:          fmt.Sprintf("摘要 %d", i),
			CategoryID:       &catID,
			Status:           domain.StatusPublished,
			IsFeatured:       true,
			Views:            int64(i * 100),
			CoverImages:      []domain.CoverImage{{URL: fmt.Sprintf("/uploads/2026/11/c%d.webp", i), Width: 1200, Height: 675, Alt: fmt.Sprintf("图%d", i)}},
			PublishedAt:      &pub,
			ContentUpdatedAt: pub,
		}
		if err := store.CreatePost(ctx, p, []int64{tag.ID}); err != nil {
			t.Fatalf("创建精选文章 %d 失败: %v", i, err)
		}
		if i == 1 {
			firstPostID = p.ID
		}
	}

	eng := NewEngine(cfg, store, renderer, nil)
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })
	if err := eng.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("初始构建失败: %v", err)
	}

	// 1. 断言全站页面不再注入 FooterLinks，但独立友链页 /links/ 正常渲染 2 条启用友链；同时校验推荐/热门/相关与 Hero 字段。
	renderer.mu.RLock()
	home := renderer.lastHome
	postData, hasPost := renderer.lastPostByID[firstPostID]
	listData := renderer.lastList
	archData := renderer.lastArchives
	linksData := renderer.lastLinks
	renderer.mu.RUnlock()

	if home == nil {
		t.Fatal("未捕获首页渲染 ViewModel")
	}
	if !home.Site.ShowHero || home.Site.HeroImage != "/uploads/2026/11/hero-banner.webp" || home.Site.SiteFoundedAt != "2024-06-01" {
		t.Fatalf("首页 SiteConfig 新字段未正确注入: ShowHero=%v HeroImage=%q SiteFoundedAt=%q", home.Site.ShowHero, home.Site.HeroImage, home.Site.SiteFoundedAt)
	}
	if len(home.FeaturedPosts) != 6 {
		t.Fatalf("首页推荐文章 FeaturedPosts 上限应为 6 篇（3 列 × 2 行），实际 %d", len(home.FeaturedPosts))
	}
	if len(home.Sidebar.HotPosts) != 5 {
		t.Fatalf("侧边栏热门文章 HotPosts 上限应为 5 篇，实际 %d", len(home.Sidebar.HotPosts))
	}
	for _, hp := range home.Sidebar.HotPosts {
		if len(hp.CoverImages) == 0 || hp.PublishedAt == nil || hp.Views <= 0 || hp.Category == nil || len(hp.Tags) == 0 {
			t.Fatalf("侧栏 HotPosts 缺少渲染所需完整字段: %+v", hp)
		}
	}

	if !hasPost {
		t.Fatalf("未捕获文章页渲染 ViewModel")
	}
	if len(postData.RelatedPosts) != 4 {
		t.Fatalf("文章页相关推荐 RelatedPosts 上限应为 4 篇，实际 %d", len(postData.RelatedPosts))
	}
	for _, rp := range postData.RelatedPosts {
		if len(rp.CoverImages) == 0 || rp.PublishedAt == nil || rp.Views <= 0 || rp.Category == nil || len(rp.Tags) == 0 {
			t.Fatalf("文章页 RelatedPosts 缺少渲染所需完整字段: %+v", rp)
		}
	}
	if listData == nil {
		t.Fatalf("未捕获分类/标签页渲染 ViewModel")
	}
	if archData == nil {
		t.Fatalf("未捕获归档页渲染 ViewModel")
	}
	if linksData == nil || len(linksData.Links) != 2 || linksData.Links[0].Name != "友链A" || linksData.Links[1].Name != "友链B" {
		t.Fatalf("独立友链页 /links/ 应正常渲染 2 条已启用友链，实际: %+v", linksData)
	}

	// 2. 验证通过 SetSettings 写入 nav_items_json（含彩色 SVG 图标与二级下拉菜单）及 Hero 配置变更后，
	//    触发 L2 全量重建，新 Site.NavItems 正确透传至全站所有页面渲染器。
	customNav := []domain.NavItem{
		{ID: "home", Label: "首页", URL: "/", Icon: "color-home"},
		{
			ID:    "explore",
			Label: "AI 专栏",
			URL:   "#",
			Icon:  "color-points",
			Children: []domain.NavItem{
				{ID: "arch", Label: "架构小记", URL: "/categories/arch/", Icon: "color-note"},
				{ID: "github", Label: "开源项目", URL: "https://github.com/example", Icon: "color-rocket", OpenNew: true},
			},
		},
		{ID: "links", Label: "友链", URL: "/links/", Icon: "color-link"},
	}
	navJSON, err := json.Marshal(customNav)
	if err != nil {
		t.Fatalf("序列化自定义导航失败: %v", err)
	}
	if err := store.SetSettings(ctx, map[string]string{
		domain.SettingNavItemsJSON:  string(navJSON),
		domain.SettingShowHero:      "false",
		domain.SettingHeroImage:     "",
		domain.SettingSiteFoundedAt: "2025-01-15",
	}); err != nil {
		t.Fatalf("更新自定义导航与 Hero 配置失败: %v", err)
	}
	if err := eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindFull, Reason: "nav-and-settings-update"}, 5*time.Second); err != nil {
		t.Fatalf("配置变更 L2 重建失败: %v", err)
	}

	renderer.mu.RLock()
	updatedHome := renderer.lastHome
	updatedPost := renderer.lastPostByID[firstPostID]
	updatedLinks := renderer.lastLinks
	renderer.mu.RUnlock()

	for pageName, items := range map[string][]domain.NavItem{
		"首页":  updatedHome.Site.NavItems,
		"文章页": updatedPost.Site.NavItems,
		"友链页": updatedLinks.Site.NavItems,
	} {
		if len(items) != 3 {
			t.Fatalf("%s Site.NavItems 期望 3 项一级导航，实际 %d", pageName, len(items))
		}
		if items[0].Icon != "color-home" || items[1].Icon != "color-points" || len(items[1].Children) != 2 {
			t.Fatalf("%s Site.NavItems 彩色图标或二级子菜单透传异常: %+v", pageName, items)
		}
		if items[1].Children[0].Icon != "color-note" || !items[1].Children[1].OpenNew || items[1].Children[1].URL != "https://github.com/example" {
			t.Fatalf("%s Site.NavItems 二级子项属性透传异常: %+v", pageName, items[1].Children)
		}
	}

	indexRaw, err := os.ReadFile(filepath.Join(eng.ActiveReleaseRoot(), "index.html"))
	if err != nil {
		t.Fatalf("读取新首页 HTML 失败: %v", err)
	}
	if !strings.Contains(string(indexRaw), "navItems=3 showHero=false heroImage= foundedAt=2025-01-15") {
		t.Fatalf("首页 HTML 未反映更新后的自定义导航/Hero/建站日期配置: %s", string(indexRaw))
	}
}

func TestDefaultSiteConfig_AuthorDefaultsAndBuiltinComments_AndLazyCommentsAsset(t *testing.T) {
	cfg, store, renderer, _ := newTestEnv(t, "/admin", "")
	ctx := context.Background()

	eng := NewEngine(cfg, store, renderer, nil)
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })
	if err := eng.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("冷启动初始构建失败: %v", err)
	}

	// 1. 验证默认 SiteConfig 已自动透传通用博主资料与 builtin 评论配置给渲染器。
	renderer.mu.RLock()
	home := renderer.lastHome
	renderer.mu.RUnlock()
	if home == nil {
		t.Fatal("未捕获默认首页渲染 ViewModel")
	}
	sc := home.Site
	if sc.AuthorName != "博主" ||
		sc.AuthorAvatar != "" ||
		sc.AuthorBio != "记录技术思考与生活点滴" ||
		sc.AuthorGitHub != "" ||
		sc.AuthorQQ != "" ||
		sc.AuthorWechat != "" {
		t.Fatalf("默认博主信息未完整透传: %+v", sc)
	}
	if sc.CommentProvider != "builtin" || sc.CommentModeration {
		t.Fatalf("默认评论配置期望 builtin 且关闭先审后发，实际 provider=%q moderation=%v", sc.CommentProvider, sc.CommentModeration)
	}

	// 2. 验证 AssetManifest().Files 中新增的懒加载脚本 comments.{hash8}.js 自动落盘并同步生成 .br/.gz。
	commentsJSPath := filepath.Join(eng.ActiveReleaseRoot(), "assets", "comments.aabbccdd.js")
	raw, err := os.ReadFile(commentsJSPath)
	if err != nil {
		t.Fatalf("缺少懒加载评论脚本产物: %v", err)
	}
	if !bytes.Equal(raw, mustGunzip(t, commentsJSPath+".gz")) {
		t.Fatal("comments.js 的 .gz 预压缩内容与原文不一致")
	}
	if !bytes.Equal(raw, mustUnbrotli(t, commentsJSPath+".br")) {
		t.Fatal("comments.js 的 .br 预压缩内容与原文不一致")
	}
}

func TestSubcategoryAggregationAndBreadcrumbs(t *testing.T) {
	ctx := context.Background()
	cfg, st, _, _ := newTestEnv(t, "/admin", "")

	catParent := &domain.Category{Name: "后端", Slug: "backend", Description: "后端架构合集", SortOrder: 1}
	if err := st.CreateCategory(ctx, catParent); err != nil {
		t.Fatal(err)
	}
	catGo := &domain.Category{ParentID: &catParent.ID, Name: "Go 语言", Slug: "go", SortOrder: 1}
	catRust := &domain.Category{ParentID: &catParent.ID, Name: "Rust", Slug: "rust", SortOrder: 2}
	if err := st.CreateCategory(ctx, catGo); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateCategory(ctx, catRust); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	// 父分类本身无直属文章，仅子分类有已发布文章。
	posts := []*domain.Post{
		{Slug: "go-a", Title: "Go 实战 A", ContentHTML: "<p>A</p>", CategoryID: &catGo.ID, Status: domain.StatusPublished, PublishedAt: &now, ContentUpdatedAt: now},
		{Slug: "go-b", Title: "Go 实战 B", ContentHTML: "<p>B</p>", CategoryID: &catGo.ID, Status: domain.StatusPublished, PublishedAt: &now, ContentUpdatedAt: now},
		{Slug: "rust-a", Title: "Rust 实战 A", ContentHTML: "<p>R</p>", CategoryID: &catRust.ID, Status: domain.StatusPublished, PublishedAt: &now, ContentUpdatedAt: now},
	}
	for _, p := range posts {
		if err := st.CreatePost(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
	}

	realRenderer, err := renderer.New()
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(cfg, st, realRenderer, nil)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	if err := eng.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("SSG 全量构建失败: %v", err)
	}
	root := eng.ActiveReleaseRoot()

	// 1. 父分类虽无直属文章，但聚合了 3 篇子分类文章，必须生成页面、包含 3 篇文章且放行收录。
	parentHTMLBytes, err := os.ReadFile(filepath.Join(root, "categories/backend/index.html"))
	if err != nil {
		t.Fatalf("读取父分类页面失败: %v", err)
	}
	parentHTML := string(parentHTMLBytes)
	for _, want := range []string{
		`<meta name="robots" content="index, follow"`,
		`Go 实战 A`,
		`Go 实战 B`,
		`Rust 实战 A`,
		`共 3 篇文章`,
		`class="list-subcats"`,
		`href="/categories/go/"`,
		`href="/categories/rust/"`,
	} {
		if !strings.Contains(parentHTML, want) {
			t.Errorf("父分类聚合页缺少预期内容 %q", want)
		}
	}

	// 2. 子分类页面仅包含自身文章，具备 3 级面包屑和同级子分类条。
	goHTMLBytes, err := os.ReadFile(filepath.Join(root, "categories/go/index.html"))
	if err != nil {
		t.Fatalf("读取子分类页面失败: %v", err)
	}
	goHTML := string(goHTMLBytes)
	for _, want := range []string{
		`Go 实战 A`,
		`共 2 篇文章`,
		`href="/categories/backend/"`,
		`class="list-subcats"`,
	} {
		if !strings.Contains(goHTML, want) {
			t.Errorf("子分类页缺少预期内容 %q", want)
		}
	}
	listStart := strings.Index(goHTML, `<section aria-label="文章列表">`)
	listEnd := strings.Index(goHTML, `<aside class="site-aside`)
	if listStart < 0 || listEnd <= listStart {
		t.Fatalf("子分类页缺少预期文章列表或侧边栏区域")
	}
	goListSection := goHTML[listStart:listEnd]
	if strings.Contains(goListSection, `Rust 实战 A`) {
		t.Errorf("子分类页文章列表区不应包含兄弟分类的文章")
	}

	// 3. 归属二级分类的文章详情页含 4 级面包屑与父+子分类 pill。
	postHTMLBytes, err := os.ReadFile(filepath.Join(root, "posts/go-a.html"))
	if err != nil {
		t.Fatalf("读取文章详情页失败: %v", err)
	}
	postHTML := string(postHTMLBytes)
	if !strings.Contains(postHTML, `href="/categories/backend/"`) || !strings.Contains(postHTML, `href="/categories/go/"`) {
		t.Errorf("文章详情页缺少父分类或子分类链接")
	}

	// 4. sitemap.xml 包含父分类与子分类；search-index.json 与 rss.xml 包含父/子分类。
	sitemapRaw, err := os.ReadFile(filepath.Join(root, "sitemap.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sitemapRaw), "/categories/backend/") || !strings.Contains(string(sitemapRaw), "/categories/go/") {
		t.Errorf("sitemap.xml 缺少父分类或子分类 URL: %s", string(sitemapRaw))
	}

	searchRaw, err := os.ReadFile(filepath.Join(root, "search-index.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(searchRaw), `"后端 / Go 语言"`) {
		t.Errorf("search-index.json 应包含完整父子分类名，实际: %s", string(searchRaw))
	}

	rssRaw, err := os.ReadFile(filepath.Join(root, "rss.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rssRaw), `<category>后端</category>`) || !strings.Contains(string(rssRaw), `<category>Go 语言</category>`) {
		t.Errorf("rss.xml 应同时包含父分类和子分类: %s", string(rssRaw))
	}
}

func TestLLMsTxtAndPostMarkdown_FullAndPatchBuild(t *testing.T) {
	ctx := context.Background()
	cfg, store, _, _ := newTestEnv(t, "/admin", "")

	// 1. 先验证 0 篇文章场景下全量构建仍能生成非空合法 llms.txt 并通过关键文件校验。
	realRenderer, err := renderer.New()
	if err != nil {
		t.Fatalf("初始化真实渲染器失败: %v", err)
	}
	if err := store.SetSettings(ctx, map[string]string{
		domain.SettingSiteTitle:        "极客技术志",
		domain.SettingSiteDescription:  "专注后端架构与工程实践\n第二行简介",
		domain.SettingAuthorName:       "示例博主",
		domain.SettingAuthorJobTitle:   "系统架构师",
		domain.SettingAuthorBio:        "热爱 Go 与分布式系统",
		domain.SettingAuthorKnowsAbout: `["Go","SQLite","静态站点生成"]`,
	}); err != nil {
		t.Fatal(err)
	}

	engEmpty := NewEngine(cfg, store, realRenderer, nil)
	if err := engEmpty.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("0 篇文章冷启动构建失败: %v", err)
	}
	emptyLLMsPath := filepath.Join(engEmpty.ActiveReleaseRoot(), "llms.txt")
	emptyLLMsRaw, err := os.ReadFile(emptyLLMsPath)
	if err != nil || len(emptyLLMsRaw) == 0 {
		t.Fatalf("0 篇文章时 llms.txt 必须非空存在: err=%v len=%d", err, len(emptyLLMsRaw))
	}
	emptyLLMs := string(emptyLLMsRaw)
	for _, want := range []string{
		"# 极客技术志",
		"> 专注后端架构与工程实践 第二行简介",
		"https://blog.example.com/",
		"示例博主（系统架构师）",
		"Go, SQLite, 静态站点生成",
		"https://blog.example.com/rss.xml",
		"https://blog.example.com/atom.xml",
		"https://blog.example.com/sitemap.xml",
	} {
		if !strings.Contains(emptyLLMs, want) {
			t.Errorf("0 文章 llms.txt 缺少 %q:\n%s", want, emptyLLMs)
		}
	}
	_ = engEmpty.Shutdown(ctx)

	// 2. 写入分类、已发布文章（含 YAML 特殊字符与带/不带 H1 开头正文）、草稿与独立页，执行 Full 构建。
	parentCat := &domain.Category{Name: "后端开发", Slug: "backend", Description: "服务端工程", SortOrder: 1}
	if err := store.CreateCategory(ctx, parentCat); err != nil {
		t.Fatal(err)
	}
	childCat := &domain.Category{ParentID: &parentCat.ID, Name: "Go 语言", Slug: "go", Description: "Go 并发与底层", SortOrder: 1}
	if err := store.CreateCategory(ctx, childCat); err != nil {
		t.Fatal(err)
	}
	tagGo, err := store.UpsertTagByName(ctx, `Go: "1.24"`, "go-1-24")
	if err != nil {
		t.Fatal(err)
	}

	pub1 := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	pub2 := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	postNoH1 := &domain.Post{
		Slug:             "yaml-safe",
		Title:            "测试: \"YAML\" 安全\n标题",
		ContentMD:        "正文第一段没有 H1。\n\n## 小节\n内容。",
		ContentHTML:      "<p>正文第一段没有 H1。</p><h2>小节</h2><p>内容。</p>",
		Summary:          "固定摘要第一行\n固定摘要第二行",
		CategoryID:       &childCat.ID,
		Status:           domain.StatusPublished,
		PublishedAt:      &pub1,
		ContentUpdatedAt: pub1.Add(2 * time.Hour),
	}
	if err := store.CreatePost(ctx, postNoH1, []int64{tagGo.ID}); err != nil {
		t.Fatal(err)
	}

	postWithH1 := &domain.Post{
		Slug:             "already-h1",
		Title:            "自带标题文章",
		ContentMD:        "# 自带标题文章\n\n这里已经有 H1 标题。",
		ContentHTML:      "<h1>自带标题文章</h1><p>这里已经有 H1 标题。</p>",
		Summary:          "自带 H1 摘要",
		CategoryID:       &parentCat.ID,
		Status:           domain.StatusPublished,
		PublishedAt:      &pub2,
		ContentUpdatedAt: pub2,
	}
	if err := store.CreatePost(ctx, postWithH1, nil); err != nil {
		t.Fatal(err)
	}

	draft := &domain.Post{
		Slug:        "secret-draft-geo",
		Title:       "机密草稿不应外泄",
		ContentMD:   "机密草稿正文",
		ContentHTML: "<p>机密草稿正文</p>",
		Status:      domain.StatusDraft,
	}
	if err := store.CreatePost(ctx, draft, nil); err != nil {
		t.Fatal(err)
	}

	about := &domain.Page{
		Slug:        "about",
		Title:       "关于站点",
		ContentHTML: "<p>关于内容</p>",
		Template:    domain.PageTemplatePage,
		Status:      domain.StatusPublished,
	}
	if err := store.CreatePage(ctx, about); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(cfg, store, realRenderer, nil)
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })
	if err := eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindFull, Reason: "geo-full-test"}, 10*time.Second); err != nil {
		t.Fatalf("全量构建失败: %v", err)
	}
	activeRoot := eng.ActiveReleaseRoot()

	// 验证 llms.txt 及其 .gz/.br 预压缩文件与内容结构。
	llmsPath := filepath.Join(activeRoot, "llms.txt")
	llmsRaw, err := os.ReadFile(llmsPath)
	if err != nil {
		t.Fatalf("读取 llms.txt 失败: %v", err)
	}
	if !bytes.Equal(llmsRaw, mustGunzip(t, llmsPath+".gz")) || !bytes.Equal(llmsRaw, mustUnbrotli(t, llmsPath+".br")) {
		t.Fatal("llms.txt 的 .gz/.br 预压缩内容与原文不一致")
	}
	llmsText := string(llmsRaw)
	for _, want := range []string{
		"## 分类目录",
		"- [后端开发](https://blog.example.com/categories/backend/): 服务端工程",
		"  - [Go 语言](https://blog.example.com/categories/go/): Go 并发与底层",
		"## 文章索引",
		"- [测试: \"YAML\" 安全 标题](https://blog.example.com/posts/yaml-safe.html) ([Markdown](https://blog.example.com/posts/yaml-safe.md)): 固定摘要第一行 固定摘要第二行",
		"- [自带标题文章](https://blog.example.com/posts/already-h1.html) ([Markdown](https://blog.example.com/posts/already-h1.md)): 自带 H1 摘要",
		"## 独立页面",
		"- [关于站点](https://blog.example.com/about/)",
	} {
		if !strings.Contains(llmsText, want) {
			t.Errorf("llms.txt 缺少预期条目 %q:\n%s", want, llmsText)
		}
	}
	if strings.Contains(llmsText, "secret-draft-geo") || strings.Contains(llmsText, "机密草稿不应外泄") {
		t.Fatalf("草稿文章绝不能出现在 llms.txt 中:\n%s", llmsText)
	}

	// 验证草稿不生成 .md 镜像。
	if _, err := os.Stat(filepath.Join(activeRoot, "posts", "secret-draft-geo.md")); !os.IsNotExist(err) {
		t.Fatal("草稿文章绝不应生成 posts/*.md 镜像")
	}

	// 验证 posts/yaml-safe.md 与其 .gz/.br 预压缩及 YAML 安全转义、自动补充 H1。
	md1Path := filepath.Join(activeRoot, "posts", "yaml-safe.md")
	md1Raw, err := os.ReadFile(md1Path)
	if err != nil {
		t.Fatalf("读取 posts/yaml-safe.md 失败: %v", err)
	}
	if !bytes.Equal(md1Raw, mustGunzip(t, md1Path+".gz")) || !bytes.Equal(md1Raw, mustUnbrotli(t, md1Path+".br")) {
		t.Fatal("posts/yaml-safe.md 的 .gz/.br 预压缩内容与原文不一致")
	}
	md1Text := string(md1Raw)
	for _, want := range []string{
		`title: "测试: \"YAML\" 安全 标题"`,
		`url: "https://blog.example.com/posts/yaml-safe.html"`,
		`markdown_url: "https://blog.example.com/posts/yaml-safe.md"`,
		`author: "示例博主"`,
		`date_published: "2026-11-10T08:00:00Z"`,
		`date_modified: "2026-11-10T10:00:00Z"`,
		`category: "后端开发 / Go 语言"`,
		`  - "Go: \"1.24\""`,
		`summary: "固定摘要第一行 固定摘要第二行"`,
		`license: "CC BY-NC-SA 4.0"`,
		"# 测试: \"YAML\" 安全 标题\n\n正文第一段没有 H1。",
	} {
		if !strings.Contains(md1Text, want) {
			t.Errorf("posts/yaml-safe.md 缺少预期字段/正文 %q:\n%s", want, md1Text)
		}
	}

	// 验证已有 H1 开头时不重复补充 # 标题。
	md2Raw, err := os.ReadFile(filepath.Join(activeRoot, "posts", "already-h1.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(md2Raw), "# 自带标题文章") != 1 {
		t.Fatalf("正文已以 # 开头时不应重复添加 H1 标题:\n%s", string(md2Raw))
	}

	// 验证 HTML <head> alternate link：首页含 llms.txt 不含文章 .md，文章页同时含 llms.txt 与文章 .md。
	homeHTMLRaw, err := os.ReadFile(filepath.Join(activeRoot, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	homeHTML := string(homeHTMLRaw)
	if !strings.Contains(homeHTML, `<link rel="alternate" type="text/markdown" title="极客技术志 LLMs.txt" href="https://blog.example.com/llms.txt">`) {
		t.Errorf("首页 HTML 缺少 llms.txt alternate 链接:\n%s", homeHTML)
	}
	if strings.Contains(homeHTML, `(Markdown)`) {
		t.Errorf("非文章页不应输出文章 Markdown alternate 链接")
	}

	post1HTMLRaw, err := os.ReadFile(filepath.Join(activeRoot, "posts", "yaml-safe.html"))
	if err != nil {
		t.Fatal(err)
	}
	post1HTML := string(post1HTMLRaw)
	if !strings.Contains(post1HTML, `<link rel="alternate" type="text/markdown" title="极客技术志 LLMs.txt" href="https://blog.example.com/llms.txt">`) ||
		!strings.Contains(post1HTML, `type="text/markdown"`) ||
		!strings.Contains(post1HTML, `href="https://blog.example.com/posts/yaml-safe.md"`) {
		t.Errorf("文章页 HTML 缺少文章 Markdown alternate 链接:\n%s", post1HTML)
	}

	fullPageCount := eng.Status().PageCount

	// 3. 验证 L1 Patch 同步原地刷新 posts/{slug}.md 与 llms.txt（不切换 release、不增加页面计数）。
	loaded, err := store.GetPostBySlug(ctx, "yaml-safe")
	if err != nil {
		t.Fatal(err)
	}
	loaded.ContentMD = "Patch 后的全新 Markdown 正文。"
	loaded.ContentHTML = "<p>Patch 后的全新 Markdown 正文。</p>"
	if _, err := store.UpdatePost(ctx, loaded, []int64{tagGo.ID}); err != nil {
		t.Fatal(err)
	}
	if err := eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindPatch, PostSlug: "yaml-safe", Reason: "patch-md"}, 5*time.Second); err != nil {
		t.Fatalf("Patch 构建失败: %v", err)
	}
	if eng.ActiveReleaseRoot() != activeRoot {
		t.Fatalf("Patch 不应切换 release 目录")
	}
	if st := eng.Status(); st.LastKind != domain.BuildKindPatch || st.PageCount != fullPageCount {
		t.Fatalf("Patch 状态或页数异常: %+v (want PageCount=%d)", st, fullPageCount)
	}
	patchedLLMsRaw, err := os.ReadFile(llmsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(patchedLLMsRaw, mustGunzip(t, llmsPath+".gz")) || !bytes.Equal(patchedLLMsRaw, mustUnbrotli(t, llmsPath+".br")) {
		t.Fatal("Patch 后 llms.txt 的 .gz/.br 未同步更新")
	}
	patchedMDRaw, err := os.ReadFile(md1Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(patchedMDRaw), "Patch 后的全新 Markdown 正文。") {
		t.Fatalf("Patch 后 posts/yaml-safe.md 未更新:\n%s", string(patchedMDRaw))
	}
	if !bytes.Equal(patchedMDRaw, mustGunzip(t, md1Path+".gz")) || !bytes.Equal(patchedMDRaw, mustUnbrotli(t, md1Path+".br")) {
		t.Fatal("Patch 后 posts/yaml-safe.md 的 .gz/.br 未同步更新")
	}

	// 4. 验证缺失 posts/{slug}.md 或 llms.txt 时 Patch 自动升级为 L2 Full。
	if err := os.Remove(md1Path); err != nil {
		t.Fatal(err)
	}
	if err := eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindPatch, PostSlug: "yaml-safe", Reason: "missing-md-upgrade"}, 10*time.Second); err != nil {
		t.Fatalf("缺失 .md 触发升级 Full 失败: %v", err)
	}
	if eng.Status().LastKind != domain.BuildKindFull {
		t.Fatalf("缺失 posts/{slug}.md 时 Patch 必须自动升级为 Full，实际 %s", eng.Status().LastKind)
	}
	newRoot := eng.ActiveReleaseRoot()
	if err := os.Remove(filepath.Join(newRoot, "llms.txt")); err != nil {
		t.Fatal(err)
	}
	if err := eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindPatch, PostSlug: "yaml-safe", Reason: "missing-llms-upgrade"}, 10*time.Second); err != nil {
		t.Fatalf("缺失 llms.txt 触发升级 Full 失败: %v", err)
	}
	if eng.Status().LastKind != domain.BuildKindFull {
		t.Fatalf("缺失 llms.txt 时 Patch 必须自动升级为 Full，实际 %s", eng.Status().LastKind)
	}
}

func TestSSGPathSafetyAndReservedPageSkip(t *testing.T) {
	dir := t.TempDir()
	if err := writeReleaseFile(dir, "../escape.html", []byte("x")); err == nil {
		t.Fatal("writeReleaseFile 必须拒绝目录逃逸路径")
	}
	if err := writePatchFile(filepath.Join(dir, "tmp"), dir, "../../escape.html", []byte("x")); err == nil {
		t.Fatal("writePatchFile 必须拒绝目录逃逸路径")
	}

	cfg, store, rend, _ := newTestEnv(t, "/studio-x9k", "")
	seedBlogData(t, store)
	ctx := context.Background()

	// 先在存储层落库一个后来与 AdminPath 首段冲突的独立页，构建期必须自动跳过而不能覆写。
	if err := store.CreatePage(ctx, &domain.Page{
		Slug:        "studio-x9k",
		Title:       "冲突页",
		ContentMD:   "正文",
		ContentHTML: "<p>正文</p>",
		Status:      domain.StatusPublished,
	}); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(cfg, store, rend, nil)
	t.Cleanup(func() { _ = eng.Shutdown(ctx) })
	if err := eng.EnsureInitialBuild(ctx); err != nil {
		t.Fatalf("构建失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(eng.ActiveReleaseRoot(), "studio-x9k", "index.html")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("与后台路径冲突的独立页不应写入静态产物，实际 err=%v", err)
	}
	if err := eng.TriggerAndWait(ctx, domain.BuildEvent{Kind: domain.BuildKindPatch, PostSlug: "../bad", Reason: "bad-slug"}, 5*time.Second); err == nil {
		t.Fatal("非法 Patch Slug 应返回错误")
	}
}

func TestPruneOldReleases_ExemptsBuildingRelease(t *testing.T) {
	cfg, store, rend, _ := newTestEnv(t, "/admin", "")
	seedBlogData(t, store)
	eng := NewEngine(cfg, store, rend, nil, WithPruneDelay(0))
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	if err := os.MkdirAll(cfg.ReleasesDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"build-20260101T000000Z-1", "build-20260101T000001Z-2", "build-20260101T000002Z-3", "build-20260101T000003Z-4"} {
		if err := os.MkdirAll(filepath.Join(cfg.ReleasesDir(), name), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	building := "build-20260101T000000Z-1"
	eng.setBuildingRelease(building)
	eng.pruneOldReleases()
	eng.setBuildingRelease("")

	if _, err := os.Stat(filepath.Join(cfg.ReleasesDir(), building)); err != nil {
		t.Fatalf("pruneOldReleases 不得误删正在构建中的 release 目录: %v", err)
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

func TestReloadRedirects_Preserves308StatusCode(t *testing.T) {
	cfg, store, rend, _ := newTestEnv(t, "/admin", "")
	eng := NewEngine(cfg, store, rend, nil)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	ctx := context.Background()
	seedRedirectFixture(t, cfg.DBPath(), "/old-308/", "/new-308/", 308)
	if err := eng.ReloadRedirects(ctx); err != nil {
		t.Fatal(err)
	}
	target, code, ok := eng.LookupRedirectRule("/old-308/")
	if !ok || target != "/new-308/" || code != 308 {
		t.Fatalf("期望保留 308 状态码，实际 ok=%v target=%q code=%d", ok, target, code)
	}
}

func TestDeriveSnapshotSlices_SortAndFilterMatchSQL(t *testing.T) {
	t1 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	posts := []domain.Post{
		{ID: 1, Slug: "p1", Views: 5, PublishedAt: &t1, IsFeatured: true},
		{ID: 2, Slug: "p2", Views: 20, PublishedAt: &t2, IsCarousel: true, CoverImages: []domain.CoverImage{{URL: "/uploads/a.webp"}}},
		{ID: 3, Slug: "p3", Views: 20, PublishedAt: &t1, IsCarousel: true}, // 无封面不得入轮播
	}
	hot := deriveHotPosts(posts, 2)
	if len(hot) != 2 || hot[0].ID != 2 || hot[1].ID != 3 {
		t.Fatalf("deriveHotPosts 排序异常: %+v", hot)
	}
	carousel := deriveCarouselPosts(posts, 5)
	if len(carousel) != 1 || carousel[0].ID != 2 {
		t.Fatalf("deriveCarouselPosts 过滤无封面文章异常: %+v", carousel)
	}
	featured := deriveFeaturedPosts(posts, 5)
	if len(featured) != 1 || featured[0].ID != 1 {
		t.Fatalf("deriveFeaturedPosts 异常: %+v", featured)
	}
	tags := deriveTopTags([]domain.Tag{
		{ID: 1, Name: "b", PostCount: 2},
		{ID: 2, Name: "a", PostCount: 2},
		{ID: 3, Name: "zero", PostCount: 0},
	}, 10)
	if len(tags) != 2 || tags[0].Name != "a" || tags[1].Name != "b" {
		t.Fatalf("deriveTopTags 排序或过滤异常: %+v", tags)
	}
}
