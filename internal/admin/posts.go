package admin

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"zblog/internal/domain"
	"zblog/internal/ssg"
)

type postSaveRequest struct {
	Title          string              `json:"title"`
	Slug           string              `json:"slug"`
	ContentMD      string              `json:"content_md"`
	Summary        string              `json:"summary"`
	CardMode       domain.CardMode     `json:"card_mode"`
	CoverImages    []domain.CoverImage `json:"cover_images"`
	CategoryID     *int64              `json:"category_id"`
	TagIDs         []int64             `json:"tag_ids"`
	Tags           []string            `json:"tags"`
	Status         domain.PostStatus   `json:"status"`
	IsPinned       bool                `json:"is_pinned"`
	IsCarousel     bool                `json:"is_carousel"`
	IsFeatured     bool                `json:"is_featured"`
	SEOTitle       string              `json:"seo_title"`
	SEODescription string              `json:"seo_description"`
	PublishedAt    *string             `json:"published_at,omitempty"`
}

func (h *Handler) handleListPosts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := domain.PostFilter{
		Search:       strings.TrimSpace(q.Get("q")),
		CategorySlug: strings.TrimSpace(q.Get("category_slug")),
		TagSlug:      strings.TrimSpace(q.Get("tag_slug")),
		PinnedFirst:  true,
		Page:         parseIntQuery(r, "page", 1, 1, 100000),
		PageSize:     parseIntQuery(r, "page_size", 15, 1, 100),
	}

	if st := strings.TrimSpace(q.Get("status")); st != "" {
		ps := domain.PostStatus(st)
		if !ps.IsValid() {
			writeFieldError(w, http.StatusBadRequest, "status", "非法的文章状态筛选参数")
			return
		}
		filter.Status = ps
	}
	if rawCat := strings.TrimSpace(q.Get("category_id")); rawCat != "" {
		cid, err := strconv.ParseInt(rawCat, 10, 64)
		if err != nil || cid <= 0 {
			writeFieldError(w, http.StatusBadRequest, "category_id", "非法的分类 ID")
			return
		}
		filter.CategoryID = &cid
	}
	if rawTag := strings.TrimSpace(q.Get("tag_id")); rawTag != "" {
		tid, err := strconv.ParseInt(rawTag, 10, 64)
		if err != nil || tid <= 0 {
			writeFieldError(w, http.StatusBadRequest, "tag_id", "非法的标签 ID")
			return
		}
		filter.TagID = &tid
	}

	res, err := h.store.ListPosts(r.Context(), filter)
	if err != nil {
		h.logger.Error("查询文章列表失败", "err", err)
		writeError(w, http.StatusInternalServerError, "查询文章列表失败")
		return
	}
	if res.Items == nil {
		res.Items = []domain.Post{}
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleGetPost(w http.ResponseWriter, r *http.Request) {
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
	writeJSON(w, http.StatusOK, post)
}

func (h *Handler) handleCreatePost(w http.ResponseWriter, r *http.Request) {
	var req postSaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}

	post, tagIDs, err := h.buildPostFromRequest(r.Context(), 0, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	if err := h.store.CreatePost(r.Context(), post, tagIDs); err != nil {
		writeDomainError(w, err)
		return
	}

	resp := map[string]any{
		"post": post,
	}
	if post.Status == domain.StatusPublished {
		// 若新发布文章清除了同路径历史重定向，同步刷新内存重定向快照。
		if err := h.ssg.ReloadRedirects(r.Context()); err != nil {
			h.logger.Warn("刷新内存重定向快照失败", "err", err)
		}
		resp["build"] = h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
			Kind:        domain.BuildKindFull,
			PostSlug:    post.Slug,
			ChangedURLs: []string{post.URLPath()},
			Reason:      "发布新文章: " + post.Slug,
			RequestedAt: h.nowFn().UTC(),
		})
		h.notifyPostPublished(r.Context(), post)
	} else {
		resp["build"] = buildFeedback{
			Triggered: false,
			Synced:    true,
			Message:   "草稿已保存（未触发前台静态化）",
		}
	}

	writeJSON(w, http.StatusCreated, resp)
}

