package renderer

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"html/template"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"zblog/internal/domain"
)

var (
	h1TagRegexp       = regexp.MustCompile(`(?is)<h1\b[^>]*>.*?</h1>`)
	summaryTagRegexp  = regexp.MustCompile(`(?is)<summary\b[^>]*>(.*?)</summary>`)
	jsonLDBlockRegexp = regexp.MustCompile(`(?is)<script\s+type="application/ld\+json">(.*?)</script>`)
	hashedURLRegexp   = regexp.MustCompile(`^/assets/[a-z-]+\.[0-9a-f]{8}\.(css|js|svg|json)$`)
)

func gzipSize(t *testing.T, data []byte) int {
	t.Helper()
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		t.Fatalf("创建 gzip writer 失败: %v", err)
	}
	if _, err := gw.Write(data); err != nil {
		t.Fatalf("写入 gzip 失败: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("关闭 gzip 失败: %v", err)
	}
	return buf.Len()
}

func containsEmoji(s string) (bool, rune) {
	for _, r := range s {
		if (r >= 0x1F300 && r <= 0x1FAFF) ||
			(r >= 0x2600 && r <= 0x27BF) ||
			r == 0xFE0F {
			return true, r
		}
	}
	return false, 0
}

func sampleBaseData() domain.BasePageData {
	now := time.Date(2026, 11, 20, 8, 30, 0, 0, time.UTC)
	catGo := domain.Category{ID: 1, Name: "Go 语言", Slug: "go", PostCount: 12}
	catWeb := domain.Category{ID: 2, Name: "前端工程", Slug: "frontend", PostCount: 6}
	catOps := domain.Category{ID: 3, Name: "容器运维", Slug: "devops", PostCount: 4}
	tagSSG := domain.Tag{ID: 1, Name: "SSG", Slug: "ssg", PostCount: 5}
	tagSEO := domain.Tag{ID: 2, Name: "SEO", Slug: "seo", PostCount: 7}

	return domain.BasePageData{
		Site: domain.SiteConfig{
			SiteURL:                "https://blog.example.com",
			SiteTitle:              "zBlog 技术笔记",
			SiteSubtitle:           "轻量、纯粹的静态博客",
			SiteDescription:        "记录 Go 工程实践、静态网站与 SEO 经验",
			SiteFavicon:            "/favicon.ico",
			OGDefaultImage:         "/uploads/2026/11/default-og.webp",
			ICPNumber:              "京ICP备2026000001号",
			ShowHero:               true,
			HeroImage:              "",
			SiteFoundedAt:          "2023-05-01",
			AuthorName:             "林深",
			AuthorAvatar:           "/uploads/2026/11/avatar.webp",
			AuthorBio:              "专注 Go 语言与极简 Web 架构。",
			AuthorSameAs:           []string{"https://github.com/zblog-demo", "javascript:alert(1)"},
			ThemeDefaultMode:       "auto",
			PostsPerPage:           10,
			OverdueDays:            180,
			GoogleSiteVerification: "google_verify_token_12345",
			BingSiteVerification:   "bing_verify_token_67890",
			CommentProvider:        "giscus",
			CommentConfigJSON:      `{"repo":"zblog/demo","repo_id":"R_kgDO1","category":"Announcements","category_id":"DIC_kwDO1"}`,
		},
		Nav: domain.NavData{
			Pages: []domain.Page{
				{ID: 1, Slug: "about", Title: "关于", Template: domain.PageTemplatePage, Status: domain.StatusPublished, ShowInNav: true},
				{ID: 2, Slug: "links", Title: "友链", Template: domain.PageTemplateLinks, Status: domain.StatusPublished, ShowInNav: true},
			},
			Categories: []domain.Category{catGo, catWeb, catOps},
		},
		Sidebar: domain.SidebarData{
			TotalPosts:      22,
			TotalCategories: 3,
			HotPosts: []domain.Post{
				{ID: 1, Slug: "go-ssg-design", Title: "用 Go 构建零依赖纯静态博客", Views: 1280, PublishedAt: &now},
			},
			Tags: []domain.Tag{tagSSG, tagSEO},
		},
		NowYear: 2026,
	}
}

func samplePost(id int64, slug, title string, mode domain.CardMode, covers []domain.CoverImage) domain.Post {
	pub := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	upd := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	cat := &domain.Category{ID: 1, Name: "Go 语言", Slug: "go"}
	return domain.Post{
		ID:          id,
		Slug:        slug,
		Title:       title,
		ContentHTML: `<h2 id="intro">引言</h2><p>这是一段测试正文，包含图片与代码块。</p><p><img src="/uploads/2026/11/demo.webp" alt="架构图" width="800" height="450"></p><pre><code>package main</code></pre>`,
		TOC: []domain.TOCItem{
			{ID: "intro", Text: "引言", Level: 2},
		},
		WordCount:        860,
		ReadingTime:      3,
		Summary:          "本文介绍如何基于 Go 标准库与 SQLite 构建极速静态博客。",
		CardMode:         mode,
		CoverImages:      covers,
		Category:         cat,
		Tags:             []domain.Tag{{ID: 1, Name: "Go", Slug: "go"}, {ID: 2, Name: "SEO", Slug: "seo"}},
		Status:           domain.StatusPublished,
		Views:            320,
		Likes:            18,
		PublishedAt:      &pub,
		ContentUpdatedAt: upd,
	}
}

func assertCommonPageInvariants(t *testing.T, name, out string) map[string]any {
	t.Helper()

	if ok, r := containsEmoji(out); ok {
		t.Errorf("[%s] 输出 HTML 中不允许出现 Emoji 图标字符 U+%04X", name, r)
	}

	h1Matches := h1TagRegexp.FindAllString(out, -1)
	if len(h1Matches) != 1 {
		t.Errorf("[%s] 每页必须恰好有 1 个 <h1>，实际发现 %d 个", name, len(h1Matches))
	} else if strings.Contains(strings.ToLower(h1Matches[0]), "display:none") || strings.Contains(strings.ToLower(h1Matches[0]), "display: none") {
		t.Errorf("[%s] <h1> 禁止使用 display:none 隐藏: %s", name, h1Matches[0])
	}

	for _, forbidden := range []string{"<item", "<icon", "<text>", "<text ", "<badge", `name="keywords"`, "data-night", "zgotmplz", "footer-links-bar", "footer-links-wrap"} {
		if strings.Contains(strings.ToLower(out), forbidden) {
			t.Errorf("[%s] 检测到禁止出现的旧标签、废弃属性或已移除的页脚友链横条 %q", name, forbidden)
		}
	}
	if !strings.Contains(out, `id="nav-overflow-more"`) || !strings.Contains(out, `id="nav-overflow-menu"`) {
		t.Errorf("[%s] 桌面导航缺少溢出折叠容器 #nav-overflow-more / #nav-overflow-menu", name)
	}
	for _, sm := range summaryTagRegexp.FindAllStringSubmatch(out, -1) {
		inner := strings.ToLower(sm[1])
		for _, interactive := range []string{"<a ", "<a>", "<button", "<input", "tabindex="} {
			if strings.Contains(inner, interactive) {
				t.Errorf("[%s] <summary> 内严禁嵌套交互元素 %q: %s", name, interactive, sm[0])
			}
		}
	}

	if !strings.Contains(out, `data-theme-default="auto"`) {
		t.Errorf("[%s] 根节点未正确输出 data-theme-default=\"auto\" 属性", name)
	}
	if !strings.Contains(out, `<script>`+ThemeInitScriptBody+`</script>`) {
		t.Errorf("[%s] 防闪白脚本未精确输出固定 CSP 常量主体", name)
	}
	if !strings.Contains(out, `setAttribute('data-theme','dark')`) {
		t.Errorf("[%s] 防闪白脚本未锁定 html[data-theme=\"dark\"] 契约", name)
	}

	ldMatches := jsonLDBlockRegexp.FindAllStringSubmatch(out, -1)
	if len(ldMatches) != 1 {
		t.Fatalf("[%s] 必须恰好包含 1 块 JSON-LD，实际发现 %d 块", name, len(ldMatches))
	}
	var ld map[string]any
	if err := json.Unmarshal([]byte(ldMatches[0][1]), &ld); err != nil {
		t.Fatalf("[%s] JSON-LD 无法合法反序列化: %v\n内容: %s", name, err, ldMatches[0][1])
	}
	if ld["@context"] != "https://schema.org" {
		t.Errorf("[%s] JSON-LD @context 应为 https://schema.org，实际为 %v", name, ld["@context"])
	}
	graph, ok := ld["@graph"].([]any)
	if !ok || len(graph) < 2 {
		t.Fatalf("[%s] JSON-LD 必须包含至少 2 个节点的 @graph 数组", name)
	}
	hasPerson, hasWebSite := false, false
	for _, node := range graph {
		m, _ := node.(map[string]any)
		switch m["@type"] {
		case "Person":
			hasPerson = true
		case "WebSite":
			hasWebSite = true
		}
	}
	if !hasPerson || !hasWebSite {
		t.Errorf("[%s] JSON-LD @graph 缺少公共 Person/WebSite 节点", name)
	}
	return ld
}

