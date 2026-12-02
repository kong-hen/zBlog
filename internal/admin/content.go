package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"zblog/internal/domain"
	"zblog/internal/media"
)

/* ==================== 独立页面管理 ==================== */

type pageSaveRequest struct {
	Slug           string              `json:"slug"`
	Title          string              `json:"title"`
	ContentMD      string              `json:"content_md"`
	Template       domain.PageTemplate `json:"template"`
	Status         domain.PostStatus   `json:"status"`
	SEOTitle       string              `json:"seo_title"`
	SEODescription string              `json:"seo_description"`
	SortOrder      int                 `json:"sort_order"`
	ShowInNav      bool                `json:"show_in_nav"`
}

func (h *Handler) handleListPages(w http.ResponseWriter, r *http.Request) {
	items, err := h.store.ListPages(r.Context(), false)
	if err != nil {
		h.logger.Error("查询独立页列表失败", "err", err)
		writeError(w, http.StatusInternalServerError, "查询独立页失败")
		return
	}
	if items == nil {
		items = []domain.Page{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleGetPage(w http.ResponseWriter, r *http.Request) {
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
	writeJSON(w, http.StatusOK, page)
}

func (h *Handler) handleCreatePage(w http.ResponseWriter, r *http.Request) {
	var req pageSaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}

	page, err := h.buildPageFromRequest(r, 0, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if err := h.store.CreatePage(r.Context(), page); err != nil {
		writeDomainError(w, err)
		return
	}

	resp := map[string]any{"page": page}
	if page.Status == domain.StatusPublished {
		if err := h.ssg.ReloadRedirects(r.Context()); err != nil {
			h.logger.Warn("创建独立页后刷新重定向快照失败", "err", err)
		}
		resp["build"] = h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
			Kind:        domain.BuildKindFull,
			ChangedURLs: []string{page.URLPath()},
			Reason:      "创建已发布独立页: " + page.Slug,
			RequestedAt: h.nowFn().UTC(),
		})
	} else {
		resp["build"] = buildFeedback{Triggered: false, Synced: true, Message: "独立页草稿已保存"}
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (h *Handler) handleUpdatePage(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var req pageSaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}

	page, err := h.buildPageFromRequest(r, id, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	oldPage, err := h.store.UpdatePage(r.Context(), page)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	resp := map[string]any{"page": page}
	if oldPage.Status == domain.StatusPublished || page.Status == domain.StatusPublished {
		if err := h.ssg.ReloadRedirects(r.Context()); err != nil {
			h.logger.Warn("更新独立页后刷新重定向快照失败", "err", err)
		}
		changedURLs := []string{page.URLPath()}
		if oldPage.Slug != page.Slug && oldPage.Status == domain.StatusPublished {
			changedURLs = []string{oldPage.URLPath(), page.URLPath()}
		}
		resp["build"] = h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
			Kind:        domain.BuildKindFull,
			ChangedURLs: changedURLs,
			Reason:      "更新独立页: " + page.Slug,
			RequestedAt: h.nowFn().UTC(),
		})
	} else {
		resp["build"] = buildFeedback{Triggered: false, Synced: true, Message: "独立页草稿已保存"}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) handleDeletePage(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	oldPage, err := h.store.DeletePage(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	resp := map[string]any{"deleted": true}
	if oldPage.Status == domain.StatusPublished {
		if err := h.ssg.ReloadRedirects(r.Context()); err != nil {
			h.logger.Warn("删除独立页后刷新重定向快照失败", "err", err)
		}
		resp["build"] = h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
			Kind:        domain.BuildKindFull,
			ChangedURLs: []string{oldPage.URLPath()},
			Reason:      "删除已发布独立页: " + oldPage.Slug,
			RequestedAt: h.nowFn().UTC(),
		})
	} else {
		resp["build"] = buildFeedback{Triggered: false, Synced: true, Message: "独立页草稿已删除"}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) buildPageFromRequest(r *http.Request, id int64, req pageSaveRequest) (*domain.Page, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, domain.NewValidationError("title", "独立页标题不能为空")
	}
	slug := strings.TrimSpace(req.Slug)
	// 严格校验系统保留字、后台路径首段与 IndexNow 密钥文件名冲突。
	if err := domain.ValidatePageSlug(slug, h.cfg.AdminPath, h.cfg.IndexNowKey); err != nil {
		return nil, err
	}

	tmpl := req.Template
	if tmpl == "" {
		tmpl = domain.PageTemplatePage
	}
	if !tmpl.IsValid() {
		return nil, domain.NewValidationError("template", "独立页模板仅支持 page 或 links")
	}
	status := req.Status
	if status == "" {
		status = domain.StatusDraft
	}
	if !status.IsValid() {
		return nil, domain.NewValidationError("status", "独立页状态仅支持 draft 或 published")
	}

	rendered, err := h.markdown.Render(r.Context(), req.ContentMD)
	if err != nil {
		return nil, err
	}
	if rendered == nil {
		rendered = &domain.RenderedMarkdown{}
	}
	toc := rendered.TOC
	if toc == nil {
		toc = []domain.TOCItem{}
	}

	return &domain.Page{
		ID:             id,
		Slug:           slug,
		Title:          title,
		ContentMD:      req.ContentMD,
		ContentHTML:    rendered.HTML,
		TOC:            toc,
		Template:       tmpl,
		Status:         status,
		SEOTitle:       strings.TrimSpace(req.SEOTitle),
		SEODescription: strings.TrimSpace(req.SEODescription),
		SortOrder:      req.SortOrder,
		ShowInNav:      req.ShowInNav,
	}, nil
}

/* ==================== 友情链接管理 ==================== */

type linkSaveRequest struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	Avatar      string `json:"avatar"`
	Description string `json:"description"`
	SortOrder   int    `json:"sort_order"`
	IsActive    *bool  `json:"is_active"`
}

