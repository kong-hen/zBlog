package renderer

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"io"
	"io/fs"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"zblog/internal/domain"
)

// 编译期接口一致性断言，确保 Renderer 严格实现 domain.ThemeRenderer。
var _ domain.ThemeRenderer = (*Renderer)(nil)

// ThemeInitScriptBody 是 base.html 中首屏防闪白内联主题初始化脚本文本，内容须保持绝对常量以匹配 CSP SHA-256 哈希。
const ThemeInitScriptBody = "(function(){var r=document.documentElement,d=r.dataset.themeDefault||'auto',s='';try{s=localStorage.getItem('zblog-theme')||''}catch(e){}var m=s||(d==='auto'?(matchMedia('(prefers-color-scheme:dark)').matches?'dark':'light'):d);if(m==='dark')r.setAttribute('data-theme','dark');})();"

var themeInitScriptSHA256 = func() string {
	sum := sha256.Sum256([]byte(ThemeInitScriptBody))
	return "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
}()

// ThemeInitScriptSHA256 返回 base.html 防闪白脚本的 CSP hash-source（如 sha256-...）。
func ThemeInitScriptSHA256() string {
	return themeInitScriptSHA256
}

// Renderer 封装高还原轻量化 Joe 主题（themes/joe-lite）的全部 HTML 模板与带哈希静态资产。
type Renderer struct {
	manifest        domain.AssetManifest
	proseCSSURL     string
	commentsJSURL   string
	authJSURL       string
	fxJSURL         string
	searchJSURL     string
	accountCSSURL   string
	accountJSURL    string
	owoCSSURL       string
	owoJSURL        string
	owoJSONURL      string
	templateVersion string
	templates       map[string]*template.Template
}

// renderEnvelope 是传入基础骨架 base.html 的统一渲染上下文。
type renderEnvelope[T any] struct {
	Base              domain.BasePageData
	Data              T
	NavItems          []resolvedNavItem
	NavPrimaryItems   []resolvedNavItem
	NavOverflowItems  []resolvedNavItem
	NavOverflowActive bool
	NavMaxVisible     int
	ThemeStyleCSS     template.CSS
	DefaultFaviconTag template.HTML
	LoadingAnimation  string
	ProseCSSURL       string
	CommentsJSURL     string
	AuthJSURL         string
	FxJSURL           string
	SearchJSURL       string
	AccountCSSURL     string
	AccountJSURL      string
	OwoCSSURL         string
	OwoJSURL          string
	OwoJSONURL        string
	JSONLD            template.JS
	PageKind          string
}

// resolvedNavItem 表示经过 URL 与图标白名单净化后的顶部/移动导航节点。
type resolvedNavItem struct {
	Label      string
	URL        string
	Icon       string
	OpenNew    bool
	Count      int
	Active     bool
	SelfActive bool
	IsSub      bool
	Children   []resolvedNavItem
}

func newRenderEnvelope[T any](r *Renderer, base domain.BasePageData, data T, jsonld template.JS, pageKind string) renderEnvelope[T] {
	allNav := resolveNavItems(base, pageKind)
	maxVis := normalizeNavMaxVisible(base.Site.NavMaxVisible)
	primary, overflow, overflowActive := splitDesktopNav(allNav, maxVis)
	palette := domain.DeriveThemePalette(base.Site.ThemeColor)
	loading := normalizeLoadingAnimation(base.Site.LoadingAnimation)

	return renderEnvelope[T]{
		Base:              base,
		Data:              data,
		NavItems:          allNav,
		NavPrimaryItems:   primary,
		NavOverflowItems:  overflow,
		NavOverflowActive: overflowActive,
		NavMaxVisible:     maxVis,
		ThemeStyleCSS:     buildThemeStyleCSS(palette),
		DefaultFaviconTag: buildDefaultFaviconTag(palette.Brand),
		LoadingAnimation:  loading,
		ProseCSSURL:       r.proseCSSURL,
		CommentsJSURL:     r.commentsJSURL,
		AuthJSURL:         r.authJSURL,
		FxJSURL:           r.fxJSURL,
		SearchJSURL:       r.searchJSURL,
		AccountCSSURL:     r.accountCSSURL,
		AccountJSURL:      r.accountJSURL,
		OwoCSSURL:         r.owoCSSURL,
		OwoJSURL:          r.owoJSURL,
		OwoJSONURL:        r.owoJSONURL,
		JSONLD:            jsonld,
		PageKind:          pageKind,
	}
}

var pageTemplates = map[string]string{
	"home":     "templates/home.html",
	"post":     "templates/post.html",
	"list":     "templates/list.html",
	"archives": "templates/archives.html",
	"page":     "templates/page.html",
	"links":    "templates/links.html",
	"search":   "templates/search.html",
	"account":  "templates/account.html",
	"404":      "templates/404.html",
}

// New 初始化默认 joe-lite 主题渲染器，在启动期解析全部模板并构建哈希静态资产清单。
func New() (*Renderer, error) {
	return NewFromFS(defaultThemeFS())
}