func TestAssetManifestAndBudgets(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}
	r2, err := New()
	if err != nil {
		t.Fatalf("二次初始化 Renderer 失败: %v", err)
	}
	if r.TemplateVersion() == "" || r.TemplateVersion() != r2.TemplateVersion() {
		t.Fatalf("TemplateVersion 应非空且确定性一致: %q vs %q", r.TemplateVersion(), r2.TemplateVersion())
	}

	manifest := r.AssetManifest()
	if len(manifest.Files) != 16 {
		t.Fatalf("AssetManifest.Files 应为 16 个资产（含拆分后的 prose.css、color-icons.svg 及按需 search.js、comments.js、auth.js、fx.js、account.css/js、owo.css/js/json），实际为 %d", len(manifest.Files))
	}

	byName := make(map[string]domain.AssetFile, len(manifest.Files))
	for _, f := range manifest.Files {
		if !hashedURLRegexp.MatchString(f.URLPath) {
			t.Errorf("资产 %s 的哈希路径格式不合法: %s", f.Name, f.URLPath)
		}
		if len(f.Content) == 0 {
			t.Errorf("资产 %s 内容为空", f.Name)
		}
		if ok, rn := containsEmoji(string(f.Content)); ok {
			t.Errorf("资产 %s 不允许包含 Emoji 字符 U+%04X", f.Name, rn)
		}
		byName[f.Name] = f
	}

	styleGZ := gzipSize(t, byName["style.css"].Content)
	proseCSSGZ := gzipSize(t, byName["prose.css"].Content)
	accountCSSGZ := gzipSize(t, byName["account.css"].Content)
	appGZ := gzipSize(t, byName["app.js"].Content)
	homeGZ := gzipSize(t, byName["home.js"].Content)
	postGZ := gzipSize(t, byName["post.js"].Content)
	commentsGZ := gzipSize(t, byName["comments.js"].Content)
	authGZ := gzipSize(t, byName["auth.js"].Content)
	fxGZ := gzipSize(t, byName["fx.js"].Content)
	accountJSGZ := gzipSize(t, byName["account.js"].Content)
	owoCSSGZ := gzipSize(t, byName["owo.css"].Content)
	owoJSGZ := gzipSize(t, byName["owo.js"].Content)
	owoJSONGZ := gzipSize(t, byName["owo.json"].Content)
	maxPageJSGZ := maxInt(appGZ+homeGZ, appGZ+postGZ)
	totalJSGZ := appGZ + homeGZ + postGZ
	spriteRaw := len(byName["sprite.svg"].Content)
	spriteGZ := gzipSize(t, byName["sprite.svg"].Content)
	spriteStr := string(byName["sprite.svg"].Content)
	colorRaw := len(byName["color-icons.svg"].Content)
	colorGZ := gzipSize(t, byName["color-icons.svg"].Content)
	colorStr := string(byName["color-icons.svg"].Content)

	t.Logf("资产体积实测：")
	t.Logf("  style.css      : raw=%d B, gzip=%d B (预算 < 15360 B)", len(byName["style.css"].Content), styleGZ)
	t.Logf("  prose.css      : raw=%d B, gzip=%d B (按需预算 < 3072 B)", len(byName["prose.css"].Content), proseCSSGZ)
	t.Logf("  account.css    : raw=%d B, gzip=%d B (按需预算 < 4096 B)", len(byName["account.css"].Content), accountCSSGZ)
	t.Logf("  app.js         : raw=%d B, gzip=%d B", len(byName["app.js"].Content), appGZ)
	t.Logf("  home.js        : raw=%d B, gzip=%d B", len(byName["home.js"].Content), homeGZ)
	t.Logf("  post.js        : raw=%d B, gzip=%d B", len(byName["post.js"].Content), postGZ)
	t.Logf("  comments.js    : raw=%d B, gzip=%d B (按需预算 < 4608 B)", len(byName["comments.js"].Content), commentsGZ)
	t.Logf("  auth.js        : raw=%d B, gzip=%d B (按需预算 < 5120 B)", len(byName["auth.js"].Content), authGZ)
	t.Logf("  fx.js          : raw=%d B, gzip=%d B (闲时预算 < 2560 B)", len(byName["fx.js"].Content), fxGZ)
	t.Logf("  account.js     : raw=%d B, gzip=%d B (按需预算 < 8192 B)", len(byName["account.js"].Content), accountJSGZ)
	t.Logf("  owo.css        : raw=%d B, gzip=%d B (按需预算 < 3072 B)", len(byName["owo.css"].Content), owoCSSGZ)
	t.Logf("  owo.js         : raw=%d B, gzip=%d B (按需预算 < 3072 B)", len(byName["owo.js"].Content), owoJSGZ)
	t.Logf("  owo.json       : raw=%d B, gzip=%d B (按需预算 < 3072 B)", len(byName["owo.json"].Content), owoJSONGZ)
	t.Logf("  首屏最大JS     : gzip=%d B (预算 < 6912 B)", maxPageJSGZ)
	t.Logf("  首屏JS合计     : gzip=%d B (预算 < 7680 B)", totalJSGZ)
	t.Logf("  sprite.svg     : raw=%d B (预算 < 12288 B), gzip=%d B (预算 < 4096 B)", spriteRaw, spriteGZ)
	t.Logf("  color-icons.svg: raw=%d B (预算 < 49152 B), gzip=%d B (预算 < 16384 B)", colorRaw, colorGZ)
	t.Logf("  TemplateVersion: %s", r.TemplateVersion())

	if styleGZ >= 15*1024 {
		t.Errorf("合并后 style.css gzip 体积 %d B 超出 15 KB 预算", styleGZ)
	}
	if proseCSSGZ >= 3072 {
		t.Errorf("按需加载 prose.css gzip 体积 %d B 超出 3 KB 预算", proseCSSGZ)
	}
	if accountCSSGZ >= 4096 {
		t.Errorf("按需加载 account.css gzip 体积 %d B 超出 4 KB 预算", accountCSSGZ)
	}
	// 新增全站真人页面穿透访问上报（/api/v1/visit，约 +90 B gzip），单页实载上限控制在 6.75 KB（6912 B）以内。
	if maxPageJSGZ >= 6912 {
		t.Errorf("首屏单页实载 JS gzip 体积 %d B 超出 6.75 KB 预算", maxPageJSGZ)
	}
	if totalJSGZ >= 7680 {
		t.Errorf("首屏 JS 总 gzip 体积 %d B 超出 7.5 KB 预算", totalJSGZ)
	}
	if commentsGZ >= 4608 {
		t.Errorf("按需懒加载 comments.js gzip 体积 %d B 超出 4.5 KB 预算", commentsGZ)
	}
	if authGZ >= 5120 {
		t.Errorf("按需懒加载 auth.js gzip 体积 %d B 超出 5 KB 预算", authGZ)
	}
	if fxGZ >= 2560 {
		t.Errorf("闲时增强 fx.js gzip 体积 %d B 超出 2.5 KB 预算", fxGZ)
	}
	if accountJSGZ >= 8192 {
		t.Errorf("按需加载 account.js gzip 体积 %d B 超出 8 KB 预算", accountJSGZ)
	}
	if owoCSSGZ >= 3072 {
		t.Errorf("按需加载 owo.css gzip 体积 %d B 超出 3 KB 预算", owoCSSGZ)
	}
	if owoJSGZ >= 3072 {
		t.Errorf("按需加载 owo.js gzip 体积 %d B 超出 3 KB 预算", owoJSGZ)
	}
	if owoJSONGZ >= 3072 {
		t.Errorf("按需加载 owo.json gzip 体积 %d B 超出 3 KB 预算", owoJSONGZ)
	}
	if spriteRaw >= 12*1024 {
		t.Errorf("sprite.svg 原始体积 %d B 超出 12 KB 预算", spriteRaw)
	}
	if spriteGZ >= 4*1024 {
		t.Errorf("sprite.svg gzip 体积 %d B 超出 4 KB 预算", spriteGZ)
	}
	if colorRaw >= 48*1024 {
		t.Errorf("color-icons.svg 原始体积 %d B 超出 48 KB 预算", colorRaw)
	}
	if colorGZ >= 16*1024 {
		t.Errorf("color-icons.svg gzip 体积 %d B 超出 16 KB 预算", colorGZ)
	}
	for _, mid := range []string{"icon-qq", "icon-wechat", "icon-message", "icon-log-in", "icon-log-out", "icon-mail", "icon-lock", "icon-bell", "icon-trash"} {
		if !strings.Contains(spriteStr, `id="`+mid+`"`) {
			t.Errorf("sprite.svg 缺少线性图标 %s", mid)
		}
		if _, ok := validMonoIcons[mid]; !ok {
			t.Errorf("validMonoIcons 白名单缺少 %s", mid)
		}
	}

	// 验证 60 枚精选多色 SVG 图标全部内置在 color-icons.svg、零 <defs>/url(# 冲突且显式声明 stroke="none"。
	if strings.Contains(spriteStr, "<defs") || strings.Contains(spriteStr, "url(#") {
		t.Errorf("sprite.svg 不允许包含 <defs> 或 url(#...) 全局渐变引用")
	}
	if strings.Contains(colorStr, "<defs") || strings.Contains(colorStr, "url(#") {
		t.Errorf("color-icons.svg 不允许包含 <defs> 或 url(#...) 全局渐变引用，避免多处复用 ID 冲突")
	}
	wantColorIDs := []string{
		"color-home", "color-points", "color-note", "color-rocket",
		"color-folder", "color-archive", "color-link", "color-user",
		"color-book", "color-trend", "color-bell", "color-chat",
		"color-gift", "color-crown", "color-shield", "color-toolbox",
		"color-gallery", "color-tag", "color-calendar", "color-fire",
		"color-code", "color-cloud", "color-compass", "color-search",
		"color-ai", "color-spark", "color-terminal", "color-database",
		"color-server", "color-cpu", "color-git", "color-bug",
		"color-puzzle", "color-globe", "color-mobile", "color-laptop",
		"color-pen", "color-bookmark", "color-news", "color-guide",
		"color-bulb", "color-download", "color-chart", "color-settings",
		"color-clock", "color-lock", "color-music", "color-video",
		"color-game", "color-camera", "color-coffee", "color-plane",
		"color-palette", "color-leaf", "color-star", "color-heart",
		"color-medal", "color-shop", "color-mail", "color-help",
	}
	for _, cid := range wantColorIDs {
		needle := `id="` + cid + `"`
		if !strings.Contains(colorStr, needle) {
			t.Errorf("color-icons.svg 缺少精选彩色图标 %s", cid)
		}
		if _, ok := validColorIcons[cid]; !ok {
			t.Errorf("validColorIcons 白名单缺少 %s", cid)
		}
	}
	if got := strings.Count(colorStr, `stroke="none"`); got < len(wantColorIDs) {
		t.Errorf("color-icons.svg 中彩色图标必须全部显式声明 stroke=\"none\"，期望 >= %d，实际 %d", len(wantColorIDs), got)
	}

	// 验证所有嵌入模板同样不包含 Emoji。
	err = fs.WalkDir(defaultThemeFS(), "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(defaultThemeFS(), p)
		if err != nil {
			return err
		}
		if ok, rn := containsEmoji(string(b)); ok {
			t.Errorf("模板 %s 不允许包含 Emoji 字符 U+%04X", p, rn)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描模板目录失败: %v", err)
	}

	// 验证 AssetManifest 返回拷贝，修改切片不影响内部数据。
	manifest.Files[0].Content[0] ^= 0xFF
	fresh := r.AssetManifest()
	if fresh.Files[0].Content[0] == manifest.Files[0].Content[0] {
		t.Errorf("AssetManifest 未做深拷贝，外部修改污染了渲染器内部资产")
	}
}

func TestRenderAllPagesSemanticsAndSEO(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	cover := domain.CoverImage{URL: "/uploads/2026/11/c1.webp", Width: 1200, Height: 675, Alt: "封面"}
	post1 := samplePost(1, "go-ssg-guide", "Go 静态博客实战", domain.CardModeDefault, []domain.CoverImage{cover})
	post2 := samplePost(2, "sqlite-wal-tips", "SQLite WAL 模式实践", domain.CardModeNone, nil)
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

	tests := []struct {
		name   string
		render func(*bytes.Buffer) error
	}{
		{
			name: "home-page-1",
			render: func(buf *bytes.Buffer) error {
				base := sampleBaseData()
				base.Meta.IsHome = true
				return r.RenderHome(buf, domain.HomePageData{
					BasePageData:  base,
					CarouselPosts: []domain.Post{post1},
					FeaturedPosts: []domain.Post{post1, post2},
					Posts:         []domain.Post{post1, post2},
					Pagination:    domain.Pagination{CurrentPage: 1, TotalPages: 3, TotalItems: 25, NextURL: "/page/2/"},
				})
			},
		},
		{
			name: "post-detail",
			render: func(buf *bytes.Buffer) error {
				base := sampleBaseData()
				base.Breadcrumbs = []domain.BreadcrumbItem{
					{Name: "首页", URL: "/"},
					{Name: "Go 语言", URL: "/categories/go/"},
					{Name: post1.Title, URL: post1.URLPath()},
				}
				return r.RenderPost(buf, domain.PostPageData{
					BasePageData: base,
					Post:         post1,
					PrevPost:     &post2,
					RelatedPosts: []domain.Post{post2},
				})
			},
		},
		{
			name: "list-category",
			render: func(buf *bytes.Buffer) error {
				base := sampleBaseData()
				base.Breadcrumbs = []domain.BreadcrumbItem{{Name: "首页", URL: "/"}, {Name: "Go 语言"}}
				return r.RenderList(buf, domain.ListPageData{
					BasePageData: base,
					Kind:         "category",
					Heading:      "Go 语言",
					Description:  "后端与系统编程笔记",
					Slug:         "go",
					Posts:        []domain.Post{post1},
					Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1, TotalItems: 1, BasePath: "/categories/go"},
				})
			},
		},
		{
			name: "list-tag",
			render: func(buf *bytes.Buffer) error {
				base := sampleBaseData()
				base.Breadcrumbs = []domain.BreadcrumbItem{{Name: "首页", URL: "/"}, {Name: "SEO"}}
				return r.RenderList(buf, domain.ListPageData{
					BasePageData: base,
					Kind:         "tag",
					Heading:      "SEO",
					Slug:         "seo",
					Posts:        []domain.Post{post1},
					Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1, TotalItems: 1, BasePath: "/tags/seo"},
				})
			},
		},
		{
			name: "archives",
			render: func(buf *bytes.Buffer) error {
				base := sampleBaseData()
				base.Breadcrumbs = []domain.BreadcrumbItem{{Name: "首页", URL: "/"}, {Name: "文章归档"}}
				return r.RenderArchives(buf, domain.ArchivesPageData{
					BasePageData: base,
					TotalPosts:   2,
					Groups: []domain.ArchiveGroup{
						{Year: 2026, Month: 11, Posts: []domain.Post{post1, post2}},
					},
				})
			},
		},
		{
			name: "static-page",
			render: func(buf *bytes.Buffer) error {
				base := sampleBaseData()
				base.Breadcrumbs = []domain.BreadcrumbItem{{Name: "首页", URL: "/"}, {Name: "关于"}}
				return r.RenderPage(buf, domain.StaticPageData{
					BasePageData: base,
					Page: domain.Page{
						ID:               1,
						Slug:             "about",
						Title:            "关于本站",
						ContentHTML:      "<p>这是一个由 Go 驱动的极简静态博客。</p>",
						Template:         domain.PageTemplatePage,
						Status:           domain.StatusPublished,
						ContentUpdatedAt: now,
					},
				})
			},
		},
		{
			name: "links-page",
			render: func(buf *bytes.Buffer) error {
				base := sampleBaseData()
				base.Breadcrumbs = []domain.BreadcrumbItem{{Name: "首页", URL: "/"}, {Name: "友链"}}
				return r.RenderLinks(buf, domain.LinksPageData{
					BasePageData: base,
					Page: domain.Page{
						ID:               2,
						Slug:             "links",
						Title:            "友情链接",
						ContentHTML:      "<p>欢迎志同道合的朋友交换友链。</p>",
						Template:         domain.PageTemplateLinks,
						Status:           domain.StatusPublished,
						ContentUpdatedAt: now,
					},
					Links: []domain.Link{
						{ID: 1, Name: "Go 官方博客", URL: "https://go.dev/blog/", Description: "Go 语言官方技术文章", IsActive: true},
						{ID: 2, Name: "示例站点", URL: "https://example.org", Avatar: "/uploads/2026/11/a.webp", Description: "极简博客", IsActive: true},
						{ID: 3, Name: "非法协议", URL: "javascript:alert(1)", Description: "应被安全过滤", IsActive: true},
					},
				})
			},
		},
		{
			name: "search-page",
			render: func(buf *bytes.Buffer) error {
				base := sampleBaseData()
				base.Breadcrumbs = []domain.BreadcrumbItem{{Name: "首页", URL: "/"}, {Name: "站内搜索"}}
				return r.RenderSearch(buf, domain.SearchPageData{BasePageData: base})
			},
		},
		{
			name: "account-page",
			render: func(buf *bytes.Buffer) error {
				base := sampleBaseData()
				base.Breadcrumbs = []domain.BreadcrumbItem{{Name: "首页", URL: "/"}, {Name: "个人中心"}}
				return r.RenderAccount(buf, domain.AccountPageData{BasePageData: base})
			},
		},
		{
			name: "not-found",
			render: func(buf *bytes.Buffer) error {
				return r.RenderNotFound(buf, domain.NotFoundPageData{BasePageData: sampleBaseData()})
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := tc.render(&buf); err != nil {
				t.Fatalf("渲染 %s 失败: %v", tc.name, err)
			}
			assertCommonPageInvariants(t, tc.name, buf.String())
		})
	}
}

