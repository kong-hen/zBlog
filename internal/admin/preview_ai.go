package admin

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"zblog/internal/domain"
)

// handlePreviewPost 复用 Joe 主题渲染器在内存中实时渲染文章草稿或已发布文章，不写入 /data/www/。
func (h *Handler) handlePreviewPost(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	post, err := h.store.GetPostByID(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	base, err := h.buildPreviewBaseData(r.Context(), post.TOC)
	if err != nil {
		h.logger.Error("构造文章预览上下文失败", "post_id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "构造预览页面失败")
		return
	}

	title := strings.TrimSpace(post.SEOTitle)
	if title == "" {
		title = post.Title
	}
	base.IsPostPage = true
	base.HeaderPostTitle = post.Title
	base.Meta = domain.PageMeta{
		Title:         title + " - " + base.Site.SiteTitle,
		Description:   post.EffectiveSEODescription(),
		Canonical:     "",
		Robots:        "noindex, nofollow",
		OGType:        "article",
		PublishedTime: post.PublishedAt,
		ModifiedTime:  &post.ContentUpdatedAt,
	}
	if cover := post.PrimaryCover(); cover != nil {
		base.Meta.OGImage = cover.URL
		base.Meta.OGImageWidth = cover.Width
		base.Meta.OGImageHeight = cover.Height
		base.Meta.OGImageAlt = cover.Alt
	} else {
		base.Meta.OGImage = base.Site.OGDefaultImage
	}

	crumbs := []domain.BreadcrumbItem{{Name: "首页", URL: "/"}}
	if post.Category != nil {
		base.Meta.ArticleSection = post.Category.Name
		if post.Category.Parent != nil {
			crumbs = append(crumbs, domain.BreadcrumbItem{Name: post.Category.Parent.Name, URL: post.Category.Parent.URLPath()})
		}
		crumbs = append(crumbs, domain.BreadcrumbItem{Name: post.Category.Name, URL: post.Category.URLPath()})
	}
	for _, t := range post.Tags {
		base.Meta.ArticleTags = append(base.Meta.ArticleTags, t.Name)
	}
	crumbs = append(crumbs, domain.BreadcrumbItem{Name: post.Title, URL: post.URLPath()})
	base.Breadcrumbs = crumbs

	prevPost, nextPost, _ := h.store.GetAdjacentPosts(r.Context(), post.ID)
	related, _ := h.store.ListRelatedPosts(r.Context(), post.ID, 4)

	var buf bytes.Buffer
	err = h.renderer.RenderPost(&buf, domain.PostPageData{
		BasePageData: base,
		Post:         *post,
		PrevPost:     prevPost,
		NextPost:     nextPost,
		RelatedPosts: related,
	})
	if err != nil {
		h.logger.Error("渲染文章预览模板失败", "post_id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "渲染文章预览失败")
		return
	}

	writePreviewHTML(w, buf.Bytes(), base.CSPNonce)
}

// handlePreviewPage 复用 Joe 主题渲染器实时渲染独立页（兼容普通 page 与友链 links 模板），不落盘。
func (h *Handler) handlePreviewPage(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	page, err := h.store.GetPageByID(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	base, err := h.buildPreviewBaseData(r.Context(), page.TOC)
	if err != nil {
		h.logger.Error("构造独立页预览上下文失败", "page_id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "构造预览页面失败")
		return
	}

	title := strings.TrimSpace(page.SEOTitle)
	if title == "" {
		title = page.Title
	}
	desc := strings.TrimSpace(page.SEODescription)
	if desc == "" {
		desc = domain.EffectiveSummary("", page.ContentHTML, 150)
	}
	base.Meta = domain.PageMeta{
		Title:        title + " - " + base.Site.SiteTitle,
		Description:  desc,
		Robots:       "noindex, nofollow",
		OGType:       "website",
		OGImage:      base.Site.OGDefaultImage,
		ModifiedTime: &page.ContentUpdatedAt,
	}
	base.Breadcrumbs = []domain.BreadcrumbItem{
		{Name: "首页", URL: "/"},
		{Name: page.Title, URL: page.URLPath()},
	}

	var buf bytes.Buffer
	if page.Template == domain.PageTemplateLinks {
		links, err := h.store.ListLinks(r.Context(), true)
		if err != nil {
			h.logger.Error("读取友链列表用于预览失败", "err", err)
			writeError(w, http.StatusInternalServerError, "读取友链数据失败")
			return
		}
		err = h.renderer.RenderLinks(&buf, domain.LinksPageData{
			BasePageData: base,
			Page:         *page,
			Links:        links,
		})
		if err != nil {
			h.logger.Error("渲染友链预览模板失败", "page_id", id, "err", err)
			writeError(w, http.StatusInternalServerError, "渲染独立页预览失败")
			return
		}
	} else {
		err = h.renderer.RenderPage(&buf, domain.StaticPageData{
			BasePageData: base,
			Page:         *page,
		})
		if err != nil {
			h.logger.Error("渲染独立页预览模板失败", "page_id", id, "err", err)
			writeError(w, http.StatusInternalServerError, "渲染独立页预览失败")
			return
		}
	}

	writePreviewHTML(w, buf.Bytes(), base.CSPNonce)
}

func (h *Handler) buildPreviewBaseData(ctx context.Context, toc []domain.TOCItem) (domain.BasePageData, error) {
	kv, err := h.store.GetSettings(ctx)
	if err != nil {
		return domain.BasePageData{}, err
	}
	siteCfg := domain.ParseSiteConfig(kv, h.cfg.SiteURL)
	// 草稿预览与管理后台 Cookie 共享同一 Origin 与 Path 前缀，严禁输出自定义 Head 原始 HTML/脚本。
	siteCfg.CustomHeadHTML = ""

	pages, err := h.store.ListPages(ctx, true)
	if err != nil {
		return domain.BasePageData{}, err
	}
	var navPages []domain.Page
	for _, p := range pages {
		if p.ShowInNav {
			navPages = append(navPages, p)
		}
	}

	cats, err := h.store.ListCategories(ctx)
	if err != nil {
		return domain.BasePageData{}, err
	}
	hotPosts, _ := h.store.ListHotPosts(ctx, 5)
	topTags, _ := h.store.ListTopTags(ctx, 30)
	dashStats, _ := h.store.GetDashboardStats(ctx)
	totalPosts := 0
	if dashStats != nil {
		totalPosts = dashStats.PublishedPosts
	}

	return domain.BasePageData{
		Site:   siteCfg,
		Assets: h.renderer.AssetManifest(),
		Nav: domain.NavData{
			Pages:      navPages,
			Categories: cats,
		},
		Sidebar: domain.SidebarData{
			Site:            siteCfg,
			TotalPosts:      totalPosts,
			TotalCategories: len(cats),
			HotPosts:        hotPosts,
			Tags:            topTags,
			TOC:             toc,
		},
		DraftPreview: true,
		CSPNonce:     generateCSPNonce(),
		NowYear:      h.nowFn().Year(),
	}, nil
}

func writePreviewHTML(w http.ResponseWriter, body []byte, nonce string) {
	csp := fmt.Sprintf(
		"default-src 'self'; script-src 'self' 'nonce-%s'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https: http:; font-src 'self' data:; media-src 'self' https: http:; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'",
		nonce,
	)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

type aiSEOSuggestRequest struct {
	Title     string `json:"title"`
	ContentMD string `json:"content_md"`
}

// handleAISuggestSEO 执行编辑期按需触发的 AI SEO 建议生成（独立 10 次/分限流 + 20s 级联超时）。
func (h *Handler) handleAISuggestSEO(w http.ResponseWriter, r *http.Request) {
	user := currentAdminUser(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "未登录")
		return
	}
	rateKey := fmt.Sprintf("ai:%d", user.ID)
	if allowed, retryAfter := h.aiLimiter.Allow(rateKey); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
		writeError(w, http.StatusTooManyRequests, "AI SEO 生成过于频繁（每分钟最多 10 次），请稍后再试")
		return
	}

	if h.ai == nil {
		writeDomainError(w, domain.ErrAINotConfigured)
		return
	}

	var req aiSEOSuggestRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	req.ContentMD = strings.TrimSpace(req.ContentMD)
	if req.Title == "" && req.ContentMD == "" {
		writeFieldError(w, http.StatusBadRequest, "title", "请至少填写文章标题或部分正文内容")
		return
	}

	aiCfg, ok := h.resolveEffectiveAIConfig(r.Context())
	if !ok {
		writeDomainError(w, domain.ErrAINotConfigured)
		return
	}

	topTags, err := h.store.ListTopTags(r.Context(), 100)
	if err != nil {
		h.logger.Warn("查询已有标签列表失败，降级为空标签上下文", "err", err)
	}
	existingTagNames := make([]string, 0, len(topTags))
	for _, t := range topTags {
		if name := strings.TrimSpace(t.Name); name != "" {
			existingTagNames = append(existingTagNames, name)
		}
	}

	// 基于请求 Context 派生 20s 硬超时，前端 AbortController 取消时立即级联中断上游请求。
	aiCtx, cancel := context.WithTimeout(r.Context(), defaultAIRequestTimeout)
	defer cancel()

	sug, err := h.ai.SuggestSEO(aiCtx, aiCfg, domain.SEOInput{
		Title:        req.Title,
		ContentMD:    req.ContentMD,
		ExistingTags: existingTagNames,
	})
	if err != nil {
		if r.Context().Err() != nil {
			writeError(w, 499, "请求已取消")
			return
		}
		h.logger.Warn("AI SEO 建议生成失败", "err", err)
		writeError(w, http.StatusBadGateway, "AI SEO 生成失败："+err.Error())
		return
	}
	if sug == nil {
		sug = &domain.SEOSuggestion{}
	}
	// 二次安全校验 slug，过滤非法或命中系统保留字的建议。
	sug.Slug = strings.TrimSpace(sug.Slug)
	if sug.Slug != "" {
		if domain.ValidateSlug(sug.Slug) != nil || domain.IsReservedPageSlug(sug.Slug, h.cfg.AdminPath, h.cfg.IndexNowKey) {
			sug.Slug = ""
		}
	}
	if sug.Tags == nil {
		sug.Tags = []string{}
	}

	writeJSON(w, http.StatusOK, sug)
}
