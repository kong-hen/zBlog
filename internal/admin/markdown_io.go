package admin

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"zblog/internal/domain"
)

const (
	maxImportUploadBytes     = 50 << 20 // 50 MiB
	maxImportZipFiles        = 2000
	maxImportSingleFileBytes = 5 << 20  // 5 MiB
	maxImportTotalUnzipBytes = 50 << 20 // 50 MiB
)

type postFrontmatter struct {
	Title          string   `yaml:"title"`
	Slug           string   `yaml:"slug"`
	Date           string   `yaml:"date,omitempty"`
	Updated        string   `yaml:"updated,omitempty"`
	Status         string   `yaml:"status,omitempty"`
	Category       string   `yaml:"category,omitempty"`
	Tags           []string `yaml:"tags,omitempty"`
	CardMode       string   `yaml:"card_mode,omitempty"`
	Covers         []string `yaml:"covers,omitempty"`
	Summary        string   `yaml:"summary,omitempty"`
	Pinned         bool     `yaml:"pinned,omitempty"`
	Carousel       bool     `yaml:"carousel,omitempty"`
	Featured       bool     `yaml:"featured,omitempty"`
	SEOTitle       string   `yaml:"seo_title,omitempty"`
	SEODescription string   `yaml:"seo_description,omitempty"`
}

type pageFrontmatter struct {
	Title          string `yaml:"title"`
	Slug           string `yaml:"slug"`
	Updated        string `yaml:"updated,omitempty"`
	Status         string `yaml:"status,omitempty"`
	Template       string `yaml:"template,omitempty"`
	SortOrder      int    `yaml:"sort_order,omitempty"`
	ShowInNav      *bool  `yaml:"show_in_nav,omitempty"`
	SEOTitle       string `yaml:"seo_title,omitempty"`
	SEODescription string `yaml:"seo_description,omitempty"`
}