// NewFromFS 从指定主题文件系统构造渲染器，便于扩展与单元测试隔离。
func NewFromFS(themeFS fs.FS) (*Renderer, error) {
	assets, err := buildAssets(themeFS)
	if err != nil {
		return nil, err
	}

	funcs := templateFuncMap()
	tpls := make(map[string]*template.Template, len(pageTemplates))
	for kind, pageFile := range pageTemplates {
		t, err := template.New("base.html").Funcs(funcs).ParseFS(
			themeFS,
			"templates/base.html",
			"templates/partials/*.html",
			pageFile,
		)
		if err != nil {
			return nil, fmt.Errorf("解析页面模板 %s (%s) 失败: %w", kind, pageFile, err)
		}
		tpls[kind] = t
	}

	return &Renderer{
		manifest:        assets.Manifest,
		proseCSSURL:     assets.ProseCSSURL,
		commentsJSURL:   assets.CommentsJSURL,
		authJSURL:       assets.AuthJSURL,
		fxJSURL:         assets.FxJSURL,
		searchJSURL:     assets.SearchJSURL,
		accountCSSURL:   assets.AccountCSSURL,
		accountJSURL:    assets.AccountJSURL,
		owoCSSURL:       assets.OwoCSSURL,
		owoJSURL:        assets.OwoJSURL,
		owoJSONURL:      assets.OwoJSONURL,
		templateVersion: assets.Version,
		templates:       tpls,
	}, nil
}

// AssetManifest 返回当前主题版本的静态资产清单副本（含 8 位内容哈希与原始字节）。
func (r *Renderer) AssetManifest() domain.AssetManifest {
	cp := r.manifest
	cp.Files = make([]domain.AssetFile, len(r.manifest.Files))
	for i, f := range r.manifest.Files {
		buf := make([]byte, len(f.Content))
		copy(buf, f.Content)
		f.Content = buf
		cp.Files[i] = f
	}
	return cp
}

// TemplateVersion 返回由全部模板与静态资产内容共同决定的版本摘要，用于触发 SSG 全量更新。
func (r *Renderer) TemplateVersion() string {
	return r.templateVersion
}

// RenderHome 渲染首页及首页分页静态 HTML。
func (r *Renderer) RenderHome(w io.Writer, data domain.HomePageData) error {
	base := r.normalizeBase(data.BasePageData, "home")
	if data.Pagination.CurrentPage > 1 {
		// 站长验证 Meta 严格仅限首页第 1 页输出，分页页强制关闭并兜底 noindex, follow。
		base.Meta.IsHome = false
		if base.Meta.Robots == "" {
			base.Meta.Robots = "noindex, follow"
		}
	}
	if base.Meta.Canonical == "" {
		base.Meta.Canonical = absURL(base.Site.SiteURL, data.Pagination.PageURL(maxInt(data.Pagination.CurrentPage, 1)))
	}
	if base.Meta.Title == "" {
		if data.Pagination.CurrentPage > 1 {
			base.Meta.Title = fmt.Sprintf("第 %d 页 - %s", data.Pagination.CurrentPage, base.Site.SiteTitle)
		} else if base.Site.SiteSubtitle != "" {
			base.Meta.Title = base.Site.SiteTitle + " - " + base.Site.SiteSubtitle
		} else {
			base.Meta.Title = base.Site.SiteTitle
		}
	}
	if base.Meta.Description == "" {
		base.Meta.Description = base.Site.SiteDescription
	}
	data.BasePageData = base

	jsonld, err := buildHomeJSONLD(data)
	if err != nil {
		return fmt.Errorf("生成首页 JSON-LD 失败: %w", err)
	}
	return r.execute(w, "home", newRenderEnvelope(r, base, data, jsonld, "home"))
}

// RenderPost 渲染文章详情页（含草稿预览态）。
func (r *Renderer) RenderPost(w io.Writer, data domain.PostPageData) error {
	base := r.normalizeBase(data.BasePageData, "post")
	base.IsPostPage = true
	if strings.TrimSpace(base.HeaderPostTitle) == "" {
		base.HeaderPostTitle = data.Post.Title
	}
	if base.Meta.OGType == "" {
		base.Meta.OGType = "article"
	}
	if base.Meta.Title == "" {
		if t := strings.TrimSpace(data.Post.SEOTitle); t != "" {
			base.Meta.Title = t + " - " + base.Site.SiteTitle
		} else {
			base.Meta.Title = data.Post.Title + " - " + base.Site.SiteTitle
		}
	}
	if base.Meta.Description == "" {
		base.Meta.Description = data.Post.EffectiveSEODescription()
	}
	if base.DraftPreview {
		// 草稿预览严格禁止输出正式 canonical 与 .md alternate，且默认 noindex, nofollow。
		base.Meta.Canonical = ""
		base.Meta.MarkdownURL = ""
		if base.Meta.Robots == "" {
			base.Meta.Robots = "noindex, nofollow"
		}
	} else {
		if base.Meta.Canonical == "" {
			base.Meta.Canonical = absURL(base.Site.SiteURL, data.Post.URLPath())
		}
		if base.Meta.MarkdownURL == "" && strings.TrimSpace(data.Post.Slug) != "" {
			base.Meta.MarkdownURL = absURL(base.Site.SiteURL, data.Post.MarkdownURLPath())
		}
	}
	if base.Meta.OGImage == "" {
		if c := data.Post.PrimaryCover(); c != nil {
			base.Meta.OGImage = c.URL
			base.Meta.OGImageWidth = c.Width
			base.Meta.OGImageHeight = c.Height
			if c.Alt != "" {
				base.Meta.OGImageAlt = c.Alt
			} else {
				base.Meta.OGImageAlt = data.Post.Title
			}
		} else if base.Site.OGDefaultImage != "" {
			base.Meta.OGImage = base.Site.OGDefaultImage
		}
	}
	if base.Meta.PublishedTime == nil {
		base.Meta.PublishedTime = data.Post.PublishedAt
	}
	if base.Meta.ModifiedTime == nil && !data.Post.ContentUpdatedAt.IsZero() {
		mod := data.Post.ContentUpdatedAt
		base.Meta.ModifiedTime = &mod
	}
	if base.Meta.ArticleSection == "" && data.Post.Category != nil {
		base.Meta.ArticleSection = data.Post.Category.Name
	}
	if len(base.Meta.ArticleTags) == 0 && len(data.Post.Tags) > 0 {
		tags := make([]string, 0, len(data.Post.Tags))
		for _, t := range data.Post.Tags {
			if name := strings.TrimSpace(t.Name); name != "" {
				tags = append(tags, name)
			}
		}
		base.Meta.ArticleTags = tags
	}
	if len(base.Sidebar.TOC) == 0 && len(data.Post.TOC) > 0 {
		base.Sidebar.TOC = data.Post.TOC
	}
	data.BasePageData = base

	jsonld, err := buildPostJSONLD(data)
	if err != nil {
		return fmt.Errorf("生成文章页 JSON-LD 失败: %w", err)
	}
	return r.execute(w, "post", newRenderEnvelope(r, base, data, jsonld, "post"))
}