func TestSiteVerificationMetaOnlyOnHomePageOne(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	// 1. 首页第 1 页且 Token 合法：必须输出 Google 与 Bing 验证 Meta。
	var home1 bytes.Buffer
	base1 := sampleBaseData()
	base1.Meta.IsHome = true
	if err := r.RenderHome(&home1, domain.HomePageData{
		BasePageData: base1,
		Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 2},
	}); err != nil {
		t.Fatalf("渲染首页第 1 页失败: %v", err)
	}
	h1Str := home1.String()
	if !strings.Contains(h1Str, `<meta name="google-site-verification" content="google_verify_token_12345">`) {
		t.Errorf("首页第 1 页未输出 google-site-verification Meta")
	}
	if !strings.Contains(h1Str, `<meta name="msvalidate.01" content="bing_verify_token_67890">`) {
		t.Errorf("首页第 1 页未输出 msvalidate.01 Meta")
	}

	// 2. 首页第 2 页即使误设 IsHome=true，也绝不输出。
	var home2 bytes.Buffer
	base2 := sampleBaseData()
	base2.Meta.IsHome = true
	if err := r.RenderHome(&home2, domain.HomePageData{
		BasePageData: base2,
		Pagination:   domain.Pagination{CurrentPage: 2, TotalPages: 2},
	}); err != nil {
		t.Fatalf("渲染首页第 2 页失败: %v", err)
	}
	if strings.Contains(home2.String(), "google-site-verification") || strings.Contains(home2.String(), "msvalidate.01") {
		t.Errorf("首页第 2 页不应输出站长验证 Meta")
	}

	// 3. 文章页等非首页即使误设 IsHome=true，也绝不输出。
	var postBuf bytes.Buffer
	basePost := sampleBaseData()
	basePost.Meta.IsHome = true
	if err := r.RenderPost(&postBuf, domain.PostPageData{
		BasePageData: basePost,
		Post:         samplePost(1, "p1", "文章", domain.CardModeNone, nil),
	}); err != nil {
		t.Fatalf("渲染文章页失败: %v", err)
	}
	if strings.Contains(postBuf.String(), "google-site-verification") || strings.Contains(postBuf.String(), "msvalidate.01") {
		t.Errorf("非首页不应输出站长验证 Meta")
	}

	// 4. 非法 Token（含 HTML 标签注入）即使在首页第 1 页也不输出。
	var badBuf bytes.Buffer
	baseBad := sampleBaseData()
	baseBad.Meta.IsHome = true
	baseBad.Site.GoogleSiteVerification = `"><script>alert(1)</script>`
	baseBad.Site.BingSiteVerification = `bad token with space`
	if err := r.RenderHome(&badBuf, domain.HomePageData{
		BasePageData: baseBad,
		Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染非法 Token 首页失败: %v", err)
	}
	if strings.Contains(badBuf.String(), "google-site-verification") || strings.Contains(badBuf.String(), "msvalidate.01") {
		t.Errorf("非法站长验证 Token 不应被输出")
	}
}