// handleExportMarkdown 流式导出全部文章（含草稿）与独立页为标准 Markdown + YAML Frontmatter .zip 归档包。
func (h *Handler) handleExportMarkdown(w http.ResponseWriter, r *http.Request) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	tmpFile, err := h.createAdminTempFile("export-*.zip")
	if err != nil {
		h.logger.Error("创建导出临时文件失败", "err", err)
		writeError(w, http.StatusInternalServerError, "创建导出归档失败")
		return
	}
	defer func() {
		name := tmpFile.Name()
		_ = tmpFile.Close()
		_ = os.Remove(name)
	}()

	zw := zip.NewWriter(tmpFile)

	page := 1
	for {
		res, err := h.store.ListPosts(r.Context(), domain.PostFilter{
			Page:     page,
			PageSize: 100,
		})
		if err != nil {
			_ = zw.Close()
			h.logger.Error("导出读取文章列表失败", "err", err)
			writeError(w, http.StatusInternalServerError, "导出文章失败")
			return
		}
		for _, p := range res.Items {
			var updatedStr string
			if !p.ContentUpdatedAt.IsZero() {
				updatedStr = p.ContentUpdatedAt.UTC().Format(time.RFC3339)
			} else if !p.UpdatedAt.IsZero() {
				updatedStr = p.UpdatedAt.UTC().Format(time.RFC3339)
			}
			fm := postFrontmatter{
				Title:          p.Title,
				Slug:           p.Slug,
				Updated:        updatedStr,
				Status:         string(p.Status),
				CardMode:       string(p.CardMode),
				Summary:        p.Summary,
				Pinned:         p.IsPinned,
				Carousel:       p.IsCarousel,
				Featured:       p.IsFeatured,
				SEOTitle:       p.SEOTitle,
				SEODescription: p.SEODescription,
			}
			if p.PublishedAt != nil && !p.PublishedAt.IsZero() {
				fm.Date = p.PublishedAt.UTC().Format(time.RFC3339)
			} else if !p.CreatedAt.IsZero() {
				fm.Date = p.CreatedAt.UTC().Format(time.RFC3339)
			}
			if p.Category != nil {
				fm.Category = p.Category.FullName()
			}
			for _, t := range p.Tags {
				fm.Tags = append(fm.Tags, t.Name)
			}
			for _, c := range p.CoverImages {
				if u := strings.TrimSpace(c.URL); u != "" {
					fm.Covers = append(fm.Covers, u)
				}
			}

			content, err := renderFrontmatterDoc(fm, p.ContentMD)
			if err != nil {
				_ = zw.Close()
				writeError(w, http.StatusInternalServerError, "生成 Markdown Frontmatter 失败")
				return
			}
			fw, err := zw.Create("posts/" + p.Slug + ".md")
			if err != nil {
				_ = zw.Close()
				writeError(w, http.StatusInternalServerError, "写入 ZIP 归档失败")
				return
			}
			if _, err := fw.Write(content); err != nil {
				_ = zw.Close()
				writeError(w, http.StatusInternalServerError, "写入 ZIP 内容失败")
				return
			}
		}
		if page >= res.TotalPages || len(res.Items) == 0 {
			break
		}
		page++
	}

	pages, err := h.store.ListPages(r.Context(), false)
	if err != nil {
		_ = zw.Close()
		h.logger.Error("导出读取独立页失败", "err", err)
		writeError(w, http.StatusInternalServerError, "导出独立页失败")
		return
	}

	for _, pg := range pages {
		var updatedStr string
		if !pg.ContentUpdatedAt.IsZero() {
			updatedStr = pg.ContentUpdatedAt.UTC().Format(time.RFC3339)
		} else if !pg.UpdatedAt.IsZero() {
			updatedStr = pg.UpdatedAt.UTC().Format(time.RFC3339)
		}
		showNav := pg.ShowInNav
		fm := pageFrontmatter{
			Title:          pg.Title,
			Slug:           pg.Slug,
			Updated:        updatedStr,
			Status:         string(pg.Status),
			Template:       string(pg.Template),
			SortOrder:      pg.SortOrder,
			ShowInNav:      &showNav,
			SEOTitle:       pg.SEOTitle,
			SEODescription: pg.SEODescription,
		}
		content, err := renderFrontmatterDoc(fm, pg.ContentMD)
		if err != nil {
			_ = zw.Close()
			writeError(w, http.StatusInternalServerError, "生成独立页 Frontmatter 失败")
			return
		}
		fw, err := zw.Create("pages/" + pg.Slug + ".md")
		if err != nil {
			_ = zw.Close()
			writeError(w, http.StatusInternalServerError, "写入独立页 ZIP 归档失败")
			return
		}
		if _, err := fw.Write(content); err != nil {
			_ = zw.Close()
			writeError(w, http.StatusInternalServerError, "写入独立页 ZIP 内容失败")
			return
		}
	}

	if err := zw.Close(); err != nil {
		writeError(w, http.StatusInternalServerError, "封包 ZIP 归档失败")
		return
	}
	info, err := tmpFile.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取导出 ZIP 信息失败")
		return
	}
	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		writeError(w, http.StatusInternalServerError, "重置导出文件偏移失败")
		return
	}

	filename := fmt.Sprintf("zblog-markdown-%s.zip", h.nowFn().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, tmpFile)
}

func (h *Handler) createAdminTempFile(pattern string) (*os.File, error) {
	tmpDir := ""
	if h.cfg != nil && strings.TrimSpace(h.cfg.DataDir) != "" {
		tmpDir = h.cfg.UploadTmpDir()
		if err := os.MkdirAll(tmpDir, 0o750); err != nil {
			return nil, err
		}
	}
	return os.CreateTemp(tmpDir, pattern)
}