// RenderList 渲染分类列表页或标签列表页。
func (r *Renderer) RenderList(w io.Writer, data domain.ListPageData) error {
	base := r.normalizeBase(data.BasePageData, "list")
	if data.Pagination.CurrentPage > 1 && base.Meta.Robots == "" {
		base.Meta.Robots = "noindex, follow"
	}
	if base.Meta.Canonical == "" && data.Pagination.BasePath != "" {
		base.Meta.Canonical = absURL(base.Site.SiteURL, data.Pagination.PageURL(maxInt(data.Pagination.CurrentPage, 1)))
	}
	if base.Meta.Title == "" {
		prefix := data.Heading
		if data.Kind == "tag" {
			prefix = "标签：" + data.Heading
		}
		if data.Pagination.CurrentPage > 1 {
			base.Meta.Title = fmt.Sprintf("%s（第 %d 页） - %s", prefix, data.Pagination.CurrentPage, base.Site.SiteTitle)
		} else {
			base.Meta.Title = fmt.Sprintf("%s - %s", prefix, base.Site.SiteTitle)
		}
	}
	if base.Meta.Description == "" {
		if data.Description != "" {
			base.Meta.Description = data.Description
		} else {
			base.Meta.Description = base.Site.SiteDescription
		}
	}
	data.BasePageData = base

	jsonld, err := buildCollectionJSONLD(base)
	if err != nil {
		return fmt.Errorf("生成列表页 JSON-LD 失败: %w", err)
	}
	return r.execute(w, "list", newRenderEnvelope(r, base, data, jsonld, "list"))
}

// RenderArchives 渲染系统聚合时间线归档页 /archives/。
func (r *Renderer) RenderArchives(w io.Writer, data domain.ArchivesPageData) error {
	base := r.normalizeBase(data.BasePageData, "archives")
	if base.Meta.Canonical == "" {
		base.Meta.Canonical = absURL(base.Site.SiteURL, "/archives/")
	}
	if base.Meta.Title == "" {
		base.Meta.Title = "文章归档 - " + base.Site.SiteTitle
	}
	if base.Meta.Description == "" {
		base.Meta.Description = base.Site.SiteDescription
	}
	data.BasePageData = base

	jsonld, err := buildCollectionJSONLD(base)
	if err != nil {
		return fmt.Errorf("生成归档页 JSON-LD 失败: %w", err)
	}
	return r.execute(w, "archives", newRenderEnvelope(r, base, data, jsonld, "archives"))
}

// RenderPage 渲染普通独立页面（template='page'）。
func (r *Renderer) RenderPage(w io.Writer, data domain.StaticPageData) error {
	base := r.normalizeBase(data.BasePageData, "page")
	if base.DraftPreview {
		base.Meta.Canonical = ""
		if base.Meta.Robots == "" {
			base.Meta.Robots = "noindex, nofollow"
		}
	} else if base.Meta.Canonical == "" && data.Page.Slug != "" {
		base.Meta.Canonical = absURL(base.Site.SiteURL, data.Page.URLPath())
	}
	if base.Meta.Title == "" {
		if t := strings.TrimSpace(data.Page.SEOTitle); t != "" {
			base.Meta.Title = t + " - " + base.Site.SiteTitle
		} else {
			base.Meta.Title = data.Page.Title + " - " + base.Site.SiteTitle
		}
	}
	if base.Meta.Description == "" {
		if d := strings.TrimSpace(data.Page.SEODescription); d != "" {
			base.Meta.Description = d
		} else {
			base.Meta.Description = domain.EffectiveSummary("", data.Page.ContentHTML, 150)
		}
	}
	if len(base.Sidebar.TOC) == 0 && len(data.Page.TOC) > 0 {
		base.Sidebar.TOC = data.Page.TOC
	}
	data.BasePageData = base

	jsonld, err := buildWebPageJSONLD(base, base.Meta.Canonical, data.Page.ContentUpdatedAt, "WebPage")
	if err != nil {
		return fmt.Errorf("生成独立页 JSON-LD 失败: %w", err)
	}
	return r.execute(w, "page", newRenderEnvelope(r, base, data, jsonld, "page"))
}