func TestHomeCarouselAndRecommendDegradation(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}
	c1 := domain.CoverImage{URL: "/uploads/2026/11/1.webp", Width: 1200, Height: 514, Alt: "图1"}
	c2 := domain.CoverImage{URL: "/uploads/2026/11/2.webp", Width: 1200, Height: 514, Alt: "图2"}
	pImg1 := samplePost(1, "p1", "轮播一", domain.CardModeDefault, []domain.CoverImage{c1})
	pImg2 := samplePost(2, "p2", "轮播二", domain.CardModeDefault, []domain.CoverImage{c2})
	pNoImg := samplePost(3, "p3", "无图文章", domain.CardModeNone, nil)

	// 场景 A：0 篇有效封面轮播 & 0 篇推荐 -> 两者均不渲染且不加载 home.js
	var buf0 bytes.Buffer
	if err := r.RenderHome(&buf0, domain.HomePageData{
		BasePageData:  sampleBaseData(),
		CarouselPosts: []domain.Post{pNoImg},
		FeaturedPosts: nil,
		Posts:         []domain.Post{pNoImg},
		Pagination:    domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("场景 A 渲染失败: %v", err)
	}
	s0 := buf0.String()
	if strings.Contains(s0, `class="carousel"`) || strings.Contains(s0, `class="recommend-section"`) {
		t.Errorf("无有效轮播或推荐文章时对应区块必须整体隐藏")
	}
	if strings.Contains(s0, r.AssetManifest().HomeJS) {
		t.Errorf("无多图轮播时不应加载 home.js")
	}

	// 场景 B：1 篇轮播 -> 静态横幅，无切换箭头与指示点，不加载 home.js，且首帧 eager+high
	var buf1 bytes.Buffer
	if err := r.RenderHome(&buf1, domain.HomePageData{
		BasePageData:  sampleBaseData(),
		CarouselPosts: []domain.Post{pImg1},
		FeaturedPosts: []domain.Post{pImg1, pNoImg},
		Posts:         []domain.Post{pImg1},
		Pagination:    domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("场景 B 渲染失败: %v", err)
	}
	s1 := buf1.String()
	if !strings.Contains(s1, `class="carousel"`) || strings.Contains(s1, "data-carousel") {
		t.Errorf("单篇轮播应渲染静态横幅且不启用 data-carousel")
	}
	if strings.Contains(s1, "carousel-btn") || strings.Contains(s1, "carousel-dots") {
		t.Errorf("单篇轮播不应渲染切换箭头与指示点")
	}
	if strings.Contains(s1, r.AssetManifest().HomeJS) {
		t.Errorf("单篇静态横幅不应加载 home.js")
	}
	if !strings.Contains(s1, `loading="eager" fetchpriority="high"`) {
		t.Errorf("轮播首帧图片必须使用 loading=\"eager\" fetchpriority=\"high\"")
	}
	if !strings.Contains(s1, `recommend-card__media--text`) {
		t.Errorf("推荐卡无封面时应优雅降级为 recommend-card__media--text")
	}

	// 场景 C：多篇轮播 -> 渲染按钮与指示点、加载 home.js、第 1 帧 eager+high、次帧 lazy、无 nofollow
	var buf2 bytes.Buffer
	if err := r.RenderHome(&buf2, domain.HomePageData{
		BasePageData:  sampleBaseData(),
		CarouselPosts: []domain.Post{pImg1, pImg2},
		Posts:         []domain.Post{pImg1},
		Pagination:    domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("场景 C 渲染失败: %v", err)
	}
	s2 := buf2.String()
	if !strings.Contains(s2, "data-carousel") || !strings.Contains(s2, "carousel-btn--prev") || !strings.Contains(s2, "carousel-dots") {
		t.Errorf("多篇轮播缺少 data-carousel、左右切换按钮或指示点")
	}
	if !strings.Contains(s2, r.AssetManifest().HomeJS) {
		t.Errorf("多篇轮播必须按需加载 home.js")
	}
	if strings.Contains(s2, `carousel-slide__link" href="/posts/p1.html" rel="nofollow"`) || strings.Contains(s2, "nofollow") {
		t.Errorf("首页轮播站内链接严禁包含 nofollow")
	}
	if !strings.Contains(s2, `<span class="carousel-title">轮播一</span>`) {
		t.Errorf("轮播标题必须使用非 H1 的 span.carousel-title")
	}
}

func TestPostCardModesAndAutoDegradation(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}
	c1 := domain.CoverImage{URL: "/uploads/1.webp", Width: 800, Height: 600}
	c2 := domain.CoverImage{URL: "/uploads/2.webp", Width: 800, Height: 600}
	c3 := domain.CoverImage{URL: "/uploads/3.webp", Width: 800, Height: 600}

	posts := []domain.Post{
		samplePost(1, "m-default", "默认模式", domain.CardModeDefault, []domain.CoverImage{c1}),
		samplePost(2, "m-single", "大图模式", domain.CardModeSingle, []domain.CoverImage{c1}),
		samplePost(3, "m-multi-ok", "三图模式", domain.CardModeMultiple, []domain.CoverImage{c1, c2, c3}),
		samplePost(4, "m-multi-deg", "三图降级", domain.CardModeMultiple, []domain.CoverImage{c1, c2}),
		samplePost(5, "m-default-deg", "无图降级", domain.CardModeDefault, nil),
		samplePost(6, "m-none", "显式无图", domain.CardModeNone, []domain.CoverImage{c1}),
	}

	var buf bytes.Buffer
	if err := r.RenderHome(&buf, domain.HomePageData{
		BasePageData: sampleBaseData(),
		Posts:        posts,
		Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染卡片模式列表失败: %v", err)
	}
	out := buf.String()

	expects := []string{
		`post-card--default" data-post-id="1"`,
		`post-card--single" data-post-id="2"`,
		`post-card--multiple" data-post-id="3"`,
		`post-card--default" data-post-id="4"`, // multiple 少于 3 图自动降级为 default
		`post-card--none" data-post-id="5"`,    // default 无图自动降级为 none
		`post-card--none" data-post-id="6"`,    // 显式 none 不渲染封面
	}
	for _, want := range expects {
		if !strings.Contains(out, want) {
			t.Errorf("卡片降级结果不符合预期，缺少 %q", want)
		}
	}
}

func TestPostDetailComponentsAndSecurity(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}
	evilTitle := `安全测试 </script><script>alert("xss")</script>`
	c1 := domain.CoverImage{URL: "/uploads/2026/11/hero.webp", Width: 1200, Height: 630, Alt: "头图"}
	post := samplePost(42, "sec-test", evilTitle, domain.CardModeSingle, []domain.CoverImage{c1})

	// 1. 正式发布文章页：检查折叠标题、过期提醒、JSON-LD 注入防护与评论挂载。
	var pubBuf bytes.Buffer
	base := sampleBaseData()
	base.Breadcrumbs = []domain.BreadcrumbItem{
		{Name: "首页", URL: "/"},
		{Name: "Go 语言", URL: "/categories/go/"},
		{Name: evilTitle, URL: post.URLPath()},
	}
	if err := r.RenderPost(&pubBuf, domain.PostPageData{
		BasePageData: base,
		Post:         post,
	}); err != nil {
		t.Fatalf("渲染文章页失败: %v", err)
	}
	out := pubBuf.String()
	ld := assertCommonPageInvariants(t, "post-security", out)

	if strings.Contains(out, `<script>alert("xss")</script>`) {
		t.Fatalf("检测到未转义的脚本注入!")
	}
	if !strings.Contains(out, `<span class="header-post-title" aria-hidden="true">`) {
		t.Errorf("文章页折叠顶栏标题必须渲染为 <span class=\"header-post-title\" aria-hidden=\"true\">")
	}
	if !strings.Contains(out, `data-updated-at="2026-11-18T12:00:00Z" data-threshold-days="180"`) {
		t.Errorf("文章页缺少客户端过期提醒 data-updated-at / data-threshold-days 属性")
	}
	if !strings.Contains(out, `id="comments"`) || !strings.Contains(out, `data-provider="giscus"`) {
		t.Errorf("配置 giscus 后文章页应渲染 #comments 懒加载容器")
	}

	// 验证 JSON-LD 中包含 BlogPosting 与 BreadcrumbList 且标题完整还原。
	graph := ld["@graph"].([]any)
	foundArticle, foundBC := false, false
	for _, n := range graph {
		m := n.(map[string]any)
		switch m["@type"] {
		case "BlogPosting":
			foundArticle = true
			if m["headline"] != evilTitle {
				t.Errorf("BlogPosting headline 不匹配: got %v", m["headline"])
			}
			if m["dateModified"] != "2026-11-18T12:00:00Z" {
				t.Errorf("BlogPosting dateModified 应使用 ContentUpdatedAt: got %v", m["dateModified"])
			}
		case "BreadcrumbList":
			foundBC = true
		}
	}
	if !foundArticle || !foundBC {
		t.Errorf("文章页 JSON-LD 缺少 BlogPosting(%v) 或 BreadcrumbList(%v)", foundArticle, foundBC)
	}

	// 2. 草稿预览模式：顶部草稿提示条 + noindex, nofollow + 无 canonical + 不展示评论与点赞。
	var draftBuf bytes.Buffer
	draftBase := sampleBaseData()
	draftBase.DraftPreview = true
	if err := r.RenderPost(&draftBuf, domain.PostPageData{
		BasePageData: draftBase,
		Post:         post,
	}); err != nil {
		t.Fatalf("渲染草稿预览失败: %v", err)
	}
	draftOut := draftBuf.String()
	if !strings.Contains(draftOut, `class="draft-banner"`) {
		t.Errorf("草稿预览模式缺少顶部提示条")
	}
	if !strings.Contains(draftOut, `<meta name="robots" content="noindex, nofollow">`) {
		t.Errorf("草稿预览模式缺少 noindex, nofollow")
	}
	if strings.Contains(draftOut, `rel="canonical"`) {
		t.Errorf("草稿预览模式严禁输出 rel=\"canonical\"")
	}
	if strings.Contains(draftOut, `data-action="like"`) || strings.Contains(draftOut, `id="comments"`) {
		t.Errorf("草稿预览模式不应输出点赞交互按钮或评论挂载区")
	}
}

func TestSearchDraftAndPaginationSEOInvariants(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	// 1. /search/ 严格无 canonical 且 robots="noindex, nofollow"。
	var searchBuf bytes.Buffer
	if err := r.RenderSearch(&searchBuf, domain.SearchPageData{BasePageData: sampleBaseData()}); err != nil {
		t.Fatalf("渲染搜索页失败: %v", err)
	}
	searchOut := searchBuf.String()
	assertCommonPageInvariants(t, "search-seo", searchOut)
	if strings.Contains(searchOut, `rel="canonical"`) {
		t.Errorf("搜索页 /search/ 违反规范 6.1：不应输出 rel=\"canonical\"")
	}
	if !strings.Contains(searchOut, `<meta name="robots" content="noindex, nofollow">`) {
		t.Errorf("搜索页 /search/ 应默认输出 robots=\"noindex, nofollow\"")
	}

	// 1.5 /account/ 与 /account/settings/ 严格无 canonical、robots="noindex, nofollow" 且按需引入 account.css/account.js。
	var accountBuf bytes.Buffer
	if err := r.RenderAccount(&accountBuf, domain.AccountPageData{BasePageData: sampleBaseData()}); err != nil {
		t.Fatalf("渲染个人中心页失败: %v", err)
	}
	accountOut := accountBuf.String()
	assertCommonPageInvariants(t, "account-seo", accountOut)
	if strings.Contains(accountOut, `rel="canonical"`) {
		t.Errorf("个人中心页 /account/ 不应输出 rel=\"canonical\"")
	}
	if !strings.Contains(accountOut, `<meta name="robots" content="noindex, nofollow">`) {
		t.Errorf("个人中心页 /account/ 应输出 robots=\"noindex, nofollow\"")
	}
	if !strings.Contains(accountOut, "/assets/account.") {
		t.Errorf("个人中心页 /account/ 应引入专属按需 account 资源")
	}
	if strings.Contains(accountOut, `id="acc-tab-settings"`) {
		t.Errorf("个人中心页 /account/ 不应再内嵌账号设置 Tab")
	}

	var settingsBuf bytes.Buffer
	if err := r.RenderAccount(&settingsBuf, domain.AccountPageData{BasePageData: sampleBaseData(), Section: "settings"}); err != nil {
		t.Fatalf("渲染账号设置页失败: %v", err)
	}
	settingsOut := settingsBuf.String()
	assertCommonPageInvariants(t, "account-settings-seo", settingsOut)
	if strings.Contains(settingsOut, `rel="canonical"`) {
		t.Errorf("账号设置页 /account/settings/ 不应输出 rel=\"canonical\"")
	}
	if !strings.Contains(settingsOut, `<meta name="robots" content="noindex, nofollow">`) {
		t.Errorf("账号设置页 /account/settings/ 应输出 robots=\"noindex, nofollow\"")
	}
	if !strings.Contains(settingsOut, `data-account-mode="settings"`) || !strings.Contains(settingsOut, `data-acc-profile-form`) {
		t.Errorf("账号设置页 /account/settings/ 缺少设置表单视图")
	}
	if strings.Contains(settingsOut, `id="acc-tab-messages"`) {
		t.Errorf("账号设置页 /account/settings/ 不应混入站内消息 Tab")
	}

	// 2. /404.html 无 canonical 且 robots="noindex, nofollow"。
	var nfBuf bytes.Buffer
	if err := r.RenderNotFound(&nfBuf, domain.NotFoundPageData{BasePageData: sampleBaseData()}); err != nil {
		t.Fatalf("渲染 404 页失败: %v", err)
	}
	nfOut := nfBuf.String()
	if strings.Contains(nfOut, `rel="canonical"`) {
		t.Errorf("404 页不应输出 rel=\"canonical\"")
	}
	if !strings.Contains(nfOut, `<meta name="robots" content="noindex, nofollow">`) {
		t.Errorf("404 页应默认输出 robots=\"noindex, nofollow\"")
	}

	// 3. 独立页与友链页草稿预览：无 canonical 且 robots="noindex, nofollow"。
	draftPageBase := sampleBaseData()
	draftPageBase.DraftPreview = true
	draftPage := domain.Page{ID: 9, Slug: "about", Title: "关于草稿", ContentHTML: "<p>草稿</p>", Template: domain.PageTemplatePage}

	var pageDraftBuf bytes.Buffer
	if err := r.RenderPage(&pageDraftBuf, domain.StaticPageData{BasePageData: draftPageBase, Page: draftPage}); err != nil {
		t.Fatalf("渲染独立页草稿预览失败: %v", err)
	}
	if strings.Contains(pageDraftBuf.String(), `rel="canonical"`) || !strings.Contains(pageDraftBuf.String(), `<meta name="robots" content="noindex, nofollow">`) {
		t.Errorf("独立页草稿预览应无 canonical 且输出 noindex, nofollow")
	}

	var linksDraftBuf bytes.Buffer
	if err := r.RenderLinks(&linksDraftBuf, domain.LinksPageData{BasePageData: draftPageBase, Page: draftPage}); err != nil {
		t.Fatalf("渲染友链页草稿预览失败: %v", err)
	}
	if strings.Contains(linksDraftBuf.String(), `rel="canonical"`) || !strings.Contains(linksDraftBuf.String(), `<meta name="robots" content="noindex, nofollow">`) {
		t.Errorf("友链页草稿预览应无 canonical 且输出 noindex, nofollow")
	}

	// 4. 首页与分类/标签第 2 页：兜底 robots="noindex, follow"。
	var home2Buf bytes.Buffer
	if err := r.RenderHome(&home2Buf, domain.HomePageData{
		BasePageData: sampleBaseData(),
		Pagination:   domain.Pagination{CurrentPage: 2, TotalPages: 3},
	}); err != nil {
		t.Fatalf("渲染首页第 2 页失败: %v", err)
	}
	if !strings.Contains(home2Buf.String(), `<meta name="robots" content="noindex, follow">`) {
		t.Errorf("首页第 2 页应默认输出 robots=\"noindex, follow\"")
	}

	var list2Buf bytes.Buffer
	if err := r.RenderList(&list2Buf, domain.ListPageData{
		BasePageData: sampleBaseData(),
		Kind:         "category",
		Heading:      "Go 语言",
		Slug:         "go",
		Pagination:   domain.Pagination{CurrentPage: 2, TotalPages: 3, BasePath: "/categories/go"},
	}); err != nil {
		t.Fatalf("渲染分类第 2 页失败: %v", err)
	}
	if !strings.Contains(list2Buf.String(), `<meta name="robots" content="noindex, follow">`) {
		t.Errorf("分类第 2 页应默认输出 robots=\"noindex, follow\"")
	}
}

func TestHomeCarouselLimitFiveAndTwikooConfig(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}
	cover := domain.CoverImage{URL: "/uploads/2026/11/c.webp", Width: 1200, Height: 514, Alt: "封面"}
	var slides []domain.Post
	for i := 1; i <= 7; i++ {
		slides = append(slides, samplePost(int64(i), "p"+string(rune('0'+i)), "轮播"+string(rune('0'+i)), domain.CardModeDefault, []domain.CoverImage{cover}))
	}

	var buf bytes.Buffer
	if err := r.RenderHome(&buf, domain.HomePageData{
		BasePageData:  sampleBaseData(),
		CarouselPosts: slides,
		Pagination:    domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染 7 篇轮播上限测试失败: %v", err)
	}
	out := buf.String()
	if got := strings.Count(out, `class="carousel-slide"`); got != 5 {
		t.Errorf("首页轮播上限应为 5 篇（对齐规范 2.4），实际渲染 %d 篇", got)
	}
	if got := strings.Count(out, `class="carousel-dot"`); got != 5 {
		t.Errorf("首页轮播指示点应为 5 个，实际渲染 %d 个", got)
	}

	// 验证 post.js 透传 Twikoo region/lang 并固定官源地址（无非白名单 script_url），且支持中文 TOC 解码。
	var postJS, styleCSS, proseCSS string
	for _, f := range r.AssetManifest().Files {
		switch f.Name {
		case "post.js":
			postJS = string(f.Content)
		case "style.css":
			styleCSS = string(f.Content)
		case "prose.css":
			proseCSS = string(f.Content)
		}
	}
	if strings.Contains(postJS, "script_url") {
		t.Errorf("post.js 不应读取非白名单字段 script_url")
	}
	if !strings.Contains(postJS, "region: c.region") || !strings.Contains(postJS, "lang: c.lang") {
		t.Errorf("post.js 的 twikoo.init 必须透传 region 与 lang")
	}
	if !strings.Contains(postJS, "decodeURIComponent") {
		t.Errorf("post.js TOC 高亮必须使用 decodeURIComponent 兼容中文标题锚点")
	}
	if !strings.Contains(styleCSS, "--bg-page:#1e1f22") || !strings.Contains(styleCSS, "--color-brand:#409eff") {
		t.Errorf("tokens.css 默认应采用经典蓝品牌色 #409eff 与暗色页底 #1e1f22")
	}
	if !strings.Contains(styleCSS, "--text-muted:#5c6470") || !strings.Contains(styleCSS, "--color-brand-text:#006bd8") || !strings.Contains(styleCSS, "--tag-green-fg:#116329") {
		t.Errorf("tokens.css 必须提供满足 WCAG AA >= 4.5:1 的文本、经典蓝文字、绿色胶囊与次要色 Token")
	}
	if !strings.Contains(styleCSS, "--code-bg:#282c34") {
		t.Errorf("tokens.css 应提供全天候深色 One Dark 代码块背景 #282c34")
	}
	if !strings.Contains(styleCSS, ".site-container{flex:1 0 auto;display:grid;grid-template-columns:minmax(0,1fr) var(--aside-w)") {
		t.Errorf(".site-container 必须采用 CSS Grid 固定两列轨道以彻底避免流式 HTML 解析触发 CLS")
	}
	if !strings.Contains(styleCSS, ".site-footer__meta a{color:var(--text-footer-strong);text-decoration:underline") {
		t.Errorf("页脚 ICP 外链必须具备下划线以满足 WCAG link-in-text-block")
	}
	if !strings.Contains(styleCSS, ".recommend-card__title a{display:-webkit-box;-webkit-line-clamp:2") {
		t.Errorf("推荐卡标题链接自身必须约束 2 行截断，防止点击区向下覆盖分类胶囊")
	}
	if !strings.Contains(proseCSS, ".prose a{color:var(--color-brand-text);text-decoration:underline") {
		t.Errorf(".prose a 必须具备非颜色下划线标识以满足 WCAG link-in-text-block")
	}
	if strings.Contains(out, "/assets/prose.") {
		t.Errorf("首页不应按需加载正文样式 prose.css")
	}
	if !strings.Contains(styleCSS, ".carousel-dot{min-width:24px;min-height:24px") {
		t.Errorf(".carousel-dot 必须提供 >= 24x24px 触控热区以满足 WCAG target-size")
	}
	if !strings.Contains(styleCSS, ".links-grid{display:grid;grid-template-columns:repeat(3,minmax(0,1fr))") || !strings.Contains(styleCSS, ".link-card{min-width:0;overflow:hidden") {
		t.Errorf("友链网格必须使用 minmax(0,1fr) 与 min-width:0 防止长简介撑爆溢宽")
	}

	// 验证未配置 SiteFavicon 时输出默认经典蓝内联 SVG Favicon，且文章页/独立页关闭态灯箱无空 src=""。
	baseNoFav := sampleBaseData()
	baseNoFav.Site.SiteFavicon = ""
	var postOut bytes.Buffer
	if err := r.RenderPost(&postOut, domain.PostPageData{
		BasePageData: baseNoFav,
		Post:         samplePost(99, "cn-toc", "中文目录文章", domain.CardModeNone, nil),
	}); err != nil {
		t.Fatalf("渲染文章页失败: %v", err)
	}
	pHTML := postOut.String()
	if !strings.Contains(pHTML, "/assets/prose.") {
		t.Errorf("文章页应按需加载正文样式 prose.css")
	}
	if !strings.Contains(pHTML, `rel="icon" type="image/svg+xml" href="data:image/svg+xml,`) || !strings.Contains(pHTML, `%23409eff`) {
		t.Errorf("未配置 SiteFavicon 时应输出默认经典蓝内联 SVG Favicon 避免 /favicon.ico 404")
	}
	if strings.Contains(pHTML, `class="lightbox__img" src=""`) {
		t.Errorf("关闭态灯箱 <img> 不应包含空 src=\"\" 属性")
	}
}

func TestThemeVisualElements(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}
	cover := domain.CoverImage{URL: "/uploads/2026/11/hero.webp", Width: 1200, Height: 675, Alt: "封面"}
	var sevenPosts []domain.Post
	for i := 1; i <= 7; i++ {
		sevenPosts = append(sevenPosts, samplePost(int64(i), "post-"+string(rune('0'+i)), "测试文章"+string(rune('0'+i)), domain.CardModeDefault, []domain.CoverImage{cover}))
	}

	// 1. 首页开启 Hero + 7 篇推荐（上限 6 篇）+ 7 篇热门（上限 5 篇）+ 全宽友链条 + 双栏深色页脚与建站运行天数。
	base := sampleBaseData()
	base.Meta.IsHome = true
	base.Site.ShowHero = true
	base.Site.HeroImage = "/uploads/2026/11/banner.webp"
	base.Sidebar.HotPosts = sevenPosts

	var homeBuf bytes.Buffer
	if err := r.RenderHome(&homeBuf, domain.HomePageData{
		BasePageData:  base,
		FeaturedPosts: sevenPosts,
		Posts:         sevenPosts[:2],
		Pagination:    domain.Pagination{CurrentPage: 1, TotalPages: 2, TotalItems: 14, NextURL: "/page/2/"},
	}); err != nil {
		t.Fatalf("渲染改版首页失败: %v", err)
	}
	hOut := homeBuf.String()
	assertCommonPageInvariants(t, "theme-home-hero", hOut)

	for _, want := range []string{
		`class="header-progress"`,
		`class="header-theme-btn"`,
		`class="site-hero"`,
		`class="site-hero__bg" src="/uploads/2026/11/banner.webp"`,
		`class="site-hero__wave"`,
		`viewBox="0 24 150 28"`,
		`id="hero-wave-path"`,
		`class="site-hero__parallax"`,
		`<use href="#hero-wave-path" x="48" y="0"/>`,
		`<use href="#hero-wave-path" x="48" y="3"/>`,
		`<use href="#hero-wave-path" x="48" y="5"/>`,
		`<use href="#hero-wave-path" x="48" y="7"/>`,
		`<h2 class="section-heading">推荐文章</h2>`,
		`<h2 class="section-heading">最新发布</h2>`,
		`<div class="section-heading">热门文章</div>`,
		`<div class="section-heading">标签云</div>`,
		`class="recommend-card__badge"`,
		`class="meta-dot"`,
		`class="hot-banner__ribbon"`,
		`#color-home"`,
		`#color-archive"`,
		`#color-calendar"`,
		`#color-user"`,
		`#color-link"`,
		`href="/links/"`,
		`data-founded-at="2023-05-01"`,
		`class="footer-social-btn"`,
	} {
		if !strings.Contains(hOut, want) {
			t.Errorf("改版首页缺少关键视觉元素 %q", want)
		}
	}
	if got := strings.Count(hOut, `<use href="#hero-wave-path"`); got != 4 {
		t.Errorf("Hero 动态视差波浪应包含 4 层 <use>，实际渲染 %d 层", got)
	}
	var styleCSS string
	for _, f := range r.AssetManifest().Files {
		if f.Name == "style.css" {
			styleCSS = string(f.Content)
			break
		}
	}
	for _, wantCSS := range []string{
		"@keyframes hero-wave-move",
		"translate3d(-90px,0,0)",
		"translate3d(85px,0,0)",
		"fill:var(--bg-page)",
		"animation-duration:7s",
		"animation-duration:10s",
		"animation-duration:13s",
		"animation-duration:20s",
		".site-hero__parallax > use{animation:none}",
	} {
		if !strings.Contains(styleCSS, wantCSS) {
			t.Errorf("style.css 缺少 Hero 多层动态波浪规则 %q", wantCSS)
		}
	}
	if got := strings.Count(hOut, `class="surface-card recommend-card"`); got != 6 {
		t.Errorf("首页 3 列推荐卡上限应为 6 篇，实际渲染 %d 篇", got)
	}
	if got := strings.Count(hOut, `class="hot-banner"`); got != 5 {
		t.Errorf("侧栏热门横幅卡上限应为 5 篇，实际渲染 %d 篇", got)
	}

	// 2. 首页关闭 ShowHero 且传入非法 HeroImage / 非法 SiteFoundedAt：回退紧凑可见 H1 且不输出非法属性。
	baseNoHero := sampleBaseData()
	baseNoHero.Meta.IsHome = true
	baseNoHero.Site.ShowHero = false
	baseNoHero.Site.HeroImage = "javascript:alert(1)"
	baseNoHero.Site.SiteFoundedAt = "2026-02-30"

	var noHeroBuf bytes.Buffer
	if err := r.RenderHome(&noHeroBuf, domain.HomePageData{
		BasePageData: baseNoHero,
		Posts:        sevenPosts[:1],
		Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染关闭 Hero 首页失败: %v", err)
	}
	nhOut := noHeroBuf.String()
	assertCommonPageInvariants(t, "theme-home-no-hero", nhOut)
	if strings.Contains(nhOut, `class="site-hero"`) || !strings.Contains(nhOut, `class="home-hero__title"`) {
		t.Errorf("ShowHero=false 时应隐藏全宽 Hero 并回退紧凑可见 home-hero H1")
	}
	if strings.Contains(nhOut, `data-founded-at=`) || strings.Contains(nhOut, `footer-links-bar`) {
		t.Errorf("非法建站日期不应输出且全站不应再包含页脚友链横条")
	}

	// 2b. 无 HeroImage 且无轮播时，首页推荐区前 3 张封面应启用 eager + fetchpriority="high" 保护 LCP。
	baseEagerRec := sampleBaseData()
	baseEagerRec.Meta.IsHome = true
	baseEagerRec.Site.ShowHero = true
	baseEagerRec.Site.HeroImage = ""
	var eagerRecBuf bytes.Buffer
	if err := r.RenderHome(&eagerRecBuf, domain.HomePageData{
		BasePageData:  baseEagerRec,
		FeaturedPosts: sevenPosts[:4],
		Posts:         sevenPosts[:1],
		Pagination:    domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染推荐图优先加载首页失败: %v", err)
	}
	if got := strings.Count(eagerRecBuf.String(), `loading="eager" fetchpriority="high"`); got != 3 {
		t.Errorf("无轮播与无 Hero 背景图时，首屏推荐区前 3 张封面应启用 eager + fetchpriority=high，实际命中 %d 处", got)
	}

	// 3. 文章页：TOC 紧跟博主卡后、橙色圆环结构、独立博主签名条、4 列纯图相关推荐卡（传入 6 篇上限 4 篇）。
	postBase := sampleBaseData()
	postBase.Breadcrumbs = []domain.BreadcrumbItem{{Name: "首页", URL: "/"}, {Name: "Go 语言", URL: "/categories/go/"}, {Name: "正文"}}
	var postBuf bytes.Buffer
	if err := r.RenderPost(&postBuf, domain.PostPageData{
		BasePageData: postBase,
		Post:         sevenPosts[0],
		PrevPost:     &sevenPosts[1],
		NextPost:     &sevenPosts[2],
		RelatedPosts: sevenPosts[:6],
	}); err != nil {
		t.Fatalf("渲染改版文章页失败: %v", err)
	}
	pOut := postBuf.String()
	assertCommonPageInvariants(t, "theme-post", pOut)
	for _, want := range []string{
		`class="breadcrumb__icon"`,
		`class="aside-block aside-toc-slot"`,
		`class="toc-tree"`,
		`class="surface-card post-signature"`,
		`<h2 class="section-heading">相关推荐</h2>`,
		`class="related-tile"`,
	} {
		if !strings.Contains(pOut, want) {
			t.Errorf("改版文章页缺少关键视觉元素 %q", want)
		}
	}
	if got := strings.Count(pOut, `class="related-tile"`); got != 4 {
		t.Errorf("文章页 4 列相关推荐上限应为 4 篇，实际渲染 %d 篇", got)
	}
	// 验证 TOC 在 HTML 顺序上位于博主卡之后、热门文章之前。
	authorIdx := strings.Index(pOut, `class="surface-card author-card"`)
	tocIdx := strings.Index(pOut, `class="aside-block aside-toc-slot"`)
	hotIdx := strings.Index(pOut, `<div class="section-heading">热门文章</div>`)
	if !(authorIdx > 0 && tocIdx > authorIdx && hotIdx > tocIdx) {
		t.Errorf("文章页侧栏顺序应为 博主卡 -> 文章目录 TOC -> 热门文章 (idx: author=%d, toc=%d, hot=%d)", authorIdx, tocIdx, hotIdx)
	}
}

func TestCustomNavigationAndOverflowContract(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	// 1. 空配置默认导航：含彩色图标、分类二级下拉、独立页（about/links/自定义页）。
	baseDef := sampleBaseData()
	baseDef.Meta.IsHome = true
	baseDef.Nav.Pages = append(baseDef.Nav.Pages, domain.Page{
		ID: 3, Slug: "projects", Title: "项目集", Template: domain.PageTemplatePage, Status: domain.StatusPublished, ShowInNav: true,
	})
	var defBuf bytes.Buffer
	if err := r.RenderHome(&defBuf, domain.HomePageData{
		BasePageData: baseDef,
		Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染默认导航首页失败: %v", err)
	}
	defOut := defBuf.String()
	assertCommonPageInvariants(t, "nav-default", defOut)
	for _, want := range []string{
		`class="icon-color"`,
		`#color-home"`,
		`#color-archive"`,
		`#color-calendar"`,
		`#color-user"`,
		`#color-link"`,
		`#color-folder"`,
		`href="/projects/"`,
		`class="mobile-drawer__cover"`,
		`class="surface-card mobile-drawer__card mobile-drawer__profile" data-drawer-profile`,
		`class="mobile-drawer__acc"`,
		`id="nav-overflow-more"`,
	} {
		if !strings.Contains(defOut, want) {
			t.Errorf("默认彩色导航缺少预期标记 %q", want)
		}
	}

	// 2. 自定义 Site.NavItems：支持彩色图标、单色图标、空图标、二级下拉、外链 OpenNew、并拦截非法 URL/图标/三级嵌套。
	baseCustom := sampleBaseData()
	baseCustom.Meta.IsHome = true
	baseCustom.Site.NavItems = []domain.NavItem{
		{ID: "n1", Label: "首页", URL: "/", Icon: "color-home"},
		{
			ID: "n2", Label: "探索", URL: "#", Icon: "color-compass", OpenNew: true,
			Children: []domain.NavItem{
				{ID: "n2-1", Label: "AI 专栏", URL: "/categories/ai/", Icon: "color-points"},
				{ID: "n2-2", Label: "GitHub", URL: "https://github.com/zblog", Icon: "icon-github", OpenNew: true},
				{ID: "n2-bad", Label: "恶意子项", URL: "javascript:alert(1)", Icon: "color-fire"},
				{
					ID: "n2-3", Label: "含三级嵌套", URL: "/archives/", Icon: "",
					Children: []domain.NavItem{{ID: "n2-3-1", Label: "不应出现的三级", URL: "/evil-l3/"}},
				},
			},
		},
		{ID: "n3", Label: "非法一级", URL: "javascript:alert(2)", Icon: "color-fire"},
		{
			ID: "n4", Label: "实战项目", URL: "/projects/", Icon: "color-rocket",
			Children: []domain.NavItem{
				{ID: "n4-1", Label: "工具集", URL: "/projects/tools/", Icon: "color-toolbox"},
			},
		},
		{ID: "n5", Label: "非法图标项", URL: "/notes/", Icon: `"><script>alert(1)</script>`},
		{ID: "n6", Label: "外部文档", URL: "https://go.dev/doc/", Icon: "color-book", OpenNew: true},
	}

	var customBuf bytes.Buffer
	if err := r.RenderHome(&customBuf, domain.HomePageData{
		BasePageData: baseCustom,
		Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染自定义导航首页失败: %v", err)
	}
	cOut := customBuf.String()
	assertCommonPageInvariants(t, "nav-custom", cOut)

	for _, want := range []string{
		`#color-compass"`,
		`#color-points"`,
		`#color-rocket"`,
		`#color-book"`,
		`class="icon" aria-hidden="true"><use href="` + r.AssetManifest().SpriteSVG + `#icon-github"`,
		`href="https://github.com/zblog" target="_blank" rel="noopener noreferrer"`,
		`href="https://go.dev/doc/" target="_blank" rel="noopener noreferrer"`,
		`href="/projects/"`,
		`class="mobile-drawer__link mobile-drawer__root" href="/projects/"`,
		`class="mobile-drawer__toggle"`,
		`href="/notes/"`,
	} {
		if !strings.Contains(cOut, want) {
			t.Errorf("自定义导航缺少预期渲染片段 %q", want)
		}
	}
	if strings.Contains(cOut, `mobile-drawer__link--parent`) {
		t.Errorf("移动抽屉子节点列表不应再重复包含根节点")
	}
	if strings.Index(cOut, `class="surface-card mobile-drawer__card mobile-drawer__nav"`) > strings.Index(cOut, `data-auth-mobile-slot`) {
		t.Errorf("移动端登录/账号操作卡应位于导航卡之后")
	}
	for _, forbidden := range []string{"恶意子项", "非法一级", "javascript:alert", "不应出现的三级", "/evil-l3/", `<script>alert(1)`} {
		if strings.Contains(cOut, forbidden) {
			t.Errorf("自定义导航未拦截非法配置项 %q", forbidden)
		}
	}

	// 3. 全部自定义项均非法时安全回退默认彩色导航。
	baseAllBad := sampleBaseData()
	baseAllBad.Meta.IsHome = true
	baseAllBad.Site.NavItems = []domain.NavItem{
		{ID: "bad1", Label: "XSS", URL: "javascript:void(0)"},
		{ID: "bad2", Label: "   ", URL: "/empty-label/"},
	}
	var fbBuf bytes.Buffer
	if err := r.RenderHome(&fbBuf, domain.HomePageData{
		BasePageData: baseAllBad,
		Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染非法全回退导航失败: %v", err)
	}
	fbOut := fbBuf.String()
	if !strings.Contains(fbOut, `#color-home"`) || !strings.Contains(fbOut, `href="/archives/"`) {
		t.Errorf("全部自定义导航非法时应安全回退至带彩色图标的默认导航")
	}

	// 4. 验证独立友链页 /links/ 依然完整保留并正常渲染 .links-grid（同时页面无 .footer-links-bar）。
	var linksBuf bytes.Buffer
	if err := r.RenderLinks(&linksBuf, domain.LinksPageData{
		BasePageData: sampleBaseData(),
		Page:         domain.Page{ID: 2, Slug: "links", Title: "友情链接", Template: domain.PageTemplateLinks, Status: domain.StatusPublished},
		Links:        []domain.Link{{ID: 1, Name: "Go 官方", URL: "https://go.dev", Description: "Go 语言官网", IsActive: true}},
	}); err != nil {
		t.Fatalf("渲染独立友链页失败: %v", err)
	}
	lOut := linksBuf.String()
	assertCommonPageInvariants(t, "links-no-footer-bar", lOut)
	if !strings.Contains(lOut, `class="links-grid"`) || !strings.Contains(lOut, `https://go.dev`) {
		t.Errorf("独立友链页 /links/ 的友链网格必须完整保留")
	}
}

func TestThemeColorNavMaxVisibleAndLoadingAnimations(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	// 1. 主题主色动态派生（默认经典蓝 #409eff、自定义暖橙 #ff5500、翠绿 #10b981、非法色回退）。
	colorCases := []struct {
		name      string
		input     string
		wantBrand string
	}{
		{name: "default-blue", input: "", wantBrand: "#409eff"},
		{name: "custom-orange", input: "#ff5500", wantBrand: "#ff5500"},
		{name: "custom-emerald", input: "#10b981", wantBrand: "#10b981"},
		{name: "invalid-fallback", input: `red"><script>`, wantBrand: "#409eff"},
	}
	for _, tc := range colorCases {
		base := sampleBaseData()
		base.Meta.IsHome = true
		base.Site.SiteFavicon = ""
		base.Site.ThemeColor = tc.input
		var buf bytes.Buffer
		if err := r.RenderHome(&buf, domain.HomePageData{
			BasePageData: base,
			Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
		}); err != nil {
			t.Fatalf("[%s] 渲染失败: %v", tc.name, err)
		}
		out := buf.String()
		assertCommonPageInvariants(t, tc.name, out)
		pal := domain.DeriveThemePalette(tc.wantBrand)
		for _, want := range []string{
			`<style id="zblog-theme-vars">`,
			"--color-brand:" + pal.Brand,
			"--color-brand-text:" + pal.BrandText,
			"--color-brand-solid:" + pal.BrandSolid,
			"--color-brand-on-dark:" + pal.DarkBrandText,
			"%23" + strings.TrimPrefix(pal.Brand, "#"),
		} {
			if !strings.Contains(out, want) {
				t.Errorf("[%s] 缺少动态主题色输出 %q", tc.name, want)
			}
		}
	}

	// 2. 桌面端导航默认最大显示 4 个（含「更多 ▾」），超出从第 4 个起自动静态折入「更多 ▾」。
	makeNav := func(n int) []domain.NavItem {
		items := make([]domain.NavItem, 0, n)
		for i := 1; i <= n; i++ {
			it := domain.NavItem{
				ID:    "n" + string(rune('0'+i)),
				Label: "菜单" + string(rune('0'+i)),
				URL:   "/m" + string(rune('0'+i)) + "/",
				Icon:  "color-home",
			}
			if i == 5 {
				it.Children = []domain.NavItem{
					{ID: "n5-1", Label: "子菜单A", URL: "/sub-a/", Icon: "color-tag"},
				}
			}
			items = append(items, it)
		}
		return items
	}

	// 2a. N = 4（默认上限 4）：4 项全展示，#nav-overflow-more 隐藏且无静态预折叠项。
	base4 := sampleBaseData()
	base4.Meta.IsHome = true
	base4.Site.NavItems = makeNav(4)
	var b4 bytes.Buffer
	if err := r.RenderHome(&b4, domain.HomePageData{BasePageData: base4, Pagination: domain.Pagination{CurrentPage: 1, TotalPages: 1}}); err != nil {
		t.Fatalf("渲染 N=4 导航失败: %v", err)
	}
	o4 := b4.String()
	assertCommonPageInvariants(t, "nav-max-4-exact", o4)
	if got := strings.Count(o4, ` data-nav-item`); got != 4 {
		t.Errorf("N=4 且默认上限 4 时顶栏主项应为 4 个，实际 %d", got)
	}
	if !strings.Contains(o4, `id="nav-overflow-more" hidden`) {
		t.Errorf("N=4 且默认上限 4 时 #nav-overflow-more 应为 hidden")
	}
	if got := strings.Count(o4, `data-nav-static`); got != 0 {
		t.Errorf("N=4 时不应产生静态预折叠项，实际 %d", got)
	}

	// 2b. N = 7（默认上限 4）：主栏恰 3 项 + #nav-overflow-more 可见 + 4 个静态预折叠项（含第 5 项子菜单分组）。
	base7 := sampleBaseData()
	base7.Meta.IsHome = true
	base7.Site.NavItems = makeNav(7)
	var b7 bytes.Buffer
	if err := r.RenderHome(&b7, domain.HomePageData{BasePageData: base7, Pagination: domain.Pagination{CurrentPage: 1, TotalPages: 1}}); err != nil {
		t.Fatalf("渲染 N=7 导航失败: %v", err)
	}
	o7 := b7.String()
	assertCommonPageInvariants(t, "nav-max-4-overflow-7", o7)
	if got := strings.Count(o7, ` data-nav-item`); got != 3 {
		t.Errorf("N=7 且默认上限 4 时顶栏主项应为 3 个（+更多=4），实际 %d", got)
	}
	if strings.Contains(o7, `id="nav-overflow-more" hidden`) {
		t.Errorf("N=7 超出上限 4 时 #nav-overflow-more 必须直接显示（非 hidden）")
	}
	if got := strings.Count(o7, `data-nav-static`); got != 4 {
		t.Errorf("N=7 超出上限 4 时应有 4 个预折叠项进入 #nav-overflow-menu，实际 %d", got)
	}
	if !strings.Contains(o7, `href="/sub-a/"`) {
		t.Errorf("被折叠进「更多 ▾」的带子菜单项必须完整保留子链接 /sub-a/")
	}

	// 2c. 自定义 NavMaxVisible = 6 且 N = 7：主栏恰 5 项 + 2 个预折叠项。
	base6 := sampleBaseData()
	base6.Meta.IsHome = true
	base6.Site.NavMaxVisible = 6
	base6.Site.NavItems = makeNav(7)
	var b6 bytes.Buffer
	if err := r.RenderHome(&b6, domain.HomePageData{BasePageData: base6, Pagination: domain.Pagination{CurrentPage: 1, TotalPages: 1}}); err != nil {
		t.Fatalf("渲染 NavMaxVisible=6 失败: %v", err)
	}
	o6 := b6.String()
	if got := strings.Count(o6, ` data-nav-item`); got != 5 {
		t.Errorf("NavMaxVisible=6 且 N=7 时顶栏主项应为 5 个，实际 %d", got)
	}
	if got := strings.Count(o6, `data-nav-static`); got != 2 {
		t.Errorf("NavMaxVisible=6 且 N=7 时预折叠项应为 2 个，实际 %d", got)
	}

	// 3. 页面加载动画 4 款 + none + 非法回退。
	loaderCases := []struct {
		setting string
		want    []string
		absent  []string
	}{
		{setting: "", want: []string{`id="zblog-loader"`, `page-loader--concise`, `class="loader-ring"`, `<noscript><style>.page-loader{display:none}</style></noscript>`}},
		{setting: "concise", want: []string{`page-loader--concise`, `class="loader-ring"`}},
		{setting: "lollipop", want: []string{`page-loader--lollipop`, `class="loader-lolli"`}},
		{setting: "taiji", want: []string{`page-loader--taiji`, `class="loader-taiji"`}, absent: []string{"fonts.googleapis.com"}},
		{setting: "device", want: []string{`page-loader--device`, `class="loader-dev"`, `class="dv-a"`}},
		{setting: "yuanshen", want: []string{`page-loader--concise`, `class="loader-ring"`}},
		{setting: "none", absent: []string{`id="zblog-loader"`, `class="page-loader`}},
	}
	for _, lc := range loaderCases {
		base := sampleBaseData()
		base.Meta.IsHome = true
		base.Site.LoadingAnimation = lc.setting
		var buf bytes.Buffer
		if err := r.RenderHome(&buf, domain.HomePageData{
			BasePageData: base,
			Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
		}); err != nil {
			t.Fatalf("[loader=%s] 渲染失败: %v", lc.setting, err)
		}
		out := buf.String()
		assertCommonPageInvariants(t, "loader-"+lc.setting, out)
		for _, w := range lc.want {
			if !strings.Contains(out, w) {
				t.Errorf("[loader=%s] 缺少预期片段 %q", lc.setting, w)
			}
		}
		for _, a := range lc.absent {
			if strings.Contains(out, a) {
				t.Errorf("[loader=%s] 不应包含片段 %q", lc.setting, a)
			}
		}
	}
}

func TestAuthorSocialAndBuiltinComments(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	var commentsURL string
	for _, f := range r.AssetManifest().Files {
		if f.Name == "comments.js" {
			commentsURL = f.URLPath
		}
	}
	if !strings.HasPrefix(commentsURL, "/assets/comments.") || !strings.HasSuffix(commentsURL, ".js") {
		t.Fatalf("AssetManifest 未导出带内容哈希的 comments.js: %q", commentsURL)
	}

	// 1. 博主 GitHub / QQ / 微信展示、与 AuthorSameAs 去重、以及 JSON-LD Person.sameAs 合并去重。
	base := sampleBaseData()
	base.Meta.IsHome = true
	base.Site.AuthorName = "示例博主"
	base.Site.AuthorGitHub = "https://github.com/example-author"
	base.Site.AuthorQQ = "100000001"
	base.Site.AuthorWechat = "demo_wechat"
	base.Site.AuthorSameAs = []string{"https://github.com/example-author/", "https://x.com/example_author", "javascript:alert(1)"}
	base.Site.CommentProvider = "builtin"
	base.Site.CommentConfigJSON = "{}"

	var homeBuf bytes.Buffer
	if err := r.RenderHome(&homeBuf, domain.HomePageData{
		BasePageData: base,
		Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染博主社交信息首页失败: %v", err)
	}
	hOut := homeBuf.String()
	ld := assertCommonPageInvariants(t, "author-social", hOut)

	// 侧栏 + 页脚各应出现 1 次 GitHub（去重后共 2 处 href），以及 QQ / 微信一键复制按钮各 2 处。
	if got := strings.Count(hOut, `href="https://github.com/example-author"`); got != 2 {
		t.Errorf("GitHub 链接应与 AuthorSameAs 去重并在侧栏与页脚各渲染 1 次（共 2 次），实际 %d 次", got)
	}
	if got := strings.Count(hOut, `data-copy-value="100000001" data-copy-label="QQ"`); got != 2 {
		t.Errorf("QQ 一键复制按钮应在侧栏与页脚各渲染 1 次（共 2 次），实际 %d 次", got)
	}
	if got := strings.Count(hOut, `data-copy-value="demo_wechat" data-copy-label="微信"`); got != 2 {
		t.Errorf("微信一键复制按钮应在侧栏与页脚各渲染 1 次（共 2 次），实际 %d 次", got)
	}
	for _, want := range []string{`#icon-qq"`, `#icon-wechat"`, `href="https://x.com/example_author"`} {
		if !strings.Contains(hOut, want) {
			t.Errorf("首页缺少博主社交元素 %q", want)
		}
	}

	// 验证 JSON-LD Person.sameAs 合并去重 AuthorGitHub + AuthorSameAs 且过滤非法协议。
	var personSameAs []any
	for _, n := range ld["@graph"].([]any) {
		m := n.(map[string]any)
		if m["@type"] == "Person" {
			personSameAs, _ = m["sameAs"].([]any)
		}
	}
	if len(personSameAs) != 2 || personSameAs[0] != "https://github.com/example-author" || personSameAs[1] != "https://x.com/example_author" {
		t.Errorf("Person.sameAs 合并去重结果不符合预期: %#v", personSameAs)
	}

	// 2. 文章页内置评论容器：带 data-provider="builtin"、data-target-type="post"、data-target-id 与懒加载脚本路径。
	var postBuf bytes.Buffer
	if err := r.RenderPost(&postBuf, domain.PostPageData{
		BasePageData: base,
		Post:         samplePost(42, "builtin-cmt", "内置评论测试文章", domain.CardModeNone, nil),
	}); err != nil {
		t.Fatalf("渲染内置评论文章页失败: %v", err)
	}
	pOut := postBuf.String()
	assertCommonPageInvariants(t, "post-builtin-comments", pOut)
	for _, want := range []string{
		`id="comments" class="comments-section surface-card" data-provider="builtin" data-target-type="post" data-target-id="42" data-comments-src="` + commentsURL + `"`,
		`#icon-message"`,
	} {
		if !strings.Contains(pOut, want) {
			t.Errorf("文章页内置评论区缺少预期片段 %q", want)
		}
	}
	// 首屏 HTML 不应直接插入 <script src="/assets/comments.*.js">（必须由视口按需加载）。
	if strings.Contains(pOut, `<script src="`+commentsURL) {
		t.Errorf("内置评论脚本 comments.js 必须通过视口按需懒加载，不应直接首屏同步注入")
	}

	// 3. 普通独立页内置评论容器：带 data-target-type="page" 与 Page.ID。
	var pageBuf bytes.Buffer
	if err := r.RenderPage(&pageBuf, domain.StaticPageData{
		BasePageData: base,
		Page:         domain.Page{ID: 7, Slug: "about", Title: "关于本站", ContentHTML: "<p>关于页</p>", Template: domain.PageTemplatePage, Status: domain.StatusPublished},
	}); err != nil {
		t.Fatalf("渲染内置评论独立页失败: %v", err)
	}
	pgOut := pageBuf.String()
	assertCommonPageInvariants(t, "page-builtin-comments", pgOut)
	if !strings.Contains(pgOut, `id="comments" class="comments-section surface-card" data-provider="builtin" data-target-type="page" data-target-id="7" data-comments-src="`+commentsURL+`"`) {
		t.Errorf("普通独立页未正确输出内置评论懒加载容器")
	}

	// 4. CommentProvider="none" 时文章页与独立页均不渲染评论区。
	baseNone := base
	baseNone.Site.CommentProvider = "none"
	var nonePostBuf, nonePageBuf bytes.Buffer
	if err := r.RenderPost(&nonePostBuf, domain.PostPageData{
		BasePageData: baseNone,
		Post:         samplePost(42, "no-cmt", "关闭评论文章", domain.CardModeNone, nil),
	}); err != nil {
		t.Fatalf("渲染关闭评论文章页失败: %v", err)
	}
	if err := r.RenderPage(&nonePageBuf, domain.StaticPageData{
		BasePageData: baseNone,
		Page:         domain.Page{ID: 7, Slug: "about", Title: "关于", ContentHTML: "<p>关于</p>", Template: domain.PageTemplatePage, Status: domain.StatusPublished},
	}); err != nil {
		t.Fatalf("渲染关闭评论独立页失败: %v", err)
	}
	if strings.Contains(nonePostBuf.String(), `id="comments"`) || strings.Contains(nonePageBuf.String(), `id="comments"`) {
		t.Errorf("CommentProvider=none 时不应输出评论区容器")
	}
}

func TestRendererConcurrentSafety(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}
	post := samplePost(7, "race-test", "并发安全测试", domain.CardModeNone, nil)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var buf bytes.Buffer
			var renderErr error
			switch idx % 4 {
			case 0:
				renderErr = r.RenderHome(&buf, domain.HomePageData{BasePageData: sampleBaseData(), Posts: []domain.Post{post}})
			case 1:
				renderErr = r.RenderPost(&buf, domain.PostPageData{BasePageData: sampleBaseData(), Post: post})
			case 2:
				renderErr = r.RenderSearch(&buf, domain.SearchPageData{BasePageData: sampleBaseData()})
			case 3:
				renderErr = r.RenderNotFound(&buf, domain.NotFoundPageData{BasePageData: sampleBaseData()})
			}
			if renderErr != nil {
				t.Errorf("并发渲染 #%d 失败: %v", idx, renderErr)
			}
		}(i)
	}
	wg.Wait()
}

func TestMinifyJSLightPreservesSemantics(t *testing.T) {
	// 1. 词法边界单元测试：嵌套模板字符串、含 [/] 字符类的正则、除法、+ + 运算符、return !x 及冒号空格。
	sample := `
// 整行注释
const re = /^https?:\/\/[^\s"'<>]+$/i; /* 块注释 */
const div = (a + b) / 2;
const msg = ` + "`已复制${l ? ` ${l}` : ''}：${v}`" + `;
const unary = a + +b;
function f(x) {
  return !x ? { region: c.region, lang: c.lang } : /[/]+/g.test(x);
}
`
	min := minifyJSLight(sample)
	for _, want := range []string{
		`/^https?:\/\/[^\s"'<>]+$/i`,
		"`已复制${l?` ${l}`: ''}：${v}`",
		`a + +b`,
		`return !x`,
		`region: c.region`,
		`lang: c.lang`,
		`/[/]+/g`,
	} {
		if !strings.Contains(min, want) {
			t.Errorf("minifyJSLight 破坏了关键片段 %q，输出：\n%s", want, min)
		}
	}

	// 2. 使用 node --check 校验经 minifyJSLight 处理后的全部打包 JS 资产语法合法。
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("本机未安装 node，跳过压缩后 JS 语法校验")
	}
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}
	tmpDir := t.TempDir()
	checked := 0
	for _, f := range r.AssetManifest().Files {
		if !strings.HasSuffix(f.Name, ".js") {
			continue
		}
		p := filepath.Join(tmpDir, f.Name)
		if err := os.WriteFile(p, f.Content, 0o600); err != nil {
			t.Fatalf("写入临时脚本 %s 失败: %v", f.Name, err)
		}
		cmd := exec.Command(nodeBin, "--check", p)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("压缩后的 %s 未通过 node --check: %v\n%s", f.Name, err, string(out))
		}
		checked++
	}
	if checked != 9 {
		t.Fatalf("应校验 9 份打包 JS 资产，实际校验 %d 份", checked)
	}
}