func (h *Handler) handleListLinks(w http.ResponseWriter, r *http.Request) {
	items, err := h.store.ListLinks(r.Context(), false)
	if err != nil {
		h.logger.Error("查询友链列表失败", "err", err)
		writeError(w, http.StatusInternalServerError, "查询友链失败")
		return
	}
	if items == nil {
		items = []domain.Link{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleCreateLink(w http.ResponseWriter, r *http.Request) {
	var req linkSaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	link, err := buildLinkFromRequest(0, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if err := h.store.CreateLink(r.Context(), link); err != nil {
		writeDomainError(w, err)
		return
	}
	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "新增友链: " + link.Name,
		RequestedAt: h.nowFn().UTC(),
	})
	writeJSON(w, http.StatusCreated, map[string]any{"link": link, "build": fb})
}

func (h *Handler) handleUpdateLink(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var req linkSaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	link, err := buildLinkFromRequest(id, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if err := h.store.UpdateLink(r.Context(), link); err != nil {
		writeDomainError(w, err)
		return
	}
	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "更新友链: " + link.Name,
		RequestedAt: h.nowFn().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"link": link, "build": fb})
}

func (h *Handler) handleDeleteLink(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if err := h.store.DeleteLink(r.Context(), id); err != nil {
		writeDomainError(w, err)
		return
	}
	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "删除友链",
		RequestedAt: h.nowFn().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "build": fb})
}

func buildLinkFromRequest(id int64, req linkSaveRequest) (*domain.Link, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, domain.NewValidationError("name", "友链名称不能为空")
	}
	if err := validateHTTPURL("url", req.URL, false); err != nil {
		return nil, err
	}
	if err := validateAssetURL("avatar", req.Avatar); err != nil {
		return nil, err
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	return &domain.Link{
		ID:          id,
		Name:        name,
		URL:         strings.TrimSpace(req.URL),
		Avatar:      strings.TrimSpace(req.Avatar),
		Description: strings.TrimSpace(req.Description),
		SortOrder:   req.SortOrder,
		IsActive:    active,
	}, nil
}

/* ==================== 分类与标签管理 ==================== */

type categorySaveRequest struct {
	ParentID    *int64 `json:"parent_id"`
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	Description string `json:"description"`
	SortOrder   int    `json:"sort_order"`
}