func renderFrontmatterDoc(meta any, body string) ([]byte, error) {
	header, err := yaml.Marshal(meta)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString("---\n")
	out.Write(header)
	if !bytes.HasSuffix(header, []byte("\n")) {
		out.WriteByte('\n')
	}
	out.WriteString("---\n\n")
	out.WriteString(strings.TrimLeft(body, "\r\n"))
	if !strings.HasSuffix(body, "\n") {
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}

type importEntry struct {
	Name   string
	IsPage bool
	Raw    []byte
}

// handleImportMarkdown 支持单篇 .md 或 .zip 归档包批量解析导入，按冲突策略（skip/overwrite）落库并触发 L2 重建。
func (h *Handler) handleImportMarkdown(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(10 * time.Minute))
	_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Minute))
	r.Body = http.MaxBytesReader(w, r.Body, maxImportUploadBytes)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "导入文件体积超过 50 MB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "解析上传表单失败")
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	file, header, err := r.FormFile("file")
	if err != nil {
		writeFieldError(w, http.StatusBadRequest, "file", "请上传 .md 或 .zip 文件")
		return
	}
	defer file.Close()

	conflict := strings.ToLower(strings.TrimSpace(r.FormValue("conflict")))
	if conflict == "" {
		conflict = "skip"
	}
	if conflict != "skip" && conflict != "overwrite" {
		writeFieldError(w, http.StatusBadRequest, "conflict", "冲突策略仅支持 skip 或 overwrite")
		return
	}

	var (
		created int
		updated int
		skipped int
		matched int
		errs    []string
	)
	processEntry := func(entry importEntry) {
		matched++
		var outcome string
		var impErr error
		if entry.IsPage {
			outcome, impErr = h.importSinglePage(r.Context(), entry, conflict)
		} else {
			outcome, impErr = h.importSinglePost(r.Context(), entry, conflict)
		}
		if impErr != nil {
			errs = append(errs, fmt.Sprintf("%s: %s", entry.Name, impErr.Error()))
			return
		}
		switch outcome {
		case "created":
			created++
		case "updated":
			updated++
		case "skipped":
			skipped++
		}
	}

	ext := strings.ToLower(path.Ext(strings.TrimSpace(header.Filename)))
	switch ext {
	case ".zip":
		tmpFile, tmpErr := h.createAdminTempFile("import-*.zip")
		if tmpErr != nil {
			h.logger.Error("创建导入临时文件失败", "err", tmpErr)
			writeError(w, http.StatusInternalServerError, "接收导入归档失败")
			return
		}
		defer func() {
			name := tmpFile.Name()
			_ = tmpFile.Close()
			_ = os.Remove(name)
		}()

		written, copyErr := io.Copy(tmpFile, io.LimitReader(file, maxImportUploadBytes+1))
		if copyErr != nil {
			writeError(w, http.StatusBadRequest, "读取上传文件失败")
			return
		}
		if written > maxImportUploadBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "导入文件体积超过 50 MB 上限")
			return
		}
		if err := streamMarkdownFromZip(tmpFile, written, func(entry importEntry) error {
			processEntry(entry)
			return nil
		}); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	case ".md", ".markdown":
		rawBytes, readErr := io.ReadAll(io.LimitReader(file, maxImportSingleFileBytes+1))
		if readErr != nil {
			writeError(w, http.StatusBadRequest, "读取上传文件失败")
			return
		}
		if int64(len(rawBytes)) > maxImportSingleFileBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "单个 Markdown 文件超过 5 MB 安全上限")
			return
		}
		processEntry(importEntry{
			Name:   path.Base(strings.ReplaceAll(strings.TrimSpace(header.Filename), "\\", "/")),
			IsPage: false,
			Raw:    rawBytes,
		})
	default:
		writeFieldError(w, http.StatusBadRequest, "file", "仅支持 .md、.markdown 或 .zip 格式文件")
		return
	}

	if matched == 0 {
		writeError(w, http.StatusBadRequest, "压缩包内未找到可导入的 .md 文件")
		return
	}

	if errs == nil {
		errs = []string{}
	}

	resp := map[string]any{
		"created": created,
		"updated": updated,
		"skipped": skipped,
		"errors":  errs,
	}

	if created > 0 || updated > 0 {
		if err := h.ssg.ReloadRedirects(r.Context()); err != nil {
			h.logger.Warn("导入后刷新重定向快照失败", "err", err)
		}
		resp["build"] = h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
			Kind:        domain.BuildKindFull,
			Reason:      fmt.Sprintf("Markdown 批量导入（新增 %d / 更新 %d）", created, updated),
			RequestedAt: h.nowFn().UTC(),
		})
	} else {
		resp["build"] = buildFeedback{
			Triggered: false,
			Synced:    true,
			Message:   "未发生内容变更，无需重建静态站",
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

func streamMarkdownFromZip(r io.ReaderAt, size int64, fn func(importEntry) error) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return errors.New("无法解析 ZIP 文件，请确认归档格式完整")
	}
	if len(zr.File) > maxImportZipFiles {
		return fmt.Errorf("ZIP 内文件数超过安全上限（最多 %d 个）", maxImportZipFiles)
	}

	var (
		totalBytes int64
		entries    []importEntry
	)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		cleanName := path.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
		if cleanName == "." || strings.HasPrefix(cleanName, "/") || strings.HasPrefix(cleanName, "..") || strings.Contains(cleanName, "/../") {
			return fmt.Errorf("ZIP 包含非法路径条目: %s", f.Name)
		}
		// 跳过 macOS 归档元数据与隐藏文件。
		base := path.Base(cleanName)
		if strings.HasPrefix(cleanName, "__MACOSX/") || strings.HasPrefix(base, ".") {
			continue
		}
		ext := strings.ToLower(path.Ext(base))
		if ext != ".md" && ext != ".markdown" {
			continue
		}

		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("无法读取 ZIP 条目 %s", cleanName)
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxImportSingleFileBytes+1))
		_ = rc.Close()
		if err != nil {
			return fmt.Errorf("读取 ZIP 条目 %s 失败", cleanName)
		}
		if int64(len(data)) > maxImportSingleFileBytes {
			return fmt.Errorf("文件 %s 解压后超过单文件 5 MB 安全上限", cleanName)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxImportTotalUnzipBytes {
			return errors.New("ZIP 解压总大小超过 50 MB 安全上限")
		}

		isPage := strings.HasPrefix(cleanName, "pages/")
		entries = append(entries, importEntry{
			Name:   cleanName,
			IsPage: isPage,
			Raw:    data,
		})
	}
	for _, entry := range entries {
		if err := fn(entry); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) importSinglePost(ctx context.Context, entry importEntry, conflict string) (string, error) {
	fmRaw, body := splitFrontmatter(string(entry.Raw))
	var fm postFrontmatter
	if strings.TrimSpace(fmRaw) != "" {
		if err := yaml.Unmarshal([]byte(fmRaw), &fm); err != nil {
			return "", fmt.Errorf("YAML Frontmatter 解析失败: %v", err)
		}
	}

	baseNoExt := strings.TrimSuffix(path.Base(entry.Name), path.Ext(entry.Name))
	title := strings.TrimSpace(fm.Title)
	if title == "" {
		title = baseNoExt
	}
	slug := strings.TrimSpace(fm.Slug)
	if slug == "" {
		slug = generateDeterministicSlug(baseNoExt, "post")
		if domain.ValidatePostSlug(slug) != nil {
			slug = "post-" + slug
		}
	}
	if err := domain.ValidatePostSlug(slug); err != nil {
		return "", err
	}

	var existing *domain.Post
	if found, err := h.store.GetPostBySlug(ctx, slug); err == nil {
		existing = found
	} else if !errors.Is(err, domain.ErrNotFound) {
		return "", err
	}
	if existing != nil && conflict == "skip" {
		return "skipped", nil
	}

	status := domain.PostStatus(strings.TrimSpace(fm.Status))
	if status == "" {
		status = domain.StatusDraft
	}
	if !status.IsValid() {
		return "", domain.NewValidationError("status", "非法文章状态: "+string(status))
	}

	cardMode := domain.CardMode(strings.TrimSpace(fm.CardMode))
	if cardMode == "" {
		cardMode = domain.CardModeDefault
	}
	if !cardMode.IsValid() {
		cardMode = domain.CardModeDefault
	}

	var covers []domain.CoverImage
	for _, u := range fm.Covers {
		if strings.TrimSpace(u) != "" {
			covers = append(covers, domain.CoverImage{URL: strings.TrimSpace(u)})
		}
	}

	var pubPtr *string
	if d := strings.TrimSpace(fm.Date); d != "" {
		if parsed, ok := parseFlexibleDate(d); ok {
			formatted := parsed.UTC().Format(time.RFC3339)
			pubPtr = &formatted
		}
	}

	req := postSaveRequest{
		Title:          title,
		Slug:           slug,
		ContentMD:      body,
		Summary:        fm.Summary,
		CardMode:       cardMode,
		CoverImages:    covers,
		Tags:           fm.Tags,
		Status:         status,
		IsPinned:       fm.Pinned,
		IsCarousel:     fm.Carousel,
		IsFeatured:     fm.Featured,
		SEOTitle:       fm.SEOTitle,
		SEODescription: fm.SEODescription,
		PublishedAt:    pubPtr,
	}

	var targetID int64
	if existing != nil {
		targetID = existing.ID
	}
	post, tagIDs, err := h.buildPostFromRequest(ctx, targetID, req)
	if err != nil {
		return "", err
	}
	if catName := strings.TrimSpace(fm.Category); catName != "" {
		cid, catErr := h.ensureCategoryByName(ctx, catName)
		if catErr != nil {
			return "", catErr
		}
		post.CategoryID = &cid
	}
	if upd, ok := parseFlexibleDate(fm.Updated); ok {
		post.ContentUpdatedAt = upd.UTC()
	}

	if existing != nil {
		if _, err := h.store.UpdatePost(ctx, post, tagIDs); err != nil {
			return "", err
		}
		return "updated", nil
	}
	if err := h.store.CreatePost(ctx, post, tagIDs); err != nil {
		return "", err
	}
	return "created", nil
}

