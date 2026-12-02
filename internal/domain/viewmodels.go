package domain

import (
	"strings"
	"time"
)

// AssetFile 表示主题构建期带内容哈希的单个前端静态资产文件。
type AssetFile struct {
	Name       string // 逻辑文件名，如 style.css
	HashedName string // 带 8 位哈希文件名，如 style.a1b2c3d4.css
	URLPath    string // 站点访问路径，如 /assets/style.a1b2c3d4.css
	Content    []byte // 原始未压缩字节
}

// AssetManifest 汇总当前主题版本的全部哈希静态资源路径，供模板与 SSG 共享。
type AssetManifest struct {
	StyleCSS      string
	AppJS         string
	HomeJS        string
	PostJS        string
	SpriteSVG     string
	ColorIconsSVG string
	Files         []AssetFile
}

// BreadcrumbItem 表示页面面包屑与 JSON-LD BreadcrumbList 的单级节点。
type BreadcrumbItem struct {
	Name string
	URL  string
}

// Pagination 表示列表页静态分页上下文。
type Pagination struct {
	CurrentPage int
	TotalPages  int
	TotalItems  int
	PrevURL     string
	NextURL     string
	BasePath    string // 首页为空 ""，分类页为 "/categories/go"，标签页为 "/tags/docker"
}

// PageURL 返回指定页码的规范相对 URL（第 1 页返回目录根路径，>=2 返回 /page/{n}/）。
func (p Pagination) PageURL(page int) string {
	base := strings.TrimRight(strings.TrimSpace(p.BasePath), "/")
	if page <= 1 {
		if base == "" {
			return "/"
		}
		return base + "/"
	}
	if base == "" {
		return "/page/" + itoa(page) + "/"
	}
	return base + "/page/" + itoa(page) + "/"
}

// NavData 表示双层顶部导航与移动端抽屉所需的菜单数据。
type NavData struct {
	Pages      []Page     // 上栏独立页面导航（show_in_nav = 1 且已发布）
	Categories []Category // 全部分类
}

// SidebarData 表示桌面端右侧边栏 4 个核心模块的数据集合。
type SidebarData struct {
	Site            SiteConfig
	TotalPosts      int
	TotalCategories int
	HotPosts        []Post
	Tags            []Tag
	TOC             []TOCItem // 仅文章页或启用目录的独立页填充
}

// PageMeta 汇总 HTML <head> 的 SEO Meta、Canonical、OG 与 Twitter Card 数据。
type PageMeta struct {
	Title          string
	Description    string
	Canonical      string
	MarkdownURL    string // 文章页对应的纯 Markdown 链接（<link rel="alternate" type="text/markdown">），草稿预览与非文章页留空
	Robots         string
	OGType         string // "website" 或 "article"
	OGImage        string
	OGImageWidth   int
	OGImageHeight  int
	OGImageAlt     string
	PublishedTime  *time.Time
	ModifiedTime   *time.Time
	ArticleSection string
	ArticleTags    []string
	IsHome         bool // 仅首页第 1 页为 true，用于按需输出 Google/Bing 站长验证 Meta
}

// BasePageData 是所有前台页面 ViewModel 的公共骨架。
type BasePageData struct {
	Site            SiteConfig
	Assets          AssetManifest
	Nav             NavData
	Sidebar         SidebarData
	Meta            PageMeta
	Breadcrumbs     []BreadcrumbItem
	IsPostPage      bool   // 控制文章页顶栏下滑切换为标题
	HeaderPostTitle string // 文章页折叠顶栏展示标题（须渲染为 <span aria-hidden="true">）
	DraftPreview    bool   // 为 true 时在顶部渲染「草稿预览模式」提示条
	CSPNonce        string // 后台草稿预览动态注入的 CSP Nonce（静态构建时为空）
	NowYear         int    // 页脚版权年份
}

// HomePageData 表示首页及首页分页视图模型。
type HomePageData struct {
	BasePageData
	CarouselPosts []Post
	FeaturedPosts []Post
	Posts         []Post
	Pagination    Pagination
}

// PostPageData 表示文章详情页视图模型。
type PostPageData struct {
	BasePageData
	Post         Post
	PrevPost     *Post
	NextPost     *Post
	RelatedPosts []Post
}

// ListPageData 表示分类页或标签页视图模型。
type ListPageData struct {
	BasePageData
	Kind           string // "category" 或 "tag"
	Heading        string
	Description    string
	Slug           string
	Category       *Category  // 分类页当前分类
	ParentCategory *Category  // 当前为二级子分类时指向所属一级父分类
	SubCategories  []Category // 当前分类家族的全部二级子分类（父分类页与子分类页共用）
	Posts          []Post
	Pagination     Pagination
}

// ArchiveGroup 表示按年月分组的归档时间线区块。
type ArchiveGroup struct {
	Year  int
	Month int
	Posts []Post
}

// ArchivesPageData 表示 /archives/ 系统聚合归档页视图模型。
type ArchivesPageData struct {
	BasePageData
	TotalPosts int
	Groups     []ArchiveGroup
}

// StaticPageData 表示普通独立页面（template='page'）视图模型。
type StaticPageData struct {
	BasePageData
	Page Page
}

// LinksPageData 表示友链独立页面（template='links'）视图模型。
type LinksPageData struct {
	BasePageData
	Page  Page
	Links []Link
}

// SearchPageData 表示 /search/ 站内搜索页视图模型。
type SearchPageData struct {
	BasePageData
}

// AccountPageData 表示 /account/ 个人中心及 /account/settings/ 账号设置页视图模型。
type AccountPageData struct {
	BasePageData
	Section string // 空为个人中心，settings 为账号设置独立页
}

// NotFoundPageData 表示 /404.html 静态错误页视图模型。
type NotFoundPageData struct {
	BasePageData
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
