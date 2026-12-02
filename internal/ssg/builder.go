package ssg

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"zblog/internal/domain"
)

const (
	templateVersionFile    = ".template-version"
	releaseFingerprintFile = ".release-fingerprint"
)

// siteSnapshot 汇总一次完整构建所需的全部只读领域快照，避免构建过程产生 N+1 数据库查询。
type siteSnapshot struct {
	Site           domain.SiteConfig
	Manifest       domain.AssetManifest
	Nav            domain.NavData
	BaseSidebar    domain.SidebarData
	AllPosts       []domain.Post // 按置顶 + 发布时间倒序
	PostsByPubTime []domain.Post // 纯按发布时间倒序（用于上下篇与归档）
	CarouselPosts  []domain.Post
	FeaturedPosts  []domain.Post
	Categories     []domain.Category
	Tags           []domain.Tag
	PublishedPages []domain.Page
	ActiveLinks    []domain.Link
	Now            time.Time
}

// loadSiteSnapshot 从只读存储一次性拉取渲染所需的全部站点数据。
func (e *Engine) loadSiteSnapshot(ctx context.Context) (*siteSnapshot, error) {
	settingsKV, err := e.store.GetSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取站点配置失败: %w", err)
	}
	site := domain.ParseSiteConfig(settingsKV, e.cfg.SiteURL)

	allPosts, err := e.store.ListAllPublishedPosts(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取已发布文章列表失败: %w", err)
	}
	categories, err := e.store.ListCategories(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取分类列表失败: %w", err)
	}
	tags, err := e.store.ListTags(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取标签列表失败: %w", err)
	}
	topTags := deriveTopTags(tags, 30)
	hotPosts := deriveHotPosts(allPosts, 5)
	carouselPosts := deriveCarouselPosts(allPosts, 5)
	featuredPosts := deriveFeaturedPosts(allPosts, 6)
	pagesRaw, err := e.store.ListPages(ctx, true)
	if err != nil {
		return nil, fmt.Errorf("读取已发布独立页失败: %w", err)
	}
	// 过滤掉与系统保留字、后台路径或 IndexNow 密钥冲突的独立页，防止构建阶段覆写系统页或混入 Sitemap。
	pages := make([]domain.Page, 0, len(pagesRaw))
	for _, pg := range pagesRaw {
		if err := domain.ValidatePageSlug(pg.Slug, e.cfg.AdminPath, e.cfg.IndexNowKey); err != nil {
			if e.logger != nil {
				e.logger.Warn("独立页 Slug 与系统保留路由冲突，静态构建已跳过该页", "slug", pg.Slug, "err", err)
			}
			continue
		}
		pages = append(pages, pg)
	}
	links, err := e.store.ListLinks(ctx, true)
	if err != nil {
		return nil, fmt.Errorf("读取活跃友链失败: %w", err)
	}

	navPages := make([]domain.Page, 0, len(pages))
	for _, p := range pages {
		if p.ShowInNav {
			navPages = append(navPages, p)
		}
	}

	byPub := selectRecentPostsByPublished(allPosts, 0)

	return &siteSnapshot{
		Site:     site,
		Manifest: e.renderer.AssetManifest(),
		Nav: domain.NavData{
			Pages:      navPages,
			Categories: categories,
		},
		BaseSidebar: domain.SidebarData{
			Site:            site,
			TotalPosts:      len(allPosts),
			TotalCategories: len(categories),
			HotPosts:        hotPosts,
			Tags:            topTags,
		},
		AllPosts:       allPosts,
		PostsByPubTime: byPub,
		CarouselPosts:  carouselPosts,
		FeaturedPosts:  featuredPosts,
		Categories:     categories,
		Tags:           tags,
		PublishedPages: pages,
		ActiveLinks:    links,
		Now:            time.Now(),
	}, nil
}

func (s *siteSnapshot) newBasePageData(meta domain.PageMeta, breadcrumbs []domain.BreadcrumbItem, toc []domain.TOCItem) domain.BasePageData {
	sidebar := s.BaseSidebar
	sidebar.TOC = toc
	return domain.BasePageData{
		Site:        s.Site,
		Assets:      s.Manifest,
		Nav:         s.Nav,
		Sidebar:     sidebar,
		Meta:        meta,
		Breadcrumbs: breadcrumbs,
		NowYear:     s.Now.Year(),
	}
}

func postPublishedTime(p domain.Post) time.Time {
	if p.PublishedAt == nil {
		return time.Time{}
	}
	return *p.PublishedAt
}

func comparePostsPubDesc(a, b domain.Post) bool {
	ta, tb := postPublishedTime(a), postPublishedTime(b)
	if !ta.Equal(tb) {
		return ta.After(tb)
	}
	return a.ID > b.ID
}