// RenderLinks 渲染友情链接独立页面（template='links'）。
func (r *Renderer) RenderLinks(w io.Writer, data domain.LinksPageData) error {
	base := r.normalizeBase(data.BasePageData, "links")
	if base.DraftPreview {
		base.Meta.Canonical = ""
		if base.Meta.Robots == "" {
			base.Meta.Robots = "noindex, nofollow"
		}
	} else if base.Meta.Canonical == "" && data.Page.Slug != "" {
		base.Meta.Canonical = absURL(base.Site.SiteURL, data.Page.URLPath())
	}
	if base.Meta.Title == "" {
		if t := strings.TrimSpace(data.Page.SEOTitle); t != "" {
			base.Meta.Title = t + " - " + base.Site.SiteTitle
		} else {
			base.Meta.Title = data.Page.Title + " - " + base.Site.SiteTitle
		}
	}
	if base.Meta.Description == "" {
		if d := strings.TrimSpace(data.Page.SEODescription); d != "" {
			base.Meta.Description = d
		} else {
			base.Meta.Description = base.Site.SiteDescription
		}
	}
	data.BasePageData = base

	jsonld, err := buildWebPageJSONLD(base, base.Meta.Canonical, data.Page.ContentUpdatedAt, "WebPage")
	if err != nil {
		return fmt.Errorf("生成友链页 JSON-LD 失败: %w", err)
	}
	return r.execute(w, "links", newRenderEnvelope(r, base, data, jsonld, "links"))
}

// RenderSearch 渲染 /search/ 站内搜索页。
func (r *Renderer) RenderSearch(w io.Writer, data domain.SearchPageData) error {
	base := r.normalizeBase(data.BasePageData, "search")
	// 规范 6.1：/search/ 严格不输出 canonical，且默认 noindex, nofollow。
	if base.Meta.Title == "" {
		base.Meta.Title = "站内搜索 - " + base.Site.SiteTitle
	}
	if base.Meta.Robots == "" {
		base.Meta.Robots = "noindex, nofollow"
	}
	if base.Meta.Description == "" {
		base.Meta.Description = "搜索 " + base.Site.SiteTitle + " 全站文章与技术笔记。"
	}
	data.BasePageData = base

	searchURL := absURL(base.Site.SiteURL, "/search/")
	jsonld, err := buildWebPageJSONLD(base, searchURL, time.Time{}, "SearchResultsPage")
	if err != nil {
		return fmt.Errorf("生成搜索页 JSON-LD 失败: %w", err)
	}
	return r.execute(w, "search", newRenderEnvelope(r, base, data, jsonld, "search"))
}

// RenderAccount 渲染 /account/ 个人中心或 /account/settings/ 账号设置页。
func (r *Renderer) RenderAccount(w io.Writer, data domain.AccountPageData) error {
	base := r.normalizeBase(data.BasePageData, "account")
	path := "/account/"
	if data.Section == "settings" {
		path = "/account/settings/"
		if base.Meta.Title == "" {
			base.Meta.Title = "账号设置 - " + base.Site.SiteTitle
		}
		if base.Meta.Description == "" {
			base.Meta.Description = "编辑个人基础资料与更新登录密码。"
		}
	} else {
		if base.Meta.Title == "" {
			base.Meta.Title = "个人中心 - " + base.Site.SiteTitle
		}
		if base.Meta.Description == "" {
			base.Meta.Description = "管理站内消息通知、评论记录与点赞文章。"
		}
	}
	if base.Meta.Robots == "" {
		base.Meta.Robots = "noindex, nofollow"
	}
	data.BasePageData = base

	accountURL := absURL(base.Site.SiteURL, path)
	jsonld, err := buildWebPageJSONLD(base, accountURL, time.Time{}, "WebPage")
	if err != nil {
		return fmt.Errorf("生成个人中心页 JSON-LD 失败: %w", err)
	}
	return r.execute(w, "account", newRenderEnvelope(r, base, data, jsonld, "account"))
}

// RenderNotFound 渲染 /404.html 静态错误页。
func (r *Renderer) RenderNotFound(w io.Writer, data domain.NotFoundPageData) error {
	base := r.normalizeBase(data.BasePageData, "404")
	if base.Meta.Title == "" {
		base.Meta.Title = "页面未找到 - " + base.Site.SiteTitle
	}
	if base.Meta.Robots == "" {
		base.Meta.Robots = "noindex, nofollow"
	}
	data.BasePageData = base

	jsonld, err := buildBasicJSONLD(base)
	if err != nil {
		return fmt.Errorf("生成 404 页 JSON-LD 失败: %w", err)
	}
	return r.execute(w, "404", newRenderEnvelope(r, base, data, jsonld, "404"))
}

func (r *Renderer) execute(w io.Writer, kind string, data any) error {
	tpl, ok := r.templates[kind]
	if !ok {
		return fmt.Errorf("未知页面模板类型: %s", kind)
	}
	return tpl.ExecuteTemplate(w, "base.html", data)
}