func (h *Handler) importSinglePage(ctx context.Context, entry importEntry, conflict string) (string, error) {
	fmRaw, body := splitFrontmatter(string(entry.Raw))
	var fm pageFrontmatter
	if strings.TrimSpace(fmRaw) != "" {
		if err := yaml.Unmarshal([]byte(fmRaw), &fm); err != nil {
			return "", fmt.Errorf("YAML Frontmatter 解析失败: %v", err)
		}
	}

	baseNoExt := strings.TrimSuffix(path.Base(entry.Name), path.Ext(entry.Name))
	title := strings.TrimSpace(fm.Title)
	if title == "" {
		title = baseNoExt
	}
	slug := strings.TrimSpace(fm.Slug)
	if slug == "" {
		slug = generateDeterministicSlug(baseNoExt, "page")
	}
	if err := domain.ValidatePageSlug(slug, h.cfg.AdminPath, h.cfg.IndexNowKey); err != nil {
		return "", err
	}

	var existing *domain.Page
	if found, err := h.store.GetPageBySlug(ctx, slug); err == nil {
		existing = found
	} else if !errors.Is(err, domain.ErrNotFound) {
		return "", err
	}
	if existing != nil && conflict == "skip" {
		return "skipped", nil
	}

	tmpl := domain.PageTemplate(strings.TrimSpace(fm.Template))
	if tmpl == "" {
		tmpl = domain.PageTemplatePage
	}
	if !tmpl.IsValid() {
		tmpl = domain.PageTemplatePage
	}
	status := domain.PostStatus(strings.TrimSpace(fm.Status))
	if status == "" {
		status = domain.StatusDraft
	}
	if !status.IsValid() {
		return "", domain.NewValidationError("status", "非法独立页状态")
	}

	showNav := false
	if fm.ShowInNav != nil {
		showNav = *fm.ShowInNav
	}

	rendered, err := h.markdown.Render(ctx, body)
	if err != nil {
		return "", err
	}
	if rendered == nil {
		rendered = &domain.RenderedMarkdown{}
	}

	page := &domain.Page{
		Slug:           slug,
		Title:          title,
		ContentMD:      body,
		ContentHTML:    rendered.HTML,
		TOC:            rendered.TOC,
		Template:       tmpl,
		Status:         status,
		SEOTitle:       strings.TrimSpace(fm.SEOTitle),
		SEODescription: strings.TrimSpace(fm.SEODescription),
		SortOrder:      fm.SortOrder,
		ShowInNav:      showNav,
	}
	if upd, ok := parseFlexibleDate(fm.Updated); ok {
		page.ContentUpdatedAt = upd.UTC()
	}

	if existing != nil {
		page.ID = existing.ID
		if _, err := h.store.UpdatePage(ctx, page); err != nil {
			return "", err
		}
		return "updated", nil
	}
	if err := h.store.CreatePage(ctx, page); err != nil {
		return "", err
	}
	return "created", nil
}