func (h *Handler) handleUpdatePost(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	var req postSaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}

	post, tagIDs, err := h.buildPostFromRequest(r.Context(), id, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	oldPost, err := h.store.UpdatePost(r.Context(), post, tagIDs)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	redirectCreated := oldPost.Status == domain.StatusPublished && post.Status == domain.StatusPublished && oldPost.Slug != post.Slug
	redirectCleared := oldPost.Status == domain.StatusPublished && post.Status == domain.StatusDraft
	if redirectCreated || redirectCleared || (oldPost.Status == domain.StatusDraft && post.Status == domain.StatusPublished) {
		if err := h.ssg.ReloadRedirects(r.Context()); err != nil {
			h.logger.Warn("刷新内存重定向快照失败", "err", err)
		}
	}

	resp := map[string]any{
		"post":             post,
		"redirect_created": redirectCreated,
	}

	if ev := planPostUpdateBuild(oldPost, post, h.nowFn().UTC()); ev != nil {
		resp["build"] = h.triggerBuildWithFeedback(r.Context(), *ev)
	} else {
		resp["build"] = buildFeedback{
			Triggered: false,
			Synced:    true,
			Message:   "草稿已保存（未触发前台静态化）",
		}
	}

	if oldPost.Status == domain.StatusDraft && post.Status == domain.StatusPublished {
		h.notifyPostPublished(r.Context(), post)
	}

	writeJSON(w, http.StatusOK, resp)
}

type postFlagsRequest struct {
	IsPinned   *bool `json:"is_pinned"`
	IsCarousel *bool `json:"is_carousel"`
	IsFeatured *bool `json:"is_featured"`
}