func (r *Renderer) normalizeBase(base domain.BasePageData, pageKind string) domain.BasePageData {
	if base.Assets.StyleCSS == "" {
		base.Assets.StyleCSS = r.manifest.StyleCSS
	}
	if base.Assets.AppJS == "" {
		base.Assets.AppJS = r.manifest.AppJS
	}
	if base.Assets.HomeJS == "" {
		base.Assets.HomeJS = r.manifest.HomeJS
	}
	if base.Assets.PostJS == "" {
		base.Assets.PostJS = r.manifest.PostJS
	}
	if base.Assets.SpriteSVG == "" {
		base.Assets.SpriteSVG = r.manifest.SpriteSVG
	}
	if base.Assets.ColorIconsSVG == "" {
		base.Assets.ColorIconsSVG = r.manifest.ColorIconsSVG
	}
	if base.NowYear <= 0 {
		base.NowYear = time.Now().Year()
	}
	if strings.TrimSpace(base.Site.SiteTitle) == "" {
		base.Site.SiteTitle = "zBlog"
	}
	if strings.TrimSpace(base.Site.AuthorName) == "" {
		base.Site.AuthorName = "博主"
	}
	switch base.Site.ThemeDefaultMode {
	case "auto", "light", "dark":
	default:
		base.Site.ThemeDefaultMode = "auto"
	}
	if base.Site.HeroImage != "" && domain.ValidateMediaOrHTTPURL("hero_image", base.Site.HeroImage) != nil {
		base.Site.HeroImage = ""
	}
	if base.Site.SiteLogo != "" && domain.ValidateMediaOrHTTPURL("site_logo", base.Site.SiteLogo) != nil {
		base.Site.SiteLogo = ""
	}
	if base.Site.SiteFavicon != "" && domain.ValidateMediaOrHTTPURL("site_favicon", base.Site.SiteFavicon) != nil {
		base.Site.SiteFavicon = ""
	}
	if base.Site.OGDefaultImage != "" && domain.ValidateMediaOrHTTPURL("og_default_image", base.Site.OGDefaultImage) != nil {
		base.Site.OGDefaultImage = ""
	}
	if base.Site.AuthorAvatar != "" && domain.ValidateMediaOrHTTPURL("author_avatar", base.Site.AuthorAvatar) != nil {
		base.Site.AuthorAvatar = ""
	}
	if base.Site.AuthorCover != "" && domain.ValidateMediaOrHTTPURL("author_cover", base.Site.AuthorCover) != nil {
		base.Site.AuthorCover = ""
	}
	if base.Site.SiteFoundedAt != "" && domain.ValidateFoundedAt(base.Site.SiteFoundedAt) != nil {
		base.Site.SiteFoundedAt = ""
	}
	base.Site.ThemeColor = domain.NormalizeHexColor(base.Site.ThemeColor, "#409eff")
	base.Site.NavMaxVisible = normalizeNavMaxVisible(base.Site.NavMaxVisible)
	base.Site.LoadingAnimation = normalizeLoadingAnimation(base.Site.LoadingAnimation)
	if base.Site.AuthorGitHub != "" && domain.ValidateAuthorGitHub(base.Site.AuthorGitHub) != nil {
		base.Site.AuthorGitHub = ""
	}
	base.Site.AuthorQQ = strings.TrimSpace(base.Site.AuthorQQ)
	if domain.ValidateAuthorQQ(base.Site.AuthorQQ) != nil {
		base.Site.AuthorQQ = ""
	}
	base.Site.AuthorWechat = strings.TrimSpace(base.Site.AuthorWechat)
	if domain.ValidateAuthorWechat(base.Site.AuthorWechat) != nil {
		base.Site.AuthorWechat = ""
	}
	if base.Meta.Canonical != "" {
		base.Meta.Canonical = absURL(base.Site.SiteURL, base.Meta.Canonical)
	}
	if base.Meta.OGImage == "" && base.Site.OGDefaultImage != "" && pageKind != "post" {
		base.Meta.OGImage = base.Site.OGDefaultImage
	}
	if pageKind != "home" {
		base.Meta.IsHome = false
	}
	return base
}

func templateFuncMap() template.FuncMap {
	return template.FuncMap{
		"safeHTML": func(s string) template.HTML {
			return template.HTML(s)
		},
		"icon":    renderIcon,
		"navIcon": renderNavIcon,
		"absURL":  absURL,
		"isSafeHTTPURL": func(raw string) bool {
			s := strings.ToLower(strings.TrimSpace(raw))
			return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
		},
		"isSafeMediaURL": func(raw string) bool {
			return strings.TrimSpace(raw) != "" && domain.ValidateMediaOrHTTPURL("url", raw) == nil
		},
		"validToken": func(token string) bool {
			t := strings.TrimSpace(token)
			return t != "" && domain.ValidateVerificationToken(t) == nil
		},
		"formatDate": func(t *time.Time) string {
			if t == nil || t.IsZero() {
				return ""
			}
			return t.In(time.Local).Format("2006-01-02")
		},
		"formatDateVal": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return t.In(time.Local).Format("2006-01-02")
		},
		"formatRFC3339": func(t *time.Time) string {
			if t == nil || t.IsZero() {
				return ""
			}
			return t.UTC().Format(time.RFC3339)
		},
		"formatRFC3339Val": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return t.UTC().Format(time.RFC3339)
		},
		"formatMonthDay": func(t *time.Time) string {
			if t == nil || t.IsZero() {
				return ""
			}
			return t.In(time.Local).Format("01-02")
		},
		"formatMonthDaySlash": func(t *time.Time) string {
			if t == nil || t.IsZero() {
				return ""
			}
			return t.In(time.Local).Format("01/02")
		},
		"isZeroTime": func(t time.Time) bool {
			return t.IsZero()
		},
		"hasSubstantialUpdate": func(pub *time.Time, mod time.Time) bool {
			if pub == nil || pub.IsZero() || mod.IsZero() || !mod.After(*pub) {
				return false
			}
			// 同一自然日内的微调不重复提示更新时间，避免信息噪点。
			return pub.In(time.Local).Format("2006-01-02") != mod.In(time.Local).Format("2006-01-02")
		},
		"trimSpace": strings.TrimSpace,
		"firstRune": func(s string) string {
			s = strings.TrimSpace(s)
			if s == "" {
				return "Z"
			}
			r, _ := utf8.DecodeRuneInString(s)
			return strings.ToUpper(string(r))
		},
		"hostLabel":         hostLabel,
		"socialIcon":        socialIcon,
		"authorSocialLinks": mergedAuthorLinks,
		"int64ToInt": func(v int64) int {
			return int(v)
		},
		"effectiveMode": func(p domain.Post) string {
			return string(p.EffectiveCardMode())
		},
		"effectiveSummary": func(p domain.Post, maxRunes int) string {
			return p.EffectiveSummary(maxRunes)
		},
		"validCovers": func(p domain.Post) []domain.CoverImage {
			return p.ValidCovers()
		},
		"primaryCover": func(p domain.Post) *domain.CoverImage {
			return p.PrimaryCover()
		},
		"carouselSlides": filterCarouselSlides,
		"add": func(a, b int) int {
			return a + b
		},
		"pillClass": func(i int) string {
			if i < 0 {
				i = 0
			}
			return fmt.Sprintf("pill--c%d", i%6)
		},
		"pageNumbers": buildPageNumbers,
		"dict":        makeDict,
		"hasComments": hasComments,
	}
}