func deriveTopTags(tags []domain.Tag, limit int) []domain.Tag {
	out := make([]domain.Tag, 0, len(tags))
	for _, t := range tags {
		if t.PostCount > 0 {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PostCount != out[j].PostCount {
			return out[i].PostCount > out[j].PostCount
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func deriveHotPosts(posts []domain.Post, limit int) []domain.Post {
	out := append([]domain.Post(nil), posts...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Views != out[j].Views {
			return out[i].Views > out[j].Views
		}
		return comparePostsPubDesc(out[i], out[j])
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func deriveCarouselPosts(posts []domain.Post, limit int) []domain.Post {
	var out []domain.Post
	for _, p := range posts {
		if p.IsCarousel && p.PrimaryCover() != nil {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return comparePostsPubDesc(out[i], out[j])
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func deriveFeaturedPosts(posts []domain.Post, limit int) []domain.Post {
	var out []domain.Post
	for _, p := range posts {
		if p.IsFeatured {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return comparePostsPubDesc(out[i], out[j])
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// buildFull 执行 L2 全量双缓冲静态构建，校验关键产物后原子切换 www/current 相对软链。
func (e *Engine) buildFull(ctx context.Context) (releaseName string, pageCount int, err error) {
	snap, err := e.loadSiteSnapshot(ctx)
	if err != nil {
		return "", 0, err
	}

	if err := os.MkdirAll(e.cfg.ReleasesDir(), 0o750); err != nil {
		return "", 0, fmt.Errorf("创建 releases 根目录失败: %w", err)
	}
	releaseName, releaseDir, err := e.allocateReleaseDir(snap.Now.UTC())
	if err != nil {
		return "", 0, err
	}
	e.setBuildingRelease(releaseName)
	cleanupOnErr := true
	defer func() {
		e.setBuildingRelease("")
		if cleanupOnErr {
			_ = os.RemoveAll(releaseDir)
		}
	}()

	// 1. 导出带内容哈希的静态主题资产至 release/assets/（与 HTML 随软链原子同步）。
	for _, asset := range snap.Manifest.Files {
		rel := "assets/" + asset.HashedName
		if err := writeReleaseFile(releaseDir, rel, asset.Content); err != nil {
			return "", 0, err
		}
	}

	var sitemapEntries []sitemapEntry
	latestAllMod := latestPostModTime(snap.AllPosts)

	// 2. 首页及分页（第 1 页 index,follow + IsHome=true 写入 Sitemap；第 2 页起 noindex,follow 指向自身 canonical）。
	homePages := paginatePosts(snap.AllPosts, snap.Site.PostsPerPage, "")
	for _, pg := range homePages {
		var meta domain.PageMeta
		var relFile string
		var carousel, featured []domain.Post
		if pg.Pagination.CurrentPage == 1 {
			title := snap.Site.SiteTitle
			if snap.Site.SiteSubtitle != "" {
				title = snap.Site.SiteTitle + " - " + snap.Site.SiteSubtitle
			}
			meta = domain.PageMeta{
				Title:       title,
				Description: snap.Site.SiteDescription,
				Canonical:   joinSiteURL(snap.Site.SiteURL, "/"),
				Robots:      "index, follow",
				OGType:      "website",
				IsHome:      true,
			}
			applyDefaultOGImage(&meta, snap.Site)
			relFile = "index.html"
			carousel = snap.CarouselPosts
			featured = snap.FeaturedPosts
			sitemapEntries = append(sitemapEntries, sitemapEntry{
				Loc:     meta.Canonical,
				LastMod: latestAllMod,
			})
		} else {
			pagePath := pg.Pagination.PageURL(pg.Pagination.CurrentPage)
			meta = domain.PageMeta{
				Title:       fmt.Sprintf("第 %d 页 - %s", pg.Pagination.CurrentPage, snap.Site.SiteTitle),
				Description: snap.Site.SiteDescription,
				Canonical:   joinSiteURL(snap.Site.SiteURL, pagePath),
				Robots:      "noindex, follow",
				OGType:      "website",
				IsHome:      false,
			}
			applyDefaultOGImage(&meta, snap.Site)
			relFile = fmt.Sprintf("page/%d/index.html", pg.Pagination.CurrentPage)
		}

		var buf bytes.Buffer
		data := domain.HomePageData{
			BasePageData:  snap.newBasePageData(meta, nil, nil),
			CarouselPosts: carousel,
			FeaturedPosts: featured,
			Posts:         pg.Posts,
			Pagination:    pg.Pagination,
		}
		if err := e.renderer.RenderHome(&buf, data); err != nil {
			return "", 0, fmt.Errorf("渲染首页第 %d 页失败: %w", pg.Pagination.CurrentPage, err)
		}
		if err := writeReleaseFile(releaseDir, relFile, buf.Bytes()); err != nil {
			return "", 0, err
		}
		pageCount++
	}

	// 3. 全部已发布文章详情页（在内存中预计算上下篇与相关推荐，零 N+1 查询）。
	prevMap, nextMap := computeAdjacentPosts(snap.PostsByPubTime)
	for i := range snap.AllPosts {
		post := snap.AllPosts[i]
		if err := domain.ValidatePostSlug(post.Slug); err != nil {
			return "", 0, fmt.Errorf("非法文章 Slug %q: %w", post.Slug, err)
		}
		related := computeRelatedPosts(post, snap.AllPosts, 4)
		htmlBytes, postCanonical, err := e.renderPostHTML(snap, post, prevMap[post.ID], nextMap[post.ID], related)
		if err != nil {
			return "", 0, fmt.Errorf("渲染文章 %q 失败: %w", post.Slug, err)
		}
		if err := writeReleaseFile(releaseDir, fmt.Sprintf("posts/%s.html", post.Slug), htmlBytes); err != nil {
			return "", 0, err
		}
		mdBytes := buildPostMarkdown(snap.Site, post)
		if err := writeReleaseFile(releaseDir, fmt.Sprintf("posts/%s.md", post.Slug), mdBytes); err != nil {
			return "", 0, err
		}
		sitemapEntries = append(sitemapEntries, sitemapEntry{
			Loc:     postCanonical,
			LastMod: post.ContentUpdatedAt,
		})
		pageCount++
	}

	// 4. 分类列表与分页（父分类自动聚合自身直属及所有二级子分类已发布文章，按发布时间倒序）。
	catByID := make(map[int64]domain.Category, len(snap.Categories))
	for _, cat := range snap.Categories {
		catByID[cat.ID] = cat
	}
	postsByCat := groupPostsByCategory(snap.PostsByPubTime, snap.Categories)
	for _, cat := range snap.Categories {
		if err := domain.ValidateSlug(cat.Slug); err != nil {
			return "", 0, fmt.Errorf("非法分类 Slug %q: %w", cat.Slug, err)
		}
		catCopy := cat
		catPosts := postsByCat[cat.ID]
		catPages := paginatePosts(catPosts, snap.Site.PostsPerPage, "/categories/"+cat.Slug)
		catLatest := latestPostModTime(catPosts)

		crumbs := []domain.BreadcrumbItem{{Name: "首页", URL: "/"}}
		var parentCat *domain.Category
		var subCats []domain.Category
		if cat.IsChild() {
			var parent domain.Category
			if cat.ParentID != nil {
				if p, ok := catByID[*cat.ParentID]; ok {
					parent = p
				} else if cat.Parent != nil {
					parent = *cat.Parent
				}
			} else if cat.Parent != nil {
				parent = *cat.Parent
			}
			if parent.ID > 0 {
				parentCopy := parent
				parentCat = &parentCopy
				subCats = parent.Children
				crumbs = append(crumbs, domain.BreadcrumbItem{Name: parent.Name, URL: parent.URLPath()})
			}
		} else {
			subCats = cat.Children
		}
		crumbs = append(crumbs, domain.BreadcrumbItem{Name: cat.Name, URL: cat.URLPath()})

		for _, pg := range catPages {
			pagePath := pg.Pagination.PageURL(pg.Pagination.CurrentPage)
			title := cat.Name + " - " + snap.Site.SiteTitle
			robots := "index, follow"
			if pg.Pagination.CurrentPage > 1 {
				title = fmt.Sprintf("%s（第 %d 页） - %s", cat.Name, pg.Pagination.CurrentPage, snap.Site.SiteTitle)
				robots = "noindex, follow"
			} else if len(catPosts) == 0 {
				robots = "noindex, follow"
			}
			desc := strings.TrimSpace(cat.Description)
			if desc == "" {
				desc = fmt.Sprintf("%s 分类下的全部文章 - %s", cat.Name, snap.Site.SiteTitle)
			}
			meta := domain.PageMeta{
				Title:       title,
				Description: desc,
				Canonical:   joinSiteURL(snap.Site.SiteURL, pagePath),
				Robots:      robots,
				OGType:      "website",
			}
			applyDefaultOGImage(&meta, snap.Site)
			var buf bytes.Buffer
			data := domain.ListPageData{
				BasePageData:   snap.newBasePageData(meta, crumbs, nil),
				Kind:           "category",
				Heading:        cat.Name,
				Description:    cat.Description,
				Slug:           cat.Slug,
				Category:       &catCopy,
				ParentCategory: parentCat,
				SubCategories:  subCats,
				Posts:          pg.Posts,
				Pagination:     pg.Pagination,
			}
			if err := e.renderer.RenderList(&buf, data); err != nil {
				return "", 0, fmt.Errorf("渲染分类 %q 第 %d 页失败: %w", cat.Slug, pg.Pagination.CurrentPage, err)
			}
			relFile := fmt.Sprintf("categories/%s/index.html", cat.Slug)
			if pg.Pagination.CurrentPage > 1 {
				relFile = fmt.Sprintf("categories/%s/page/%d/index.html", cat.Slug, pg.Pagination.CurrentPage)
			}
			if err := writeReleaseFile(releaseDir, relFile, buf.Bytes()); err != nil {
				return "", 0, err
			}
			// 仅当分类第 1 页存在已发布文章（含父分类聚合的子分类文章）时写入 sitemap.xml。
			if pg.Pagination.CurrentPage == 1 && len(catPosts) > 0 {
				sitemapEntries = append(sitemapEntries, sitemapEntry{
					Loc:     meta.Canonical,
					LastMod: catLatest,
				})
			}
			pageCount++
		}
	}

	// 5. 标签列表与分页（按发布时间倒序；关联文章数 < TagIndexMinPosts 或第 2 页起严格设为 noindex, follow 且不写入 Sitemap）。
	postsByTag := groupPostsByTag(snap.PostsByPubTime)
	for _, tag := range snap.Tags {
		if err := domain.ValidateSlug(tag.Slug); err != nil {
			return "", 0, fmt.Errorf("非法标签 Slug %q: %w", tag.Slug, err)
		}
		tagPosts := postsByTag[tag.ID]
		tagPages := paginatePosts(tagPosts, snap.Site.PostsPerPage, "/tags/"+tag.Slug)
		tagLatest := latestPostModTime(tagPosts)
		allowIndex := len(tagPosts) >= snap.Site.TagIndexMinPosts
		for _, pg := range tagPages {
			pagePath := pg.Pagination.PageURL(pg.Pagination.CurrentPage)
			title := fmt.Sprintf("标签：%s - %s", tag.Name, snap.Site.SiteTitle)
			robots := "noindex, follow"
			if pg.Pagination.CurrentPage > 1 {
				title = fmt.Sprintf("标签：%s（第 %d 页） - %s", tag.Name, pg.Pagination.CurrentPage, snap.Site.SiteTitle)
			} else if allowIndex {
				robots = "index, follow"
			}
			meta := domain.PageMeta{
				Title:       title,
				Description: fmt.Sprintf("带有标签「%s」的文章合集 - %s", tag.Name, snap.Site.SiteTitle),
				Canonical:   joinSiteURL(snap.Site.SiteURL, pagePath),
				Robots:      robots,
				OGType:      "website",
			}
			applyDefaultOGImage(&meta, snap.Site)
			crumbs := []domain.BreadcrumbItem{
				{Name: "首页", URL: "/"},
				{Name: "标签：" + tag.Name, URL: tag.URLPath()},
			}
			var buf bytes.Buffer
			data := domain.ListPageData{
				BasePageData: snap.newBasePageData(meta, crumbs, nil),
				Kind:         "tag",
				Heading:      tag.Name,
				Slug:         tag.Slug,
				Posts:        pg.Posts,
				Pagination:   pg.Pagination,
			}
			if err := e.renderer.RenderList(&buf, data); err != nil {
				return "", 0, fmt.Errorf("渲染标签 %q 第 %d 页失败: %w", tag.Slug, pg.Pagination.CurrentPage, err)
			}
			relFile := fmt.Sprintf("tags/%s/index.html", tag.Slug)
			if pg.Pagination.CurrentPage > 1 {
				relFile = fmt.Sprintf("tags/%s/page/%d/index.html", tag.Slug, pg.Pagination.CurrentPage)
			}
			if err := writeReleaseFile(releaseDir, relFile, buf.Bytes()); err != nil {
				return "", 0, err
			}
			if pg.Pagination.CurrentPage == 1 && allowIndex {
				sitemapEntries = append(sitemapEntries, sitemapEntry{
					Loc:     meta.Canonical,
					LastMod: tagLatest,
				})
			}
			pageCount++
		}
	}

	// 6. 系统聚合归档页 /archives/。
	{
		meta := domain.PageMeta{
			Title:       "文章归档 - " + snap.Site.SiteTitle,
			Description: fmt.Sprintf("%s 全部 %d 篇文章的时间线归档", snap.Site.SiteTitle, len(snap.AllPosts)),
			Canonical:   joinSiteURL(snap.Site.SiteURL, "/archives/"),
			Robots:      "index, follow",
			OGType:      "website",
		}
		applyDefaultOGImage(&meta, snap.Site)
		crumbs := []domain.BreadcrumbItem{
			{Name: "首页", URL: "/"},
			{Name: "归档", URL: "/archives/"},
		}
		var buf bytes.Buffer
		data := domain.ArchivesPageData{
			BasePageData: snap.newBasePageData(meta, crumbs, nil),
			TotalPosts:   len(snap.PostsByPubTime),
			Groups:       buildArchiveGroups(snap.PostsByPubTime),
		}
		if err := e.renderer.RenderArchives(&buf, data); err != nil {
			return "", 0, fmt.Errorf("渲染归档页失败: %w", err)
		}
		if err := writeReleaseFile(releaseDir, "archives/index.html", buf.Bytes()); err != nil {
			return "", 0, err
		}
		sitemapEntries = append(sitemapEntries, sitemapEntry{
			Loc:     meta.Canonical,
			LastMod: latestAllMod,
		})
		pageCount++
	}

	// 7. 全部已发布独立页（支持 page 与 links 两种模板）。
	for _, pg := range snap.PublishedPages {
		title := pg.Title
		if strings.TrimSpace(pg.SEOTitle) != "" {
			title = strings.TrimSpace(pg.SEOTitle)
		}
		desc := strings.TrimSpace(pg.SEODescription)
		if desc == "" {
			desc = domain.EffectiveSummary("", pg.ContentHTML, 150)
		}
		if desc == "" {
			desc = snap.Site.SiteDescription
		}
		meta := domain.PageMeta{
			Title:       title + " - " + snap.Site.SiteTitle,
			Description: desc,
			Canonical:   joinSiteURL(snap.Site.SiteURL, pg.URLPath()),
			Robots:      "index, follow",
			OGType:      "website",
		}
		applyDefaultOGImage(&meta, snap.Site)
		crumbs := []domain.BreadcrumbItem{
			{Name: "首页", URL: "/"},
			{Name: pg.Title, URL: pg.URLPath()},
		}
		var buf bytes.Buffer
		base := snap.newBasePageData(meta, crumbs, pg.TOC)
		if pg.Template == domain.PageTemplateLinks {
			if err := e.renderer.RenderLinks(&buf, domain.LinksPageData{
				BasePageData: base,
				Page:         pg,
				Links:        snap.ActiveLinks,
			}); err != nil {
				return "", 0, fmt.Errorf("渲染友链页 %q 失败: %w", pg.Slug, err)
			}
		} else {
			if err := e.renderer.RenderPage(&buf, domain.StaticPageData{
				BasePageData: base,
				Page:         pg,
			}); err != nil {
				return "", 0, fmt.Errorf("渲染独立页 %q 失败: %w", pg.Slug, err)
			}
		}
		if err := writeReleaseFile(releaseDir, pg.Slug+"/index.html", buf.Bytes()); err != nil {
			return "", 0, err
		}
		sitemapEntries = append(sitemapEntries, sitemapEntry{
			Loc:     meta.Canonical,
			LastMod: pg.ContentUpdatedAt,
		})
		pageCount++
	}

	// 8. 站内搜索页 /search/（noindex, nofollow，不写入 Sitemap）。
	{
		meta := domain.PageMeta{
			Title:       "站内搜索 - " + snap.Site.SiteTitle,
			Description: snap.Site.SiteDescription,
			Robots:      "noindex, nofollow",
			OGType:      "website",
		}
		crumbs := []domain.BreadcrumbItem{
			{Name: "首页", URL: "/"},
			{Name: "搜索", URL: "/search/"},
		}
		var buf bytes.Buffer
		if err := e.renderer.RenderSearch(&buf, domain.SearchPageData{
			BasePageData: snap.newBasePageData(meta, crumbs, nil),
		}); err != nil {
			return "", 0, fmt.Errorf("渲染搜索页失败: %w", err)
		}
		if err := writeReleaseFile(releaseDir, "search/index.html", buf.Bytes()); err != nil {
			return "", 0, err
		}
		pageCount++
	}

	// 8.5. 前台个人中心壳页 /account/（noindex, nofollow，不写入 Sitemap）。
	{
		meta := domain.PageMeta{
			Title:       "个人中心 - " + snap.Site.SiteTitle,
			Description: "管理站内消息通知、历史评论记录与点赞文章。",
			Robots:      "noindex, nofollow",
			OGType:      "website",
		}
		crumbs := []domain.BreadcrumbItem{
			{Name: "首页", URL: "/"},
			{Name: "个人中心", URL: "/account/"},
		}
		var buf bytes.Buffer
		if err := e.renderer.RenderAccount(&buf, domain.AccountPageData{
			BasePageData: snap.newBasePageData(meta, crumbs, nil),
		}); err != nil {
			return "", 0, fmt.Errorf("渲染个人中心页失败: %w", err)
		}
		if err := writeReleaseFile(releaseDir, "account/index.html", buf.Bytes()); err != nil {
			return "", 0, err
		}
		pageCount++
	}

	// 8.6. 前台账号设置独立页 /account/settings/（noindex, nofollow，不写入 Sitemap）。
	{
		meta := domain.PageMeta{
			Title:       "账号设置 - " + snap.Site.SiteTitle,
			Description: "维护个人基础资料与修改登录密码。",
			Robots:      "noindex, nofollow",
			OGType:      "website",
		}
		crumbs := []domain.BreadcrumbItem{
			{Name: "首页", URL: "/"},
			{Name: "个人中心", URL: "/account/"},
			{Name: "账号设置", URL: "/account/settings/"},
		}
		var buf bytes.Buffer
		if err := e.renderer.RenderAccount(&buf, domain.AccountPageData{
			BasePageData: snap.newBasePageData(meta, crumbs, nil),
			Section:      "settings",
		}); err != nil {
			return "", 0, fmt.Errorf("渲染账号设置页失败: %w", err)
		}
		if err := writeReleaseFile(releaseDir, "account/settings/index.html", buf.Bytes()); err != nil {
			return "", 0, err
		}
		pageCount++
	}

	// 9. 静态 404.html（noindex, nofollow，不写入 Sitemap）。
	{
		meta := domain.PageMeta{
			Title:       "页面未找到 - " + snap.Site.SiteTitle,
			Description: "您访问的页面不存在或已被移动。",
			Robots:      "noindex, nofollow",
			OGType:      "website",
		}
		var buf bytes.Buffer
		if err := e.renderer.RenderNotFound(&buf, domain.NotFoundPageData{
			BasePageData: snap.newBasePageData(meta, nil, nil),
		}); err != nil {
			return "", 0, fmt.Errorf("渲染 404 页失败: %w", err)
		}
		if err := writeReleaseFile(releaseDir, "404.html", buf.Bytes()); err != nil {
			return "", 0, err
		}
		pageCount++
	}

	// 10. 全局机器索引与发现产物：search-index.json / sitemap.xml / rss.xml / atom.xml / robots.txt / llms.txt / {indexnow_key}.txt。
	searchJSON, err := buildSearchIndexJSON(snap.AllPosts)
	if err != nil {
		return "", 0, err
	}
	if err := writeReleaseFile(releaseDir, "search-index.json", searchJSON); err != nil {
		return "", 0, err
	}

	sitemapFiles, err := buildSitemapFiles(snap.Site.SiteURL, sitemapEntries)
	if err != nil {
		return "", 0, err
	}
	for name, data := range sitemapFiles {
		if err := writeReleaseFile(releaseDir, name, data); err != nil {
			return "", 0, err
		}
	}

	rssBytes, err := buildRSSXML(snap.Site, snap.AllPosts, snap.Now)
	if err != nil {
		return "", 0, err
	}
	if err := writeReleaseFile(releaseDir, "rss.xml", rssBytes); err != nil {
		return "", 0, err
	}

	atomBytes, err := buildAtomXML(snap.Site, snap.AllPosts, snap.Now)
	if err != nil {
		return "", 0, err
	}
	if err := writeReleaseFile(releaseDir, "atom.xml", atomBytes); err != nil {
		return "", 0, err
	}

	robotsBytes := buildRobotsTxt(snap.Site, e.cfg.AdminPath)
	if err := writeReleaseFile(releaseDir, "robots.txt", robotsBytes); err != nil {
		return "", 0, err
	}

	llmsBytes := buildLLMsTxt(snap.Site, snap.Categories, snap.AllPosts, snap.PublishedPages)
	if err := writeReleaseFile(releaseDir, "llms.txt", llmsBytes); err != nil {
		return "", 0, err
	}

	if e.cfg.IndexNowKey != "" {
		if err := writeReleaseFile(releaseDir, e.cfg.IndexNowKey+".txt", []byte(e.cfg.IndexNowKey)); err != nil {
			return "", 0, err
		}
	}

	// 写入隐藏的模板版本与构建指纹标记，用于容器升级或关键配置变更后重启自检（静态直出层会拒绝 . 开头隐藏路径）。
	if err := os.WriteFile(filepath.Join(releaseDir, templateVersionFile), []byte(e.renderer.TemplateVersion()), 0o640); err != nil {
		return "", 0, fmt.Errorf("写入模板版本标记失败: %w", err)
	}
	if err := os.WriteFile(filepath.Join(releaseDir, releaseFingerprintFile), []byte(e.computeReleaseFingerprint()), 0o640); err != nil {
		return "", 0, fmt.Errorf("写入构建指纹标记失败: %w", err)
	}

	// 11. 切换软链前强制校验核心关键产物均存在且非空。
	if err := verifyCriticalFiles(releaseDir); err != nil {
		return "", 0, err
	}

	// 12. 原子替换相对路径软链 www/current -> releases/{releaseName}。
	if err := e.atomicSwitchCurrent(releaseName); err != nil {
		return "", 0, err
	}
	cleanupOnErr = false

	// 13. 更新进程内活跃物理目录指针与内存重定向快照，并记录模板版本号。
	e.setActiveReleaseRoot(releaseDir)
	if err := e.ReloadRedirects(ctx); err != nil {
		e.logger.Warn("刷新内存重定向表失败", "err", err)
	}
	_ = e.store.SetSettings(ctx, map[string]string{
		domain.SettingLastTemplateVersion: e.renderer.TemplateVersion(),
	})

	// 14. 延迟异步清理更早的历史 release（保留最近 2 个）。
	e.schedulePruneOldReleases()

	return releaseName, pageCount, nil
}

// buildPatch 执行 L1 单篇微增量 Patch：
// 仅重绘 posts/{slug}.html、posts/{slug}.md、search-index.json、rss.xml、atom.xml、sitemap.xml、llms.txt；
// 若当前活跃 release 不存在或目标文章 HTML/Markdown 或 llms.txt 缺失，则自动升级为 L2 全量构建。
func (e *Engine) buildPatch(ctx context.Context, slug string) (releaseName string, pageCount int, upgradedToFull bool, err error) {
	if err := domain.ValidatePostSlug(slug); err != nil {
		return "", 0, false, fmt.Errorf("非法 Patch 文章 Slug %q: %w", slug, err)
	}
	activeRoot := e.ActiveReleaseRoot()
	if activeRoot == "" {
		name, cnt, err := e.buildFull(ctx)
		return name, cnt, true, err
	}
	postHTMLRel := fmt.Sprintf("posts/%s.html", slug)
	postMDRel := fmt.Sprintf("posts/%s.md", slug)
	for _, reqRel := range []string{postHTMLRel, postMDRel, "llms.txt"} {
		if _, statErr := os.Stat(filepath.Join(activeRoot, filepath.FromSlash(reqRel))); statErr != nil {
			name, cnt, err := e.buildFull(ctx)
			return name, cnt, true, err
		}
	}

	snap, err := e.loadSiteSnapshot(ctx)
	if err != nil {
		return "", 0, false, err
	}

	var targetPost *domain.Post
	for i := range snap.AllPosts {
		if snap.AllPosts[i].Slug == slug {
			p := snap.AllPosts[i]
			targetPost = &p
			break
		}
	}
	if targetPost == nil {
		// 文章已非发布态或改名，安全升级为 L2 全量构建。
		name, cnt, err := e.buildFull(ctx)
		return name, cnt, true, err
	}

	prevMap, nextMap := computeAdjacentPosts(snap.PostsByPubTime)
	related := computeRelatedPosts(*targetPost, snap.AllPosts, 4)
	postBytes, _, err := e.renderPostHTML(snap, *targetPost, prevMap[targetPost.ID], nextMap[targetPost.ID], related)
	if err != nil {
		return "", 0, false, fmt.Errorf("Patch 渲染文章 %q 失败: %w", slug, err)
	}

	// 1. 严格按三元组防竞态协议原地更新文章 HTML 与纯 Markdown 镜像。
	if err := writePatchFile(e.cfg.WWWTmpDir(), activeRoot, postHTMLRel, postBytes); err != nil {
		return "", 0, false, err
	}
	postMDBytes := buildPostMarkdown(snap.Site, *targetPost)
	if err := writePatchFile(e.cfg.WWWTmpDir(), activeRoot, postMDRel, postMDBytes); err != nil {
		return "", 0, false, err
	}

	// 2. 更新固定路径 /search-index.json。
	searchJSON, err := buildSearchIndexJSON(snap.AllPosts)
	if err != nil {
		return "", 0, false, err
	}
	if err := writePatchFile(e.cfg.WWWTmpDir(), activeRoot, "search-index.json", searchJSON); err != nil {
		return "", 0, false, err
	}

	// 3. 更新 /rss.xml 与 /atom.xml。
	rssBytes, err := buildRSSXML(snap.Site, snap.AllPosts, snap.Now)
	if err != nil {
		return "", 0, false, err
	}
	if err := writePatchFile(e.cfg.WWWTmpDir(), activeRoot, "rss.xml", rssBytes); err != nil {
		return "", 0, false, err
	}
	atomBytes, err := buildAtomXML(snap.Site, snap.AllPosts, snap.Now)
	if err != nil {
		return "", 0, false, err
	}
	if err := writePatchFile(e.cfg.WWWTmpDir(), activeRoot, "atom.xml", atomBytes); err != nil {
		return "", 0, false, err
	}

	// 4. 更新 /sitemap.xml（刷新该文章及相关列表的 <lastmod>）。
	sitemapEntries := collectSitemapEntries(snap)
	sitemapFiles, err := buildSitemapFiles(snap.Site.SiteURL, sitemapEntries)
	if err != nil {
		return "", 0, false, err
	}
	for name, data := range sitemapFiles {
		if err := writePatchFile(e.cfg.WWWTmpDir(), activeRoot, name, data); err != nil {
			return "", 0, false, err
		}
	}

	// 5. 更新 /llms.txt。
	llmsBytes := buildLLMsTxt(snap.Site, snap.Categories, snap.AllPosts, snap.PublishedPages)
	if err := writePatchFile(e.cfg.WWWTmpDir(), activeRoot, "llms.txt", llmsBytes); err != nil {
		return "", 0, false, err
	}

	return filepath.Base(activeRoot), 1, false, nil
}

// renderPostHTML 组装单篇文章的 PostPageData 并完成 HTML 渲染。
func (e *Engine) renderPostHTML(snap *siteSnapshot, post domain.Post, prev, next *domain.Post, related []domain.Post) ([]byte, string, error) {
	title := post.Title
	if strings.TrimSpace(post.SEOTitle) != "" {
		title = strings.TrimSpace(post.SEOTitle)
	}
	canonical := joinSiteURL(snap.Site.SiteURL, post.URLPath())
	pubTime := postDisplayTime(post)
	modTime := post.ContentUpdatedAt
	if modTime.IsZero() {
		modTime = pubTime
	}

	tagNames := make([]string, 0, len(post.Tags))
	for _, t := range post.Tags {
		tagNames = append(tagNames, t.Name)
	}
	var section string
	crumbs := []domain.BreadcrumbItem{{Name: "首页", URL: "/"}}
	if post.Category != nil {
		section = post.Category.Name
		if post.Category.Parent != nil {
			crumbs = append(crumbs, domain.BreadcrumbItem{
				Name: post.Category.Parent.Name,
				URL:  post.Category.Parent.URLPath(),
			})
		}
		crumbs = append(crumbs, domain.BreadcrumbItem{
			Name: post.Category.Name,
			URL:  post.Category.URLPath(),
		})
	}
	crumbs = append(crumbs, domain.BreadcrumbItem{
		Name: post.Title,
		URL:  post.URLPath(),
	})

	meta := domain.PageMeta{
		Title:          title + " - " + snap.Site.SiteTitle,
		Description:    post.EffectiveSEODescription(),
		Canonical:      canonical,
		MarkdownURL:    joinSiteURL(snap.Site.SiteURL, post.MarkdownURLPath()),
		Robots:         "index, follow",
		OGType:         "article",
		PublishedTime:  &pubTime,
		ModifiedTime:   &modTime,
		ArticleSection: section,
		ArticleTags:    tagNames,
	}
	if cover := post.PrimaryCover(); cover != nil {
		meta.OGImage = toAbsoluteAssetURL(snap.Site.SiteURL, cover.URL)
		meta.OGImageWidth = cover.Width
		meta.OGImageHeight = cover.Height
		meta.OGImageAlt = cover.Alt
		if meta.OGImageAlt == "" {
			meta.OGImageAlt = post.Title
		}
	} else {
		applyDefaultOGImage(&meta, snap.Site)
	}

	base := snap.newBasePageData(meta, crumbs, post.TOC)
	base.IsPostPage = true
	base.HeaderPostTitle = post.Title

	var buf bytes.Buffer
	err := e.renderer.RenderPost(&buf, domain.PostPageData{
		BasePageData: base,
		Post:         post,
		PrevPost:     prev,
		NextPost:     next,
		RelatedPosts: related,
	})
	if err != nil {
		return nil, "", err
	}
	return buf.Bytes(), canonical, nil
}

// collectSitemapEntries 根据站点快照生成与 L2 完全一致的 index 态 Sitemap URL 集合。
func collectSitemapEntries(snap *siteSnapshot) []sitemapEntry {
	latestAll := latestPostModTime(snap.AllPosts)
	var entries []sitemapEntry

	// 首页第 1 页
	entries = append(entries, sitemapEntry{
		Loc:     joinSiteURL(snap.Site.SiteURL, "/"),
		LastMod: latestAll,
	})
	// 全部已发布文章
	for _, p := range snap.AllPosts {
		entries = append(entries, sitemapEntry{
			Loc:     joinSiteURL(snap.Site.SiteURL, p.URLPath()),
			LastMod: p.ContentUpdatedAt,
		})
	}
	// 有已发布文章的分类第 1 页（包含父分类聚合子分类文章）
	postsByCat := groupPostsByCategory(snap.AllPosts, snap.Categories)
	for _, cat := range snap.Categories {
		if list := postsByCat[cat.ID]; len(list) > 0 {
			entries = append(entries, sitemapEntry{
				Loc:     joinSiteURL(snap.Site.SiteURL, cat.URLPath()),
				LastMod: latestPostModTime(list),
			})
		}
	}
	// 达到阈值的标签第 1 页
	postsByTag := groupPostsByTag(snap.AllPosts)
	for _, tag := range snap.Tags {
		if list := postsByTag[tag.ID]; len(list) >= snap.Site.TagIndexMinPosts {
			entries = append(entries, sitemapEntry{
				Loc:     joinSiteURL(snap.Site.SiteURL, tag.URLPath()),
				LastMod: latestPostModTime(list),
			})
		}
	}
	// 归档页
	entries = append(entries, sitemapEntry{
		Loc:     joinSiteURL(snap.Site.SiteURL, "/archives/"),
		LastMod: latestAll,
	})
	// 已发布独立页
	for _, pg := range snap.PublishedPages {
		entries = append(entries, sitemapEntry{
			Loc:     joinSiteURL(snap.Site.SiteURL, pg.URLPath()),
			LastMod: pg.ContentUpdatedAt,
		})
	}
	return entries
}

// atomicSwitchCurrent 在 .tmp 创建指向相对路径 releases/{releaseName} 的软链并原子替换 www/current。
func (e *Engine) atomicSwitchCurrent(releaseName string) error {
	if err := os.MkdirAll(e.cfg.WWWTmpDir(), 0o750); err != nil {
		return err
	}
	tmpLink := filepath.Join(e.cfg.WWWTmpDir(), "current-"+randomHex(6))
	relTarget := filepath.Join("releases", releaseName)
	if err := os.Symlink(relTarget, tmpLink); err != nil {
		return fmt.Errorf("创建临时相对软链失败: %w", err)
	}
	if err := os.Rename(tmpLink, e.cfg.CurrentLinkPath()); err != nil {
		_ = os.Remove(tmpLink)
		return fmt.Errorf("原子替换 www/current 软链失败: %w", err)
	}
	return nil
}

// verifyCriticalFiles 在切换软链前校验核心静态产物均存在且非空，防止坏构建污染线上。
func verifyCriticalFiles(releaseDir string) error {
	critical := []string{"index.html", "sitemap.xml", "rss.xml", "atom.xml", "robots.txt", "search-index.json", "llms.txt", "404.html"}
	for _, rel := range critical {
		info, err := os.Stat(filepath.Join(releaseDir, rel))
		if err != nil {
			return fmt.Errorf("关键静态产物缺失 %s: %w", rel, err)
		}
		if info.IsDir() || info.Size() == 0 {
			return fmt.Errorf("关键静态产物为空或非法: %s", rel)
		}
	}
	return nil
}

type pagedPosts struct {
	Posts      []domain.Post
	Pagination domain.Pagination
}

func paginatePosts(posts []domain.Post, pageSize int, basePath string) []pagedPosts {
	if pageSize <= 0 {
		pageSize = 10
	}
	total := len(posts)
	if total == 0 {
		return []pagedPosts{{
			Posts: []domain.Post{},
			Pagination: domain.Pagination{
				CurrentPage: 1,
				TotalPages:  1,
				TotalItems:  0,
				BasePath:    basePath,
			},
		}}
	}

	totalPages := (total + pageSize - 1) / pageSize
	out := make([]pagedPosts, 0, totalPages)
	for p := 1; p <= totalPages; p++ {
		start := (p - 1) * pageSize
		end := start + pageSize
		if end > total {
			end = total
		}
		pg := domain.Pagination{
			CurrentPage: p,
			TotalPages:  totalPages,
			TotalItems:  total,
			BasePath:    basePath,
		}
		if p > 1 {
			pg.PrevURL = pg.PageURL(p - 1)
		}
		if p < totalPages {
			pg.NextURL = pg.PageURL(p + 1)
		}
		out = append(out, pagedPosts{
			Posts:      posts[start:end],
			Pagination: pg,
		})
	}
	return out
}

func computeAdjacentPosts(postsByPubDesc []domain.Post) (prevMap, nextMap map[int64]*domain.Post) {
	prevMap = make(map[int64]*domain.Post, len(postsByPubDesc))
	nextMap = make(map[int64]*domain.Post, len(postsByPubDesc))
	// postsByPubDesc 按发布时间降序：索引 i-1 为更新一篇（next），索引 i+1 为更早一篇（prev）。
	for i := range postsByPubDesc {
		id := postsByPubDesc[i].ID
		if i > 0 {
			n := postsByPubDesc[i-1]
			nextMap[id] = &n
		}
		if i+1 < len(postsByPubDesc) {
			p := postsByPubDesc[i+1]
			prevMap[id] = &p
		}
	}
	return prevMap, nextMap
}

func rootCategoryID(p domain.Post) (int64, bool) {
	if p.Category != nil {
		if p.Category.ParentID != nil && *p.Category.ParentID > 0 {
			return *p.Category.ParentID, true
		}
		if p.Category.Parent != nil && p.Category.Parent.ID > 0 {
			return p.Category.Parent.ID, true
		}
		if p.Category.ID > 0 {
			return p.Category.ID, true
		}
	}
	if p.CategoryID != nil && *p.CategoryID > 0 {
		return *p.CategoryID, true
	}
	return 0, false
}

func computeRelatedPosts(target domain.Post, all []domain.Post, limit int) []domain.Post {
	if limit <= 0 || len(all) <= 1 {
		return nil
	}
	targetTags := make(map[int64]struct{}, len(target.Tags))
	for _, t := range target.Tags {
		targetTags[t.ID] = struct{}{}
	}
	targetRootID, hasTargetRoot := rootCategoryID(target)

	type scoredPost struct {
		post  domain.Post
		score int
	}
	var scored []scoredPost
	for _, cand := range all {
		if cand.ID == target.ID {
			continue
		}
		score := 0
		for _, t := range cand.Tags {
			if _, ok := targetTags[t.ID]; ok {
				score += 3
			}
		}
		if target.CategoryID != nil && cand.CategoryID != nil && *target.CategoryID == *cand.CategoryID {
			score += 2
		} else if hasTargetRoot {
			if candRootID, ok := rootCategoryID(cand); ok && candRootID == targetRootID {
				score++
			}
		}
		if score > 0 {
			scored = append(scored, scoredPost{post: cand, score: score})
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		ti := postDisplayTime(scored[i].post)
		tj := postDisplayTime(scored[j].post)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return scored[i].post.ID > scored[j].post.ID
	})
	if len(scored) > limit {
		scored = scored[:limit]
	}
	out := make([]domain.Post, len(scored))
	for i := range scored {
		out[i] = scored[i].post
	}
	return out
}

func groupPostsByCategory(posts []domain.Post, categories []domain.Category) map[int64][]domain.Post {
	parentByID := make(map[int64]int64, len(categories))
	for _, c := range categories {
		if c.ParentID != nil && *c.ParentID > 0 {
			parentByID[c.ID] = *c.ParentID
		}
	}
	out := make(map[int64][]domain.Post)
	for _, p := range posts {
		if p.CategoryID == nil || *p.CategoryID <= 0 {
			continue
		}
		cid := *p.CategoryID
		out[cid] = append(out[cid], p)
		if pid, ok := parentByID[cid]; ok && pid > 0 && pid != cid {
			out[pid] = append(out[pid], p)
		}
	}
	return out
}

func groupPostsByTag(posts []domain.Post) map[int64][]domain.Post {
	out := make(map[int64][]domain.Post)
	for _, p := range posts {
		for _, t := range p.Tags {
			out[t.ID] = append(out[t.ID], p)
		}
	}
	return out
}

func buildArchiveGroups(postsByPubDesc []domain.Post) []domain.ArchiveGroup {
	var groups []domain.ArchiveGroup
	for _, p := range postsByPubDesc {
		t := postDisplayTime(p).In(time.Local)
		y, m := t.Year(), int(t.Month())
		if len(groups) == 0 || groups[len(groups)-1].Year != y || groups[len(groups)-1].Month != m {
			groups = append(groups, domain.ArchiveGroup{
				Year:  y,
				Month: m,
				Posts: []domain.Post{p},
			})
		} else {
			groups[len(groups)-1].Posts = append(groups[len(groups)-1].Posts, p)
		}
	}
	return groups
}

func latestPostModTime(posts []domain.Post) time.Time {
	var latest time.Time
	for _, p := range posts {
		if p.ContentUpdatedAt.After(latest) {
			latest = p.ContentUpdatedAt
		}
	}
	return latest
}

func applyDefaultOGImage(meta *domain.PageMeta, site domain.SiteConfig) {
	if site.OGDefaultImage == "" {
		return
	}
	meta.OGImage = toAbsoluteAssetURL(site.SiteURL, site.OGDefaultImage)
	meta.OGImageWidth = 1200
	meta.OGImageHeight = 630
	meta.OGImageAlt = site.SiteTitle
}

func toAbsoluteAssetURL(siteURL, raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		return ""
	}
	if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		return u
	}
	return joinSiteURL(siteURL, u)
}

// CanUsePatchBuild 校验更新前后的文章快照是否满足 L1 单篇微增量 Patch 条件：
// 必须均为已发布状态，且仅修改正文/SEO 字段，同时生效摘要（含自动提取首段）与全部列表/分类/标签元数据完全未变。
func CanUsePatchBuild(oldPost, newPost *domain.Post) bool {
	if oldPost == nil || newPost == nil {
		return false
	}
	if oldPost.Status != domain.StatusPublished || newPost.Status != domain.StatusPublished {
		return false
	}
	if oldPost.Slug != newPost.Slug || oldPost.Title != newPost.Title {
		return false
	}
	if oldPost.CardMode != newPost.CardMode {
		return false
	}
	if oldPost.IsPinned != newPost.IsPinned ||
		oldPost.IsCarousel != newPost.IsCarousel ||
		oldPost.IsFeatured != newPost.IsFeatured {
		return false
	}
	if !equalInt64Ptr(oldPost.CategoryID, newPost.CategoryID) {
		return false
	}
	if !equalTimePtr(oldPost.PublishedAt, newPost.PublishedAt) {
		return false
	}
	if !equalCovers(oldPost.CoverImages, newPost.CoverImages) {
		return false
	}
	if !equalTagIDs(oldPost.Tags, newPost.Tags) {
		return false
	}
	// 关键规则：若 summary 为空且正文首段改动导致生效摘要变化，必须升级为 L2 全量构建以刷新列表卡片摘要。
	if oldPost.EffectiveSummary(140) != newPost.EffectiveSummary(140) ||
		oldPost.EffectiveSummary(100) != newPost.EffectiveSummary(100) {
		return false
	}
	return true
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func equalTimePtr(a, b *time.Time) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Equal(*b)
}

func equalCovers(a, b []domain.CoverImage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !equalInt64Ptr(a[i].MediaID, b[i].MediaID) ||
			a[i].URL != b[i].URL ||
			a[i].Width != b[i].Width ||
			a[i].Height != b[i].Height ||
			a[i].Alt != b[i].Alt {
			return false
		}
	}
	return true
}

func equalTagIDs(a, b []domain.Tag) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[int64]struct{}, len(a))
	for _, t := range a {
		set[t.ID] = struct{}{}
	}
	for _, t := range b {
		if _, ok := set[t.ID]; !ok {
			return false
		}
	}
	return true
}

// allocateReleaseDir 原子创建全新不可碰撞的 release 目录（使用 os.Mkdir 防跨进程同秒重启覆写或误删线上版本）。
func (e *Engine) allocateReleaseDir(ts time.Time) (string, string, error) {
	tsPart := ts.Format("20060102150405")
	for attempt := 0; attempt < 32; attempt++ {
		seq := e.buildSeq.Add(1)
		name := fmt.Sprintf("build-%s-%03d-%s", tsPart, seq, randomHex(4))
		dir := filepath.Join(e.cfg.ReleasesDir(), name)
		err := os.Mkdir(dir, 0o750)
		if err == nil {
			return name, dir, nil
		}
		if os.IsExist(err) {
			continue
		}
		return "", "", fmt.Errorf("创建新 release 目录失败: %w", err)
	}
	return "", "", fmt.Errorf("连续重试后仍无法分配唯一 release 目录")
}

func parseBuildSeqFromName(name string) (string, uint64) {
	if !strings.HasPrefix(name, "build-") {
		return "", 0
	}
	parts := strings.Split(strings.TrimPrefix(name, "build-"), "-")
	if len(parts) == 0 {
		return "", 0
	}
	ts := parts[0]
	var seq uint64
	if len(parts) >= 2 {
		seq, _ = strconv.ParseUint(parts[1], 10, 64)
	}
	return ts, seq
}