func (h *Handler) ensureCategoryByName(ctx context.Context, name string) (int64, error) {
	raw := strings.TrimSpace(name)
	if raw == "" {
		return 0, domain.NewValidationError("category", "分类名称不能为空")
	}

	cats, err := h.store.ListCategories(ctx)
	if err != nil {
		return 0, err
	}

	// 支持 "父分类 / 子分类" 两级格式；不含 "/" 时按单级分类匹配或新建。
	if strings.Contains(raw, "/") {
		parts := strings.SplitN(raw, "/", 2)
		parentName := strings.TrimSpace(parts[0])
		childName := strings.TrimSpace(parts[1])
		if parentName != "" && childName != "" {
			parentID, err := h.ensureRootCategoryByName(ctx, cats, parentName)
			if err != nil {
				return 0, err
			}
			// 刷新一次分类列表以包含新建的一级父分类并匹配已有子分类。
			cats, err = h.store.ListCategories(ctx)
			if err != nil {
				return 0, err
			}
			lowerChild := strings.ToLower(childName)
			for _, c := range cats {
				if c.ParentID != nil && *c.ParentID == parentID && (strings.ToLower(c.Name) == lowerChild || strings.ToLower(c.Slug) == lowerChild) {
					return c.ID, nil
				}
			}
			slug := generateDeterministicSlug(childName, "cat")
			for _, c := range cats {
				if c.Slug == slug {
					slug = generateDeterministicSlug(parentName+"-"+childName, "cat")
					break
				}
			}
			child := &domain.Category{
				ParentID: &parentID,
				Name:     childName,
				Slug:     slug,
			}
			if err := h.store.CreateCategory(ctx, child); err != nil {
				return 0, err
			}
			return child.ID, nil
		}
		if childName != "" {
			raw = childName
		} else if parentName != "" {
			raw = parentName
		}
	}

	lower := strings.ToLower(raw)
	for _, c := range cats {
		if strings.ToLower(c.Name) == lower || strings.ToLower(c.Slug) == lower {
			return c.ID, nil
		}
	}
	cat := &domain.Category{
		Name: raw,
		Slug: generateDeterministicSlug(raw, "cat"),
	}
	if err := h.store.CreateCategory(ctx, cat); err != nil {
		return 0, err
	}
	return cat.ID, nil
}