// validColorIcons 定义 color-icons.svg 中精选内置的 60 枚多色矢量 SVG 图标白名单（前后台唯一事实源）。
var validColorIcons = map[string]struct{}{
	"color-home": {}, "color-points": {}, "color-note": {}, "color-rocket": {},
	"color-folder": {}, "color-archive": {}, "color-link": {}, "color-user": {},
	"color-book": {}, "color-trend": {}, "color-bell": {}, "color-chat": {},
	"color-gift": {}, "color-crown": {}, "color-shield": {}, "color-toolbox": {},
	"color-gallery": {}, "color-tag": {}, "color-calendar": {}, "color-fire": {},
	"color-code": {}, "color-cloud": {}, "color-compass": {}, "color-search": {},
	"color-ai": {}, "color-spark": {}, "color-terminal": {}, "color-database": {},
	"color-server": {}, "color-cpu": {}, "color-git": {}, "color-bug": {},
	"color-puzzle": {}, "color-globe": {}, "color-mobile": {}, "color-laptop": {},
	"color-pen": {}, "color-bookmark": {}, "color-news": {}, "color-guide": {},
	"color-bulb": {}, "color-download": {}, "color-chart": {}, "color-settings": {},
	"color-clock": {}, "color-lock": {}, "color-music": {}, "color-video": {},
	"color-game": {}, "color-camera": {}, "color-coffee": {}, "color-plane": {},
	"color-palette": {}, "color-leaf": {}, "color-star": {}, "color-heart": {},
	"color-medal": {}, "color-shop": {}, "color-mail": {}, "color-help": {},
}

// validMonoIcons 定义 sprite.svg 中内置的 40 枚单色线性 SVG 图标完整 ID 白名单。
var validMonoIcons = map[string]struct{}{
	"icon-chevron-left": {}, "icon-chevron-right": {}, "icon-chevron-down": {}, "icon-arrow-up": {},
	"icon-menu": {}, "icon-search": {}, "icon-x": {}, "icon-sun": {}, "icon-moon": {},
	"icon-pin": {}, "icon-map-pin": {}, "icon-calendar": {}, "icon-clock": {},
	"icon-eye": {}, "icon-heart": {}, "icon-folder": {}, "icon-tag": {},
	"icon-copy": {}, "icon-check": {}, "icon-list": {}, "icon-layers": {},
	"icon-external-link": {}, "icon-link-2": {}, "icon-globe": {}, "icon-github": {},
	"icon-user": {}, "icon-alert-triangle": {}, "icon-info": {}, "icon-share-2": {},
	"icon-file-text": {}, "icon-home": {}, "icon-rss": {}, "icon-archive": {},
	"icon-qq": {}, "icon-wechat": {}, "icon-message": {},
	"icon-log-in": {}, "icon-log-out": {}, "icon-mail": {}, "icon-lock": {},
	"icon-bell": {}, "icon-trash": {}, "icon-smile": {},
}

func sanitizeNavIcon(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" {
		return ""
	}
	if _, ok := validColorIcons[id]; ok {
		return id
	}
	if _, ok := validMonoIcons[id]; ok {
		return id
	}
	return ""
}

func renderIcon(spriteURL, name string) template.HTML {
	var clean strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			clean.WriteRune(r)
		}
	}
	if clean.Len() == 0 {
		return ""
	}
	href := html.EscapeString(spriteURL) + "#icon-" + clean.String()
	return template.HTML(`<svg class="icon" aria-hidden="true"><use href="` + href + `"></use></svg>`)
}

// renderNavIcon 仅允许渲染白名单内的彩色（.icon-color）或单色（.icon）SVG Symbol，空串或非法值静默省略。
func renderNavIcon(spriteURL, colorURL, iconID string) template.HTML {
	id := sanitizeNavIcon(iconID)
	if id == "" {
		return ""
	}
	cls := "icon"
	targetURL := spriteURL
	if strings.HasPrefix(id, "color-") {
		cls = "icon-color"
		if colorURL != "" {
			targetURL = colorURL
		}
	}
	href := html.EscapeString(targetURL) + "#" + id
	return template.HTML(`<svg class="` + cls + `" aria-hidden="true"><use href="` + href + `"></use></svg>`)
}

// resolveNavItems 优先使用站点后台配置的 Site.NavItems（经 URL 与图标白名单严格过滤）；
// 未配置或过滤后无有效项时，自动生成带彩色 SVG 图标的默认导航。
func resolveNavItems(base domain.BasePageData, pageKind string) []resolvedNavItem {
	const maxItems = 20

	if len(base.Site.NavItems) > 0 {
		out := make([]resolvedNavItem, 0, len(base.Site.NavItems))
		for _, item := range base.Site.NavItems {
			if len(out) >= maxItems {
				break
			}
			node, ok := sanitizeNavNode(item, true, maxItems)
			if !ok {
				continue
			}
			out = append(out, node)
		}
		if len(out) > 0 {
			markNavActive(out, pageKind, base.Meta.Canonical)
			return out
		}
	}

	def := defaultNavItems(base)
	markNavActive(def, pageKind, base.Meta.Canonical)
	return def
}