func (h *Handler) handleListCategories(w http.ResponseWriter, r *http.Request) {
	items, err := h.store.ListCategories(r.Context())
	if err != nil {
		h.logger.Error("查询分类列表失败", "err", err)
		writeError(w, http.StatusInternalServerError, "查询分类失败")
		return
	}
	if items == nil {
		items = []domain.Category{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleCreateCategory(w http.ResponseWriter, r *http.Request) {
	var req categorySaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeFieldError(w, http.StatusBadRequest, "name", "分类名称不能为空")
		return
	}
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		slug = generateDeterministicSlug(name, "cat")
	}
	if err := domain.ValidateSlug(slug); err != nil {
		writeDomainError(w, err)
		return
	}

	var parentID *int64
	if req.ParentID != nil && *req.ParentID > 0 {
		pid := *req.ParentID
		parentID = &pid
	}

	cat := &domain.Category{
		ParentID:    parentID,
		Name:        name,
		Slug:        slug,
		Description: strings.TrimSpace(req.Description),
		SortOrder:   req.SortOrder,
	}
	if err := h.store.CreateCategory(r.Context(), cat); err != nil {
		writeDomainError(w, err)
		return
	}
	if full, err := h.store.GetCategoryByID(r.Context(), cat.ID); err == nil {
		cat = full
	}
	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "新增分类: " + cat.Slug,
		RequestedAt: h.nowFn().UTC(),
	})
	writeJSON(w, http.StatusCreated, map[string]any{"category": cat, "build": fb})
}

func (h *Handler) handleUpdateCategory(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var req categorySaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeFieldError(w, http.StatusBadRequest, "name", "分类名称不能为空")
		return
	}
	slug := strings.TrimSpace(req.Slug)
	if err := domain.ValidateSlug(slug); err != nil {
		writeDomainError(w, err)
		return
	}

	var parentID *int64
	if req.ParentID != nil && *req.ParentID > 0 {
		pid := *req.ParentID
		parentID = &pid
	}

	cat := &domain.Category{
		ID:          id,
		ParentID:    parentID,
		Name:        name,
		Slug:        slug,
		Description: strings.TrimSpace(req.Description),
		SortOrder:   req.SortOrder,
	}
	if err := h.store.UpdateCategory(r.Context(), cat); err != nil {
		writeDomainError(w, err)
		return
	}
	if full, err := h.store.GetCategoryByID(r.Context(), cat.ID); err == nil {
		cat = full
	}
	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "更新分类: " + cat.Slug,
		RequestedAt: h.nowFn().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"category": cat, "build": fb})
}

func (h *Handler) handleDeleteCategory(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if err := h.store.DeleteCategory(r.Context(), id); err != nil {
		writeDomainError(w, err)
		return
	}
	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "删除分类",
		RequestedAt: h.nowFn().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "build": fb})
}

type tagSaveRequest struct {
	Name string `json:"name"`
	Slug string `json:"slug"`
}

func (h *Handler) handleListTags(w http.ResponseWriter, r *http.Request) {
	items, err := h.store.ListTags(r.Context())
	if err != nil {
		h.logger.Error("查询标签列表失败", "err", err)
		writeError(w, http.StatusInternalServerError, "查询标签失败")
		return
	}
	if items == nil {
		items = []domain.Tag{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleCreateTag(w http.ResponseWriter, r *http.Request) {
	var req tagSaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeFieldError(w, http.StatusBadRequest, "name", "标签名称不能为空")
		return
	}
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		slug = generateDeterministicSlug(name, "tag")
	}
	if err := domain.ValidateSlug(slug); err != nil {
		writeDomainError(w, err)
		return
	}
	tag, err := h.store.UpsertTagByName(r.Context(), name, slug)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"tag": tag})
}

func (h *Handler) handleUpdateTag(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var req tagSaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeFieldError(w, http.StatusBadRequest, "name", "标签名称不能为空")
		return
	}
	slug := strings.TrimSpace(req.Slug)
	if err := domain.ValidateSlug(slug); err != nil {
		writeDomainError(w, err)
		return
	}
	tag := &domain.Tag{ID: id, Name: name, Slug: slug}
	if err := h.store.UpdateTag(r.Context(), tag); err != nil {
		writeDomainError(w, err)
		return
	}
	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "更新标签: " + tag.Slug,
		RequestedAt: h.nowFn().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"tag": tag, "build": fb})
}

func (h *Handler) handleDeleteTag(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if err := h.store.DeleteTag(r.Context(), id); err != nil {
		writeDomainError(w, err)
		return
	}
	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "删除标签",
		RequestedAt: h.nowFn().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "build": fb})
}

func (h *Handler) handleCleanUnusedTags(w http.ResponseWriter, r *http.Request) {
	deleted, err := h.store.CleanUnusedTags(r.Context())
	if err != nil {
		h.logger.Error("清理未关联标签失败", "err", err)
		writeError(w, http.StatusInternalServerError, "清理未关联标签失败")
		return
	}
	resp := map[string]any{"deleted": deleted}
	if deleted > 0 {
		resp["build"] = h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
			Kind:        domain.BuildKindFull,
			Reason:      fmt.Sprintf("清理 %d 个未关联标签", deleted),
			RequestedAt: h.nowFn().UTC(),
		})
	} else {
		resp["build"] = buildFeedback{Triggered: false, Synced: true, Message: "没有可清理的孤立标签"}
	}
	writeJSON(w, http.StatusOK, resp)
}