func (h *Handler) ensureRootCategoryByName(ctx context.Context, cats []domain.Category, name string) (int64, error) {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, c := range cats {
		if strings.ToLower(c.Name) == lower || strings.ToLower(c.Slug) == lower {
			if c.ParentID != nil && *c.ParentID > 0 {
				return *c.ParentID, nil
			}
			return c.ID, nil
		}
	}
	root := &domain.Category{
		Name: strings.TrimSpace(name),
		Slug: generateDeterministicSlug(name, "cat"),
	}
	if err := h.store.CreateCategory(ctx, root); err != nil {
		return 0, err
	}
	return root.ID, nil
}

// splitFrontmatter 分离标准 YAML Frontmatter（顶行 --- 包裹）与正文内容，兼容 CRLF 与 LF。
func splitFrontmatter(raw string) (frontmatter string, body string) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.TrimPrefix(normalized, "\uFEFF") // 兼容 UTF-8 BOM
	if !strings.HasPrefix(normalized, "---\n") {
		return "", normalized
	}
	rest := normalized[4:]
	if rest == "---" {
		return "", ""
	}
	if strings.HasPrefix(rest, "---\n") {
		return "", strings.TrimLeft(rest[4:], "\n")
	}
	idx := strings.Index(rest, "\n---\n")
	if idx >= 0 {
		return rest[:idx], strings.TrimLeft(rest[idx+5:], "\n")
	}
	if strings.HasSuffix(rest, "\n---") {
		return rest[:len(rest)-4], ""
	}
	return "", normalized
}

func parseFlexibleDate(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