func sanitizeNavNode(item domain.NavItem, allowChildren bool, maxChildren int) (resolvedNavItem, bool) {
	label := strings.TrimSpace(item.Label)
	rawURL := strings.TrimSpace(item.URL)
	if label == "" || domain.ValidateNavURL(rawURL) != nil {
		return resolvedNavItem{}, false
	}
	node := resolvedNavItem{
		Label:   label,
		URL:     rawURL,
		Icon:    sanitizeNavIcon(item.Icon),
		OpenNew: item.OpenNew && rawURL != "#",
	}
	if allowChildren && len(item.Children) > 0 {
		children := make([]resolvedNavItem, 0, len(item.Children))
		for _, c := range item.Children {
			if len(children) >= maxChildren {
				break
			}
			cn, ok := sanitizeNavNode(c, false, 0)
			if !ok {
				continue
			}
			children = append(children, cn)
		}
		node.Children = children
	}
	return node, true
}

func defaultNavItems(base domain.BasePageData) []resolvedNavItem {
	items := make([]resolvedNavItem, 0, 3+len(base.Nav.Pages))
	items = append(items, resolvedNavItem{
		Label: "首页",
		URL:   "/",
		Icon:  "color-home",
	})
	if len(base.Nav.Categories) > 0 {
		catChildren := make([]resolvedNavItem, 0, len(base.Nav.Categories))
		for _, c := range base.Nav.Categories {
			catChildren = append(catChildren, resolvedNavItem{
				Label: c.Name,
				URL:   c.URLPath(),
				Count: c.PostCount,
				IsSub: c.IsChild(),
			})
		}
		items = append(items, resolvedNavItem{
			Label:    "分类",
			URL:      "#",
			Icon:     "color-archive",
			Children: catChildren,
		})
	}
	items = append(items, resolvedNavItem{
		Label: "归档",
		URL:   "/archives/",
		Icon:  "color-calendar",
	})
	for _, p := range base.Nav.Pages {
		iconID := "color-folder"
		switch {
		case p.Slug == "about":
			iconID = "color-user"
		case p.Template == domain.PageTemplateLinks || p.Slug == "links":
			iconID = "color-link"
		}
		items = append(items, resolvedNavItem{
			Label: p.Title,
			URL:   p.URLPath(),
			Icon:  iconID,
		})
	}
	return items
}

func markNavActive(items []resolvedNavItem, pageKind, canonical string) {
	for i := range items {
		childActive := false
		for j := range items[i].Children {
			if isNavURLActive(pageKind, canonical, items[i].Children[j].URL) {
				items[i].Children[j].Active = true
				items[i].Children[j].SelfActive = true
				childActive = true
			}
		}
		selfActive := isNavURLActive(pageKind, canonical, items[i].URL)
		items[i].SelfActive = selfActive
		if childActive || selfActive {
			items[i].Active = true
		}
	}
}

func isNavURLActive(pageKind, canonical, navURL string) bool {
	if navURL == "" || navURL == "#" {
		return false
	}
	if navURL == "/" {
		return pageKind == "home"
	}
	if strings.HasPrefix(navURL, "http://") || strings.HasPrefix(navURL, "https://") {
		return false
	}
	target := strings.TrimRight(navURL, "/")
	if target == "" {
		target = "/"
	}
	if (target == "/archives" && pageKind == "archives") ||
		(target == "/search" && pageKind == "search") ||
		(target == "/account" && pageKind == "account") {
		return true
	}
	if isActivePath(canonical, navURL) {
		return true
	}
	u, err := url.Parse(canonical)
	if err != nil {
		return false
	}
	cur := strings.TrimRight(u.Path, "/")
	if cur == "" {
		cur = "/"
	}
	if (strings.HasPrefix(target, "/categories/") || strings.HasPrefix(target, "/tags/")) &&
		strings.HasPrefix(cur, target+"/page/") {
		return true
	}
	if target == "/account" && strings.HasPrefix(cur, "/account/") {
		return true
	}
	return false
}

func normalizeNavMaxVisible(n int) int {
	if n < 2 || n > 12 {
		return 4
	}
	return n
}

// splitDesktopNav 按桌面端最大可见项数 maxVis（含「更多 ▾」按钮在内）切分一级导航：
// 当总数 N <= maxVis 时全量平铺；当 N > maxVis 时前 maxVis-1 项留主栏，第 maxVis 项起预放入「更多 ▾」。
func splitDesktopNav(all []resolvedNavItem, maxVis int) (primary, overflow []resolvedNavItem, overflowActive bool) {
	if len(all) <= maxVis {
		return all, nil, false
	}
	cut := maxVis - 1
	primary = all[:cut]
	overflow = all[cut:]
	for _, it := range overflow {
		if it.Active {
			overflowActive = true
			break
		}
	}
	return primary, overflow, overflowActive
}

func normalizeLoadingAnimation(raw string) string {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "none", "concise", "lollipop", "taiji", "device":
		return strings.TrimSpace(strings.ToLower(raw))
	default:
		return "concise"
	}
}