func (h *Handler) handleUpdatePostFlags(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	var req postFlagsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	if req.IsPinned == nil && req.IsCarousel == nil && req.IsFeatured == nil {
		writeDomainError(w, domain.NewValidationError("flags", "请至少指定一个推荐位标志字段"))
		return
	}

	oldPost, updated, err := h.store.UpdatePostFlags(r.Context(), id, req.IsPinned, req.IsCarousel, req.IsFeatured)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	resp := map[string]any{
		"post": updated,
	}
	if ev := planPostUpdateBuild(oldPost, updated, h.nowFn().UTC()); ev != nil {
		resp["build"] = h.triggerBuildWithFeedback(r.Context(), *ev)
	} else {
		msg := "草稿推荐位状态已保存（未触发前台静态化）"
		if updated.Status == domain.StatusPublished {
			msg = "推荐位状态无变化"
		}
		resp["build"] = buildFeedback{
			Triggered: false,
			Synced:    true,
			Message:   msg,
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) notifyPostPublished(ctx context.Context, post *domain.Post) {
	if h.notifier == nil || post == nil || post.Status != domain.StatusPublished {
		return
	}
	authorName := ""
	if kv, err := h.store.GetSettings(ctx); err == nil {
		authorName = domain.ParseSiteConfig(kv, h.cfg.SiteURL).AuthorName
	}
	fullURL := strings.TrimRight(strings.TrimSpace(h.cfg.SiteURL), "/") + post.URLPath()
	h.notifier.NotifyAsync(domain.NotifyEventPayload{
		Event:   domain.NotifyEventPostPublished,
		Title:   post.Title,
		Summary: domain.EffectiveSummary(post.Summary, post.ContentHTML, 120),
		URL:     fullURL,
		Author:  authorName,
		Meta: map[string]string{
			"slug": post.Slug,
		},
		OccurredAt: h.nowFn().UTC(),
	})
}

func (h *Handler) handleDeletePost(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	oldPost, err := h.store.DeletePost(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	resp := map[string]any{
		"deleted": true,
	}
	if err := h.ssg.ReloadRedirects(r.Context()); err != nil {
		h.logger.Warn("删除文章后刷新重定向快照失败", "err", err)
	}
	if oldPost.Status == domain.StatusPublished {
		resp["build"] = h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
			Kind:        domain.BuildKindFull,
			PostSlug:    oldPost.Slug,
			ChangedURLs: []string{oldPost.URLPath()},
			Reason:      "删除已发布文章: " + oldPost.Slug,
			RequestedAt: h.nowFn().UTC(),
		})
	} else {
		resp["build"] = buildFeedback{
			Triggered: false,
			Synced:    true,
			Message:   "草稿已删除",
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

type markdownPreviewRequest struct {
	ContentMD string `json:"content_md"`
}

func (h *Handler) handleMarkdownPreview(w http.ResponseWriter, r *http.Request) {
	var req markdownPreviewRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	rendered, err := h.markdown.Render(r.Context(), req.ContentMD)
	if err != nil {
		h.logger.Error("Markdown 实时预览渲染失败", "err", err)
		writeError(w, http.StatusInternalServerError, "Markdown 渲染失败")
		return
	}
	if rendered.TOC == nil {
		rendered.TOC = []domain.TOCItem{}
	}
	writeJSON(w, http.StatusOK, rendered)
}

// buildPostFromRequest 校验并组装 domain.Post：同步预渲染 Markdown、回填站内封面尺寸并解析关联标签。
func (h *Handler) buildPostFromRequest(ctx context.Context, id int64, req postSaveRequest) (*domain.Post, []int64, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, nil, domain.NewValidationError("title", "文章标题不能为空")
	}
	slug := strings.TrimSpace(req.Slug)
	if err := domain.ValidatePostSlug(slug); err != nil {
		return nil, nil, err
	}

	cardMode := req.CardMode
	if cardMode == "" {
		cardMode = domain.CardModeDefault
	}
	if !cardMode.IsValid() {
		return nil, nil, domain.NewValidationError("card_mode", "卡片展示模式仅支持 default、single、multiple 或 none")
	}

	status := req.Status
	if status == "" {
		status = domain.StatusDraft
	}
	if !status.IsValid() {
		return nil, nil, domain.NewValidationError("status", "发布状态仅支持 draft 或 published")
	}

	var publishedAt *time.Time
	if req.PublishedAt != nil && strings.TrimSpace(*req.PublishedAt) != "" {
		raw := strings.TrimSpace(*req.PublishedAt)
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil, nil, domain.NewValidationError("published_at", "发布时间须为 RFC3339 格式")
		}
		utc := parsed.UTC()
		publishedAt = &utc
	}

	covers, err := h.hydrateCoverImages(ctx, req.CoverImages)
	if err != nil {
		return nil, nil, err
	}

	rendered, err := h.markdown.Render(ctx, req.ContentMD)
	if err != nil {
		return nil, nil, err
	}
	if rendered == nil {
		rendered = &domain.RenderedMarkdown{ReadingTime: 1}
	}
	toc := rendered.TOC
	if toc == nil {
		toc = []domain.TOCItem{}
	}
	readingTime := rendered.ReadingTime
	if readingTime < 1 {
		readingTime = 1
	}

	if id > 0 {
		if _, err := h.store.GetPostByID(ctx, id); err != nil {
			return nil, nil, err
		}
	}
	if existing, err := h.store.GetPostBySlug(ctx, slug); err == nil && existing != nil && existing.ID != id {
		return nil, nil, domain.ErrConflict
	} else if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, nil, err
	}

	tagIDs, err := h.resolveTagIDs(ctx, req.TagIDs, req.Tags)
	if err != nil {
		return nil, nil, err
	}

	var categoryID *int64
	if req.CategoryID != nil && *req.CategoryID > 0 {
		cid := *req.CategoryID
		categoryID = &cid
	}

	post := &domain.Post{
		ID:             id,
		Slug:           slug,
		Title:          title,
		ContentMD:      req.ContentMD,
		ContentHTML:    rendered.HTML,
		TOC:            toc,
		WordCount:      rendered.WordCount,
		ReadingTime:    readingTime,
		Summary:        strings.TrimSpace(req.Summary),
		CardMode:       cardMode,
		CoverImages:    covers,
		CategoryID:     categoryID,
		Status:         status,
		IsPinned:       req.IsPinned,
		IsCarousel:     req.IsCarousel,
		IsFeatured:     req.IsFeatured,
		SEOTitle:       strings.TrimSpace(req.SEOTitle),
		SEODescription: strings.TrimSpace(req.SEODescription),
		PublishedAt:    publishedAt,
	}
	return post, tagIDs, nil
}

// hydrateCoverImages 校验封面图 URL 合法性并回填站内媒体库的 media_id 与真实宽高，最多保留 3 张。
func (h *Handler) hydrateCoverImages(ctx context.Context, raw []domain.CoverImage) ([]domain.CoverImage, error) {
	cleaned := make([]domain.CoverImage, 0, 3)
	var storagePaths []string

	for _, c := range raw {
		u := strings.TrimSpace(c.URL)
		if u == "" {
			continue
		}
		if err := validateAssetURL("cover_images", u); err != nil {
			return nil, err
		}
		c.URL = u
		c.Alt = strings.TrimSpace(c.Alt)
		if strings.HasPrefix(u, "/uploads/") {
			storagePaths = append(storagePaths, strings.TrimPrefix(u, "/uploads/"))
		}
		cleaned = append(cleaned, c)
		if len(cleaned) == 3 {
			break
		}
	}

	var byPath map[string]domain.Media
	if len(storagePaths) > 0 {
		if found, err := h.store.GetMediaByStoragePaths(ctx, storagePaths); err == nil {
			byPath = found
		}
	}

	for i := range cleaned {
		c := &cleaned[i]
		if c.MediaID != nil && *c.MediaID > 0 {
			if m, err := h.store.GetMediaByID(ctx, *c.MediaID); err == nil && m != nil {
				mid := m.ID
				c.MediaID = &mid
				c.URL = m.URL
				c.Width = m.Width
				c.Height = m.Height
				if c.Alt == "" {
					c.Alt = m.AltText
				}
				continue
			}
			c.MediaID = nil
		}
		if strings.HasPrefix(c.URL, "/uploads/") && len(byPath) > 0 {
			rel := strings.TrimPrefix(c.URL, "/uploads/")
			if m, ok := byPath[rel]; ok {
				mid := m.ID
				c.MediaID = &mid
				c.Width = m.Width
				c.Height = m.Height
				if c.Alt == "" {
					c.Alt = m.AltText
				}
				continue
			}
		}
		// 外部手填图片允许 media_id 为 nil、width/height 为 0。
		if c.Width < 0 {
			c.Width = 0
		}
		if c.Height < 0 {
			c.Height = 0
		}
	}
	return cleaned, nil
}

// resolveTagIDs 合并显式传入的 tag_ids 与按名称传入的 tags（优先复用已有标签，不存在则安全创建）。
func (h *Handler) resolveTagIDs(ctx context.Context, explicitIDs []int64, names []string) ([]int64, error) {
	seen := make(map[int64]struct{}, len(explicitIDs)+len(names))
	out := make([]int64, 0, len(explicitIDs)+len(names))
	for _, tid := range explicitIDs {
		if tid <= 0 {
			continue
		}
		if _, ok := seen[tid]; !ok {
			seen[tid] = struct{}{}
			out = append(out, tid)
		}
	}

	if len(names) == 0 {
		return out, nil
	}

	existingByName := make(map[string]domain.Tag)
	if existing, err := h.store.ListTags(ctx); err == nil {
		for _, t := range existing {
			existingByName[strings.ToLower(strings.TrimSpace(t.Name))] = t
		}
	}

	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if t, ok := existingByName[strings.ToLower(name)]; ok {
			if _, dup := seen[t.ID]; !dup {
				seen[t.ID] = struct{}{}
				out = append(out, t.ID)
			}
			continue
		}
		slug := generateDeterministicSlug(name, "tag")
		t, err := h.store.UpsertTagByName(ctx, name, slug)
		if err != nil {
			return nil, err
		}
		existingByName[strings.ToLower(t.Name)] = *t
		if _, dup := seen[t.ID]; !dup {
			seen[t.ID] = struct{}{}
			out = append(out, t.ID)
		}
	}
	return out, nil
}