func TestThemeInitScriptHashAndExternalSearchScript(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}
	var buf bytes.Buffer
	if err := r.RenderSearch(&buf, domain.SearchPageData{
		BasePageData: sampleBaseData(),
	}); err != nil {
		t.Fatalf("渲染搜索页失败: %v", err)
	}
	out := buf.String()
	wantInline := "<script>" + ThemeInitScriptBody + "</script>"
	if !strings.Contains(out, wantInline) {
		t.Fatalf("渲染结果未精确匹配 ThemeInitScriptBody（CSP 哈希会失效）")
	}
	if !strings.HasPrefix(ThemeInitScriptSHA256(), "sha256-") {
		t.Fatalf("ThemeInitScriptSHA256 格式异常: %q", ThemeInitScriptSHA256())
	}
	var searchURL, postJS string
	for _, f := range r.AssetManifest().Files {
		switch f.Name {
		case "search.js":
			searchURL = f.URLPath
		case "post.js":
			postJS = string(f.Content)
		}
	}
	if searchURL == "" || !strings.Contains(out, `<script src="`+searchURL+`" defer></script>`) {
		t.Fatalf("搜索页未引用外部哈希脚本 search.js: %q", searchURL)
	}
	if !strings.Contains(postJS, "ds.sri") {
		t.Fatalf("post.js 应支持通过 data-sri 为默认 Twikoo CDN 附加 SRI")
	}
	if strings.Contains(out, "data-sri") {
		t.Fatalf("未启用 Twikoo 时不应输出 data-sri 属性")
	}

	twikooBase := sampleBaseData()
	twikooBase.Site.CommentProvider = "twikoo"
	twikooBase.Site.CommentConfigJSON = `{"env_id":"https://twikoo.example.com"}`
	var postBuf bytes.Buffer
	if err := r.RenderPost(&postBuf, domain.PostPageData{
		BasePageData: twikooBase,
		Post: domain.Post{
			ID:          1,
			Slug:        "twikoo-sri",
			Title:       "Twikoo SRI Test",
			ContentHTML: "<p>body</p>",
			Status:      domain.StatusPublished,
		},
	}); err != nil {
		t.Fatalf("渲染 Twikoo 文章失败: %v", err)
	}
	if !strings.Contains(postBuf.String(), `data-sri="sha384-2/TAh70RaX8JpFlt9NtSVWnK5f86EMdON6ucP5R1dFhCWXaYvTLkB5yf9pp6S6+b"`) {
		t.Fatalf("启用 Twikoo 时文章页应按需输出默认 SRI 哈希属性")
	}
}