// buildThemeStyleCSS 根据经 WCAG AA 派生的安全色板生成一行动态 CSS 变量覆写规则。
func buildThemeStyleCSS(p domain.ThemePalette) template.CSS {
	var b strings.Builder
	b.Grow(320)
	b.WriteString(":root{--color-brand:")
	b.WriteString(p.Brand)
	b.WriteString(";--color-brand-hover:")
	b.WriteString(p.BrandHover)
	b.WriteString(";--color-brand-text:")
	b.WriteString(p.BrandText)
	b.WriteString(";--color-brand-solid:")
	b.WriteString(p.BrandSolid)
	b.WriteString(";--color-brand-solid-hover:")
	b.WriteString(p.BrandText)
	b.WriteString(";--color-brand-soft:")
	b.WriteString(p.BrandSoft)
	b.WriteString(";--color-brand-on-dark:")
	b.WriteString(p.DarkBrandText)
	b.WriteString(`}html[data-theme="dark"]{--color-brand:`)
	b.WriteString(p.DarkBrand)
	b.WriteString(";--color-brand-hover:")
	b.WriteString(p.DarkBrandText)
	b.WriteString(";--color-brand-text:")
	b.WriteString(p.DarkBrandText)
	b.WriteString(";--color-brand-solid:")
	b.WriteString(p.DarkBrandSolid)
	b.WriteString(";--color-brand-solid-hover:")
	b.WriteString(p.DarkBrand)
	b.WriteString(";--color-brand-soft:")
	b.WriteString(p.DarkBrandSoft)
	b.WriteString("}")
	return template.CSS(b.String())
}

func buildDefaultFaviconTag(brandHex string) template.HTML {
	hex := strings.TrimPrefix(domain.NormalizeHexColor(brandHex, "#409eff"), "#")
	return template.HTML(`<link rel="icon" type="image/svg+xml" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32'%3E%3Crect width='32' height='32' rx='8' fill='%23` + hex + `'/%3E%3Cpath d='M9 10h14L9 22h14' fill='none' stroke='%23fff' stroke-width='3' stroke-linecap='round' stroke-linejoin='round'/%3E%3C/svg%3E">`)
}

func absURL(siteURL, rel string) string {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return ""
	}
	if strings.HasPrefix(rel, "http://") || strings.HasPrefix(rel, "https://") {
		return rel
	}
	base := strings.TrimRight(strings.TrimSpace(siteURL), "/")
	if base == "" {
		return rel
	}
	if strings.HasPrefix(rel, "/") {
		return base + rel
	}
	return base + "/" + rel
}

func isActivePath(canonical, relPath string) bool {
	if canonical == "" || relPath == "" {
		return false
	}
	u, err := url.Parse(canonical)
	if err != nil {
		return false
	}
	cur := strings.TrimRight(u.Path, "/")
	target := strings.TrimRight(relPath, "/")
	if cur == "" {
		cur = "/"
	}
	if target == "" {
		target = "/"
	}
	return cur == target
}

func hostLabel(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "链接"
	}
	host := strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	if idx := strings.IndexByte(host, '.'); idx > 0 {
		brand := host[:idx]
		switch brand {
		case "github":
			return "GitHub"
		case "gitlab":
			return "GitLab"
		case "x", "twitter":
			return "X"
		case "weibo":
			return "微博"
		case "zhihu":
			return "知乎"
		case "juejin":
			return "掘金"
		}
		return host
	}
	return host
}

func socialIcon(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "external-link"
	}
	host := strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	if strings.HasPrefix(host, "github.") {
		return "github"
	}
	return "external-link"
}

// filterCarouselSlides 仅保留带有有效封面图的轮播候选文章（最多 5 篇，与规范 2.4 一致），避免空白或占位图轮播。
func filterCarouselSlides(posts []domain.Post) []domain.Post {
	out := make([]domain.Post, 0, len(posts))
	for _, p := range posts {
		if p.PrimaryCover() == nil {
			continue
		}
		out = append(out, p)
		if len(out) == 5 {
			break
		}
	}
	return out
}

// buildPageNumbers 生成带折叠省略号（以 0 表示）的页码列表。
func buildPageNumbers(pg domain.Pagination) []int {
	total := pg.TotalPages
	cur := pg.CurrentPage
	if total <= 1 {
		return nil
	}
	if cur < 1 {
		cur = 1
	}
	if cur > total {
		cur = total
	}
	if total <= 7 {
		nums := make([]int, total)
		for i := 0; i < total; i++ {
			nums[i] = i + 1
		}
		return nums
	}

	nums := []int{1}
	start := maxInt(2, cur-1)
	end := minInt(total-1, cur+1)
	if cur <= 3 {
		start = 2
		end = 4
	} else if cur >= total-2 {
		start = total - 3
		end = total - 1
	}
	if start > 2 {
		nums = append(nums, 0)
	}
	for i := start; i <= end; i++ {
		nums = append(nums, i)
	}
	if end < total-1 {
		nums = append(nums, 0)
	}
	nums = append(nums, total)
	return nums
}

func makeDict(kv ...any) (map[string]any, error) {
	if len(kv)%2 != 0 {
		return nil, fmt.Errorf("dict 参数数量必须为偶数")
	}
	m := make(map[string]any, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict 键必须为字符串类型")
		}
		m[k] = kv[i+1]
	}
	return m, nil
}

func hasComments(site domain.SiteConfig) bool {
	p := strings.TrimSpace(site.CommentProvider)
	if p == "builtin" {
		return true
	}
	if p != "giscus" && p != "twikoo" && p != "artalk" {
		return false
	}
	raw := strings.TrimSpace(site.CommentConfigJSON)
	if raw == "" || raw == "{}" {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil || len(obj) == 0 {
		return false
	}
	return true
}

// mergedAuthorLinks 将 Site.AuthorGitHub 与 Site.AuthorSameAs 安全合并并去重（仅放行 http/https 外链）。
func mergedAuthorLinks(site domain.SiteConfig) []string {
	seen := make(map[string]struct{}, len(site.AuthorSameAs)+1)
	out := make([]string, 0, len(site.AuthorSameAs)+1)
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		low := strings.ToLower(s)
		if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
			return
		}
		key := strings.TrimRight(low, "/")
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, s)
	}
	if site.AuthorGitHub != "" {
		add(site.AuthorGitHub)
	}
	for _, raw := range site.AuthorSameAs {
		add(raw)
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