// planPostUpdateBuild 严格按设计规范 5.2 判定文章更新后的静态化级别：
// - 草稿 -> 草稿：No-op（返回 nil）；
// - 已发布 -> 已发布且仅改正文/SEO、且生效摘要（含自动提取摘要）及其他全部列表元数据未变：L1 单篇微增量 Patch；
// - 其余涉及已发布态的变更（含生效摘要变动、改名、状态切换、推荐位/分类/标签/封面改动）：L2 全量双缓冲重建。
func planPostUpdateBuild(oldPost, newPost *domain.Post, now time.Time) *domain.BuildEvent {
	if oldPost == nil || newPost == nil {
		return nil
	}
	if oldPost.Status == domain.StatusDraft && newPost.Status == domain.StatusDraft {
		return nil
	}

	// 状态在草稿与已发布之间切换：必须全量重建以增删列表/分页/归档/分类/标签/Sitemap。
	if oldPost.Status != newPost.Status {
		changedURL := newPost.URLPath()
		reason := "文章转已发布: " + newPost.Slug
		if newPost.Status == domain.StatusDraft {
			changedURL = oldPost.URLPath()
			reason = "已发布文章撤回草稿: " + oldPost.Slug
		}
		return &domain.BuildEvent{
			Kind:        domain.BuildKindFull,
			PostSlug:    newPost.Slug,
			ChangedURLs: []string{changedURL},
			Reason:      reason,
			RequestedAt: now,
		}
	}

	// 均为已发布态：复用 ssg.CanUsePatchBuild 校验 L1 单篇 Patch 全部不变式。
	if ssg.CanUsePatchBuild(oldPost, newPost) {
		return &domain.BuildEvent{
			Kind:        domain.BuildKindPatch,
			PostSlug:    newPost.Slug,
			ChangedURLs: []string{newPost.URLPath()},
			Reason:      "更新已发布文章正文或 SEO: " + newPost.Slug,
			RequestedAt: now,
		}
	}

	changedURLs := []string{newPost.URLPath()}
	if oldPost.Slug != newPost.Slug {
		// 改名时同步推送旧 URL 与新 URL 给 IndexNow。
		changedURLs = []string{oldPost.URLPath(), newPost.URLPath()}
	}
	return &domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		PostSlug:    newPost.Slug,
		ChangedURLs: changedURLs,
		Reason:      "更新已发布文章元数据或摘要: " + newPost.Slug,
		RequestedAt: now,
	}
}