func TestAuthSlotAndInlineEventSafety(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	var authURL string
	for _, f := range r.AssetManifest().Files {
		if f.Name == "auth.js" {
			authURL = f.URLPath
		}
		if strings.HasSuffix(f.Name, ".js") {
			s := strings.ToLower(string(f.Content))
			for _, bad := range []string{"onerror=", "onclick=", "onload="} {
				if strings.Contains(s, bad) {
					t.Errorf("资产 %s 不允许包含内联事件处理器 %s", f.Name, bad)
				}
			}
		}
	}
	if !strings.HasPrefix(authURL, "/assets/auth.") || !strings.HasSuffix(authURL, ".js") {
		t.Fatalf("AssetManifest 未导出带内容哈希的 auth.js: %q", authURL)
	}

	var buf bytes.Buffer
	if err := r.RenderHome(&buf, domain.HomePageData{
		BasePageData: sampleBaseData(),
		Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染首页失败: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		`data-auth-src="` + authURL + `"`,
		`data-auth-slot`,
		`data-auth-mobile-slot`,
		`data-auth-trigger="login"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("输出 HTML 缺少用户认证挂载点 %q", want)
		}
	}
	if strings.Contains(out, `<script src="`+authURL) {
		t.Errorf("auth.js 必须按需动态加载，不应在首屏 HTML 中直接同步引入")
	}

	inlineEventRe := regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	err = fs.WalkDir(defaultThemeFS(), "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(defaultThemeFS(), p)
		if err != nil {
			return err
		}
		if inlineEventRe.Match(b) {
			t.Errorf("模板 %s 不允许包含内联 JS 事件处理器", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描模板目录失败: %v", err)
	}
}

func TestMotionAndEffectsContract(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	var styleCSS, fxJS, fxURL string
	for _, f := range r.AssetManifest().Files {
		switch f.Name {
		case "style.css":
			styleCSS = string(f.Content)
		case "fx.js":
			fxJS = string(f.Content)
			fxURL = f.URLPath
		}
	}
	if !strings.HasPrefix(fxURL, "/assets/fx.") || !strings.HasSuffix(fxURL, ".js") {
		t.Fatalf("AssetManifest 未导出带内容哈希的 fx.js: %q", fxURL)
	}

	for _, bad := range []string{"animation-duration:0.01ms", "transition-duration:0.01ms"} {
		if strings.Contains(styleCSS, bad) {
			t.Errorf("style.css 禁止保留全局减弱动效反模式 %q", bad)
		}
	}
	for _, want := range []string{
		"@view-transition{navigation:auto}",
		"@supports ((animation-timeline:view()) and (animation-range:entry))",
		"animation-timeline:view()",
		"transition-behavior:allow-discrete",
		"@starting-style",
		"overlay",
		"linear(",
		".site-hero__parallax > use{animation:none}",
	} {
		if !strings.Contains(styleCSS, want) {
			t.Errorf("style.css 缺少现代动效与渐进增强契约 %q", want)
		}
	}

	for _, wantFX := range []string{"startViewTransition", "allow-discrete", "prefers-reduced-motion"} {
		if !strings.Contains(fxJS, wantFX) {
			t.Errorf("fx.js 缺少关键能力或无障碍防护 %q", wantFX)
		}
	}

	var buf bytes.Buffer
	if err := r.RenderHome(&buf, domain.HomePageData{
		BasePageData: sampleBaseData(),
		Pagination:   domain.Pagination{CurrentPage: 1, TotalPages: 1},
	}); err != nil {
		t.Fatalf("渲染首页失败: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, `data-fx-src="`+fxURL+`"`) {
		t.Errorf("输出 HTML 缺少闲时增强脚本挂载点 data-fx-src=%q", fxURL)
	}
	if strings.Contains(out, `<script src="`+fxURL) {
		t.Errorf("fx.js 必须按需闲时加载，不应在首屏 HTML 中同步注入")
	}
}

func TestSubcategoryNavigationAndListSubcatsRendering(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	parent := domain.Category{ID: 10, Name: "后端", Slug: "backend", PostCount: 5, ChildCount: 2}
	subGo := domain.Category{ID: 11, ParentID: &parent.ID, Parent: &parent, Name: "Go 语言", Slug: "go", PostCount: 3}
	subRust := domain.Category{ID: 12, ParentID: &parent.ID, Parent: &parent, Name: "Rust", Slug: "rust", PostCount: 2}
	parent.Children = []domain.Category{subGo, subRust}

	base := sampleBaseData()
	base.Nav.Categories = []domain.Category{parent, subGo, subRust}

	// 1. 父分类列表页渲染子分类筛选条（「全部」激活）。
	var parentBuf bytes.Buffer
	if err := r.RenderList(&parentBuf, domain.ListPageData{
		BasePageData:  base,
		Kind:          "category",
		Heading:       parent.Name,
		Slug:          parent.Slug,
		Category:      &parent,
		SubCategories: parent.Children,
		Pagination:    domain.Pagination{CurrentPage: 1, TotalPages: 1, TotalItems: 5, BasePath: "/categories/backend"},
	}); err != nil {
		t.Fatalf("渲染父分类列表页失败: %v", err)
	}
	parentOut := parentBuf.String()
	for _, want := range []string{
		`class="list-subcats"`,
		`class="list-subcat is-active" href="/categories/backend/" aria-current="page"`,
		`href="/categories/go/"`,
		`href="/categories/rust/"`,
		`is-sub"`,
	} {
		if !strings.Contains(parentOut, want) {
			t.Errorf("父分类列表页缺少预期标记 %q", want)
		}
	}

	// 2. 子分类列表页渲染同级筛选条（当前子分类激活）。
	var subBuf bytes.Buffer
	if err := r.RenderList(&subBuf, domain.ListPageData{
		BasePageData:   base,
		Kind:           "category",
		Heading:        subGo.Name,
		Slug:           subGo.Slug,
		Category:       &subGo,
		ParentCategory: &parent,
		SubCategories:  parent.Children,
		Pagination:     domain.Pagination{CurrentPage: 1, TotalPages: 1, TotalItems: 3, BasePath: "/categories/go"},
	}); err != nil {
		t.Fatalf("渲染子分类列表页失败: %v", err)
	}
	subOut := subBuf.String()
	if !strings.Contains(subOut, `class="list-subcat is-active" href="/categories/go/" aria-current="page"`) {
		t.Errorf("子分类列表页当前子分类应高亮激活")
	}

	// 3. 归属二级分类的文章详情页同时渲染父分类与子分类 pill。
	var postBuf bytes.Buffer
	if err := r.RenderPost(&postBuf, domain.PostPageData{
		BasePageData: base,
		Post: domain.Post{
			ID:          99,
			Slug:        "sub-post",
			Title:       "二级分类文章",
			ContentHTML: "<p>hello</p>",
			CategoryID:  &subGo.ID,
			Category:    &subGo,
		},
	}); err != nil {
		t.Fatalf("渲染文章页失败: %v", err)
	}
	postOut := postBuf.String()
	if !strings.Contains(postOut, `href="/categories/backend/"`) || !strings.Contains(postOut, `href="/categories/go/"`) {
		t.Errorf("二级分类文章底部应同时渲染父分类与子分类 pill")
	}
}

func TestPostSubstantialUpdateAndTLDRCard(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	pub := time.Date(2026, 11, 15, 9, 0, 0, 0, time.Local)
	sameDayMod := time.Date(2026, 11, 15, 22, 30, 0, 0, time.Local)
	crossDayMod := time.Date(2026, 11, 18, 12, 0, 0, 0, time.Local)

	// 1. 跨天实质更新 + 含特殊 HTML 字符的摘要：直出更新时间与转义后的核心摘要卡片。
	postUpdated := samplePost(101, "geo-post-updated", "GEO 实质更新测试", domain.CardModeNone, nil)
	postUpdated.PublishedAt = &pub
	postUpdated.ContentUpdatedAt = crossDayMod
	postUpdated.Summary = `  核心结论：<script>alert("xss")</script> & 静态直出验证  `

	var updatedBuf bytes.Buffer
	if err := r.RenderPost(&updatedBuf, domain.PostPageData{
		BasePageData: sampleBaseData(),
		Post:         postUpdated,
	}); err != nil {
		t.Fatalf("渲染跨天更新文章页失败: %v", err)
	}
	updatedOut := updatedBuf.String()
	assertCommonPageInvariants(t, "post-tldr-updated", updatedOut)

	wantUpdatedTag := `<time class="post-meta-bar__updated" datetime="` + crossDayMod.UTC().Format(time.RFC3339) + `">更新于 ` + crossDayMod.In(time.Local).Format("2006-01-02") + `</time>`
	if !strings.Contains(updatedOut, wantUpdatedTag) {
		t.Errorf("跨天实质更新未按预期输出更新时间标签，want %q", wantUpdatedTag)
	}
	if !strings.Contains(updatedOut, `<aside class="post-tldr" aria-label="核心摘要">`) {
		t.Errorf("非空 Summary 应渲染 .post-tldr 核心摘要卡片")
	}
	if !strings.Contains(updatedOut, `#icon-file-text`) {
		t.Errorf(".post-tldr 卡片应复用 sprite.svg 的 file-text 图标")
	}
	if strings.Contains(updatedOut, `<script>alert("xss")</script>`) {
		t.Fatalf(".post-tldr 卡片未转义 Summary 中的恶意脚本!")
	}
	if !strings.Contains(updatedOut, `<p class="post-tldr__body">核心结论：&lt;script&gt;alert(&#34;xss&#34;)&lt;/script&gt; &amp; 静态直出验证</p>`) {
		t.Errorf(".post-tldr__body 未正确 trim 或 HTML 转义")
	}

	// 2. 同日微调 + 纯空白 Summary：不渲染更新时间与核心摘要卡片。
	postSameDay := samplePost(102, "geo-post-sameday", "同日微调测试", domain.CardModeNone, nil)
	postSameDay.PublishedAt = &pub
	postSameDay.ContentUpdatedAt = sameDayMod
	postSameDay.Summary = "   \n\t  "

	var sameDayBuf bytes.Buffer
	if err := r.RenderPost(&sameDayBuf, domain.PostPageData{
		BasePageData: sampleBaseData(),
		Post:         postSameDay,
	}); err != nil {
		t.Fatalf("渲染同日微调文章页失败: %v", err)
	}
	sameDayOut := sameDayBuf.String()
	assertCommonPageInvariants(t, "post-sameday-empty-summary", sameDayOut)

	if strings.Contains(sameDayOut, `post-meta-bar__updated`) || strings.Contains(sameDayOut, `>更新于 `) {
		t.Errorf("同日微调不应渲染 post-meta-bar__updated 更新时间提示")
	}
	if strings.Contains(sameDayOut, `post-tldr`) {
		t.Errorf("空 Summary 或纯空白 Summary 不应渲染 .post-tldr 卡片")
	}

	// 3. PublishedAt 为 nil 时也不渲染更新时间提示。
	postNoPub := samplePost(103, "geo-post-nopub", "无发布时间测试", domain.CardModeNone, nil)
	postNoPub.PublishedAt = nil
	postNoPub.ContentUpdatedAt = crossDayMod
	postNoPub.Summary = ""

	var noPubBuf bytes.Buffer
	if err := r.RenderPost(&noPubBuf, domain.PostPageData{
		BasePageData: sampleBaseData(),
		Post:         postNoPub,
	}); err != nil {
		t.Fatalf("渲染无发布时间文章页失败: %v", err)
	}
	if strings.Contains(noPubBuf.String(), `post-meta-bar__updated`) {
		t.Errorf("PublishedAt 为 nil 时不应渲染 post-meta-bar__updated")
	}
}

func TestPostRenderMarkdownURLContract(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	// 使用同包探针模板直接校验 RenderPost 写入 renderEnvelope.Base.Meta.MarkdownURL 的状态。
	probe := *r
	probe.templates = map[string]*template.Template{
		"post": template.Must(template.New("base.html").Parse(`{{.Base.Meta.MarkdownURL}}`)),
	}

	post := samplePost(201, "geo-md-url", "MarkdownURL 契约测试", domain.CardModeNone, nil)

	// 1. 正式文章页未传 MarkdownURL 时自动补齐完整绝对路径。
	var pubBuf bytes.Buffer
	pubBase := sampleBaseData()
	pubBase.Meta.MarkdownURL = ""
	if err := probe.RenderPost(&pubBuf, domain.PostPageData{
		BasePageData: pubBase,
		Post:         post,
	}); err != nil {
		t.Fatalf("RenderPost 失败: %v", err)
	}
	if got, want := pubBuf.String(), "https://blog.example.com/posts/geo-md-url.md"; got != want {
		t.Errorf("正式文章页应自动补齐 MarkdownURL: got %q, want %q", got, want)
	}

	// 2. 草稿预览态即使调用方预置了 MarkdownURL 也必须强制清空。
	var draftBuf bytes.Buffer
	draftBase := sampleBaseData()
	draftBase.DraftPreview = true
	draftBase.Meta.MarkdownURL = "https://blog.example.com/posts/geo-md-url.md"
	if err := probe.RenderPost(&draftBuf, domain.PostPageData{
		BasePageData: draftBase,
		Post:         post,
	}); err != nil {
		t.Fatalf("RenderPost 草稿预览失败: %v", err)
	}
	if got := draftBuf.String(); got != "" {
		t.Errorf("草稿预览态必须强制清空 MarkdownURL，实际为 %q", got)
	}
}

func TestExtractFAQsAndMinifyEdgeCases(t *testing.T) {
	md := "# FAQ\n\n## 什么是 C# 与 List<T>？\n<span>支持</span> <strong>泛型</strong> 与 `x` <b>表达式</b>。\n\n    ## 缩进代码块标题不应提取\n    示例正文。\n\n## 第 2 个问题 ###\n正常回答内容。"
	faqs := extractFAQsFromMarkdown(md)
	if len(faqs) != 2 {
		t.Fatalf("期望提取 2 条 FAQ，实际 %d: %+v", len(faqs), faqs)
	}
	if !strings.Contains(faqs[0].Question, "C#") || !strings.Contains(faqs[0].Question, "List<T>") {
		t.Fatalf("FAQ 问题不应截断 C# 或泛型尖括号: %q", faqs[0].Question)
	}
	if strings.Contains(faqs[0].Answer, "<span>") || strings.Contains(faqs[0].Answer, "<strong>") || !strings.Contains(faqs[0].Answer, "泛型") {
		t.Fatalf("FAQ 回答应剥离行内 HTML 标签并保留文本: %q", faqs[0].Answer)
	}
	if faqs[1].Question != "第 2 个问题" {
		t.Fatalf("带闭合 # 的 ATX 标题解析异常: %q", faqs[1].Question)
	}

	css := minifyCSS(".a{margin:1px/*c*/2px}")
	if !strings.Contains(css, "1px 2px") {
		t.Fatalf("CSS 块注释移除后不应粘连相邻长度值: %q", css)
	}

	js := minifyJSLight("var a=1;var b=a++ / 2;\nvar c=1/2;\nif (a > 0) /foo\\/bar/.test('x');")
	if !strings.Contains(js, "var c=1/2;") || !strings.Contains(js, "if(a>0)/foo\\/bar/.test('x');") {
		t.Fatalf("JS 压缩应正确区分后缀自增除法与条件后正则: %q", js)
	}
}

func TestIsNavURLActive_PaginationAndSpecialPages(t *testing.T) {
	if !isNavURLActive("list", "https://blog.example.com/categories/go/page/2/", "/categories/go/") {
		t.Fatalf("分类第 2 页应保持该分类导航高亮")
	}
	if !isNavURLActive("list", "https://blog.example.com/tags/docker/page/3/", "/tags/docker/") {
		t.Fatalf("标签第 3 页应保持该标签导航高亮")
	}
	if !isNavURLActive("search", "", "/search/") {
		t.Fatalf("/search/ 页面应激活 /search/ 导航项")
	}
	if !isNavURLActive("account", "", "/account/") {
		t.Fatalf("/account/ 页面应激活 /account/ 导航项")
	}
	if !isNavURLActive("account", "https://blog.example.com/account/settings/", "/account/") {
		t.Fatalf("/account/settings/ 子路径应激活 /account/ 导航项")
	}
}