/* ==================== 媒体库管理 ==================== */

type mediaFilteredLister interface {
	ListMediaFiltered(ctx context.Context, kind, keyword string, page, pageSize int) (*domain.PagedResult[domain.Media], error)
}

func (h *Handler) handleListMedia(w http.ResponseWriter, r *http.Request) {
	page := parseIntQuery(r, "page", 1, 1, 100000)
	pageSize := parseIntQuery(r, "page_size", 24, 1, 100)
	kind := strings.TrimSpace(r.URL.Query().Get("type"))
	if kind == "" {
		kind = strings.TrimSpace(r.URL.Query().Get("kind"))
	}
	keyword := strings.TrimSpace(r.URL.Query().Get("q"))

	var (
		res *domain.PagedResult[domain.Media]
		err error
	)
	if (kind != "" || keyword != "") && h.store != nil {
		if fl, ok := h.store.(mediaFilteredLister); ok {
			res, err = fl.ListMediaFiltered(r.Context(), kind, keyword, page, pageSize)
		} else {
			res, err = h.store.ListMedia(r.Context(), page, pageSize)
		}
	} else {
		res, err = h.store.ListMedia(r.Context(), page, pageSize)
	}
	if err != nil {
		h.logger.Error("查询媒体列表失败", "err", err)
		writeError(w, http.StatusInternalServerError, "查询媒体库失败")
		return
	}
	if res.Items == nil {
		res.Items = []domain.Media{}
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleUploadMedia(w http.ResponseWriter, r *http.Request) {
	// 通过鉴权与 CSRF 检查后，针对大文件（默认最高 500MB）放宽单连接读写超时，避免 30s 全局超时中断传输。
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(30 * time.Minute))
	_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Minute))

	// 放宽 4 MiB 表单边界封装开销，真实文件体积上限由 MediaManager 精确执行。
	maxBody := h.cfg.MaxUploadBytes() + (4 << 20)
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)

	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "解析上传请求失败")
		return
	}

	var (
		altText         string
		hasAltAfterFile bool
		uploaded        *domain.Media
		hasFileField    bool
	)
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("上传文件体积超过 %d MB 限制", h.cfg.MaxUploadMB))
				return
			}
			writeError(w, http.StatusBadRequest, "解析上传数据流失败")
			return
		}

		switch part.FormName() {
		case "alt_text":
			raw, readErr := io.ReadAll(io.LimitReader(part, 1024))
			_ = part.Close()
			if readErr == nil {
				altText = strings.TrimSpace(string(raw))
				if uploaded != nil && altText != "" {
					hasAltAfterFile = true
				}
			}
		case "file":
			if uploaded != nil {
				_ = part.Close()
				continue
			}
			hasFileField = true
			filename := part.FileName()
			media, upErr := h.media.Upload(r.Context(), domain.MediaUploadInput{
				Filename: filename,
				AltText:  altText,
				Reader:   part,
			})
			_ = part.Close()
			if upErr != nil {
				var maxErr *http.MaxBytesError
				if errors.As(upErr, &maxErr) {
					writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("上传文件体积超过 %d MB 限制", h.cfg.MaxUploadMB))
					return
				}
				writeDomainError(w, upErr)
				return
			}
			uploaded = media
		default:
			_ = part.Close()
		}
	}

	if hasAltAfterFile && uploaded != nil && altText != "" {
		type mediaAltUpdater interface {
			UpdateMediaAltText(ctx context.Context, id int64, altText string) error
		}
		if updater, ok := h.store.(mediaAltUpdater); ok {
			if err := updater.UpdateMediaAltText(r.Context(), uploaded.ID, altText); err == nil {
				uploaded.AltText = altText
			}
		}
	}

	if !hasFileField || uploaded == nil {
		writeFieldError(w, http.StatusBadRequest, "file", "请选择待上传的文件")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"media": uploaded})
}

func (h *Handler) handleDeleteMedia(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	if err := h.media.Delete(r.Context(), id); err != nil {
		var inUseErr *media.MediaInUseError
		if errors.As(err, &inUseErr) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":      inUseErr.Error(),
				"references": inUseErr.References,
			})
			return
		}
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}
