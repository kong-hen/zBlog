package sqlite

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"zblog/internal/domain"
)

const pageSelectCols = `
	id, slug, title, content_md, content_html, toc_json,
	template, status, seo_title, seo_description, sort_order, show_in_nav,
	content_updated_at, created_at, updated_at`

// CreatePage 创建独立页面（系统保留字由调用层结合 adminPath/indexNowKey 校验，同时此处校验基础 Slug 格式）。
func (s *Store) CreatePage(ctx context.Context, page *domain.Page) error {
	if err := preparePageForSave(page); err != nil {
		return err
	}
	now := time.Now().UTC()
	if page.CreatedAt.IsZero() {
		page.CreatedAt = now
	}
	if page.UpdatedAt.IsZero() {
		page.UpdatedAt = now
	}
	if page.ContentUpdatedAt.IsZero() {
		page.ContentUpdatedAt = now
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO pages (
			slug, title, content_md, content_html, toc_json,
			template, status, seo_title, seo_description, sort_order, show_in_nav,
			content_updated_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		page.Slug, page.Title, page.ContentMD, page.ContentHTML, marshalJSONString(page.TOC, "[]"),
		string(page.Template), string(page.Status), page.SEOTitle, page.SEODescription, page.SortOrder, boolToInt(page.ShowInNav),
		formatTime(page.ContentUpdatedAt), formatTime(page.CreatedAt), formatTime(page.UpdatedAt),
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	page.ID = id
	if page.Status == domain.StatusPublished {
		if _, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE from_path = ?", page.URLPath()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpdatePage 更新独立页面并返回旧快照（若已发布独立页改名，同样自动记录 301 重定向）。
func (s *Store) UpdatePage(ctx context.Context, page *domain.Page) (*domain.Page, error) {
	if page.ID <= 0 {
		return nil, domain.NewValidationError("id", "独立页 ID 非法")
	}
	if err := preparePageForSave(page); err != nil {
		return nil, err
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	oldRow := tx.QueryRowContext(ctx, "SELECT "+pageSelectCols+" FROM pages WHERE id = ?", page.ID)
	oldPage, err := scanPage(oldRow)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}

	now := time.Now().UTC()
	page.UpdatedAt = now
	if page.ContentUpdatedAt.IsZero() {
		page.ContentUpdatedAt = oldPage.ContentUpdatedAt
	}
	if pageSubstantivelyChanged(&oldPage, page) && (page.ContentUpdatedAt.IsZero() || page.ContentUpdatedAt.Equal(oldPage.ContentUpdatedAt)) {
		page.ContentUpdatedAt = now
	}
	if page.ContentUpdatedAt.IsZero() {
		page.ContentUpdatedAt = now
	}
	page.CreatedAt = oldPage.CreatedAt

	_, err = tx.ExecContext(ctx, `
		UPDATE pages SET
			slug = ?, title = ?, content_md = ?, content_html = ?, toc_json = ?,
			template = ?, status = ?, seo_title = ?, seo_description = ?, sort_order = ?, show_in_nav = ?,
			content_updated_at = ?, updated_at = ?
		WHERE id = ?`,
		page.Slug, page.Title, page.ContentMD, page.ContentHTML, marshalJSONString(page.TOC, "[]"),
		string(page.Template), string(page.Status), page.SEOTitle, page.SEODescription, page.SortOrder, boolToInt(page.ShowInNav),
		formatTime(page.ContentUpdatedAt), formatTime(page.UpdatedAt),
		page.ID,
	)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}

	if page.Status == domain.StatusPublished {
		// 先清理同路径历史旧跳转，避免新发布或回退 Slug 页面被历史重定向干扰或形成环路。
		if _, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE from_path = ?", page.URLPath()); err != nil {
			return nil, err
		}
		if oldPage.Status == domain.StatusPublished && oldPage.Slug != page.Slug {
			if err := upsertRedirectTx(ctx, tx, oldPage.URLPath(), page.URLPath(), 301); err != nil {
				return nil, err
			}
		}
	} else if oldPage.Status == domain.StatusPublished && page.Status == domain.StatusDraft {
		// 独立页从已发布撤回为草稿时，同步清理指向该独立页的历史重定向，避免悬空跳转目标。
		if _, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE to_path = ? OR to_path = ?", oldPage.URLPath(), page.URLPath()); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &oldPage, nil
}

// DeletePage 删除独立页面并返回删除前快照。
func (s *Store) DeletePage(ctx context.Context, id int64) (*domain.Page, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	oldRow := tx.QueryRowContext(ctx, "SELECT "+pageSelectCols+" FROM pages WHERE id = ?", id)
	oldPage, err := scanPage(oldRow)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pages WHERE id = ?", id); err != nil {
		return nil, mapSQLiteErr(err)
	}
	// 同步清理独立页关联评论，避免遗留孤儿评论记录。
	if _, err := tx.ExecContext(ctx, "DELETE FROM comments WHERE target_type = 'page' AND target_id = ?", id); err != nil {
		return nil, mapSQLiteErr(err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE to_path = ?", oldPage.URLPath()); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &oldPage, nil
}

// GetPageByID 按 ID 查询独立页面。
func (s *Store) GetPageByID(ctx context.Context, id int64) (*domain.Page, error) {
	p, err := scanPage(s.readDB.QueryRowContext(ctx, "SELECT "+pageSelectCols+" FROM pages WHERE id = ?", id))
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	return &p, nil
}

// GetPageBySlug 按 Slug 查询独立页面。
func (s *Store) GetPageBySlug(ctx context.Context, slug string) (*domain.Page, error) {
	p, err := scanPage(s.readDB.QueryRowContext(ctx, "SELECT "+pageSelectCols+" FROM pages WHERE slug = ?", slug))
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	return &p, nil
}

// ListPages 查询独立页面列表（可筛选仅已发布）。
func (s *Store) ListPages(ctx context.Context, publishedOnly bool) ([]domain.Page, error) {
	q := "SELECT " + pageSelectCols + " FROM pages"
	if publishedOnly {
		q += " WHERE status = 'published'"
	}
	q += " ORDER BY sort_order ASC, id ASC"

	rows, err := s.readDB.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Page
	for rows.Next() {
		p, err := scanPage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CreateLink 创建友情链接条目。
func (s *Store) CreateLink(ctx context.Context, link *domain.Link) error {
	link.Name = strings.TrimSpace(link.Name)
	link.URL = strings.TrimSpace(link.URL)
	link.Avatar = strings.TrimSpace(link.Avatar)
	if link.Name == "" || link.URL == "" {
		return domain.NewValidationError("link", "友链名称和网址不能为空")
	}
	if err := domain.ValidateHTTPURL("url", link.URL); err != nil {
		return err
	}
	if err := domain.ValidateMediaOrHTTPURL("avatar", link.Avatar); err != nil {
		return err
	}
	if link.CreatedAt.IsZero() {
		link.CreatedAt = time.Now().UTC()
	}
	res, err := s.writeDB.ExecContext(ctx,
		"INSERT INTO links (name, url, avatar, description, sort_order, is_active, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		link.Name, link.URL, link.Avatar, strings.TrimSpace(link.Description), link.SortOrder, boolToInt(link.IsActive), formatTime(link.CreatedAt),
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	link.ID = id
	return nil
}

// UpdateLink 更新友情链接条目。
func (s *Store) UpdateLink(ctx context.Context, link *domain.Link) error {
	if link.ID <= 0 {
		return domain.NewValidationError("id", "友链 ID 非法")
	}
	link.Name = strings.TrimSpace(link.Name)
	link.URL = strings.TrimSpace(link.URL)
	link.Avatar = strings.TrimSpace(link.Avatar)
	if link.Name == "" || link.URL == "" {
		return domain.NewValidationError("link", "友链名称和网址不能为空")
	}
	if err := domain.ValidateHTTPURL("url", link.URL); err != nil {
		return err
	}
	if err := domain.ValidateMediaOrHTTPURL("avatar", link.Avatar); err != nil {
		return err
	}
	res, err := s.writeDB.ExecContext(ctx,
		"UPDATE links SET name = ?, url = ?, avatar = ?, description = ?, sort_order = ?, is_active = ? WHERE id = ?",
		link.Name, link.URL, link.Avatar, strings.TrimSpace(link.Description), link.SortOrder, boolToInt(link.IsActive), link.ID,
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// DeleteLink 删除友情链接条目。
func (s *Store) DeleteLink(ctx context.Context, id int64) error {
	res, err := s.writeDB.ExecContext(ctx, "DELETE FROM links WHERE id = ?", id)
	if err != nil {
		return mapSQLiteErr(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// ListLinks 查询友链列表。
func (s *Store) ListLinks(ctx context.Context, activeOnly bool) ([]domain.Link, error) {
	q := "SELECT id, name, url, avatar, description, sort_order, is_active, created_at FROM links"
	if activeOnly {
		q += " WHERE is_active = 1"
	}
	q += " ORDER BY sort_order ASC, id ASC"

	rows, err := s.readDB.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Link
	for rows.Next() {
		var l domain.Link
		var active int
		var createdRaw any
		if err := rows.Scan(&l.ID, &l.Name, &l.URL, &l.Avatar, &l.Description, &l.SortOrder, &active, &createdRaw); err != nil {
			return nil, err
		}
		l.IsActive = active != 0
		l.CreatedAt = parseTime(createdRaw)
		out = append(out, l)
	}
	return out, rows.Err()
}

// CreateMedia 写入媒体元数据记录。
func (s *Store) CreateMedia(ctx context.Context, m *domain.Media) error {
	if strings.TrimSpace(m.Hash) == "" || strings.TrimSpace(m.StoragePath) == "" {
		return domain.NewValidationError("media", "媒体哈希与存储路径不能为空")
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	res, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO media (hash, filename, storage_path, mime_type, size_bytes, width, height, alt_text, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.Hash, m.Filename, m.StoragePath, m.MimeType, m.SizeBytes, m.Width, m.Height, m.AltText, formatTime(m.CreatedAt),
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	m.ID = id
	m.URL = "/uploads/" + strings.TrimLeft(m.StoragePath, "/")
	return nil
}

// GetMediaByID 按 ID 查询媒体记录。
func (s *Store) GetMediaByID(ctx context.Context, id int64) (*domain.Media, error) {
	return s.getMediaBy(ctx, "id = ?", id)
}

// GetMediaByHash 按完整 64 位 SHA-256 查询媒体记录（用于上传内容去重）。
func (s *Store) GetMediaByHash(ctx context.Context, hash string) (*domain.Media, error) {
	return s.getMediaBy(ctx, "hash = ?", hash)
}

func (s *Store) getMediaBy(ctx context.Context, cond string, arg any) (*domain.Media, error) {
	var m domain.Media
	var createdRaw any
	err := s.readDB.QueryRowContext(ctx,
		"SELECT id, hash, filename, storage_path, mime_type, size_bytes, width, height, alt_text, created_at FROM media WHERE "+cond,
		arg,
	).Scan(&m.ID, &m.Hash, &m.Filename, &m.StoragePath, &m.MimeType, &m.SizeBytes, &m.Width, &m.Height, &m.AltText, &createdRaw)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	m.CreatedAt = parseTime(createdRaw)
	m.URL = "/uploads/" + strings.TrimLeft(m.StoragePath, "/")
	return &m, nil
}

// GetMediaByStoragePaths 批量按存储相对路径查询媒体尺寸（供 Markdown 渲染自动补全 width/height 防 CLS）。
func (s *Store) GetMediaByStoragePaths(ctx context.Context, paths []string) (map[string]domain.Media, error) {
	out := make(map[string]domain.Media, len(paths))
	if len(paths) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(paths))
	args := make([]any, len(paths))
	for i, p := range paths {
		placeholders[i] = "?"
		args[i] = strings.TrimLeft(p, "/")
	}
	rows, err := s.readDB.QueryContext(ctx,
		"SELECT id, hash, filename, storage_path, mime_type, size_bytes, width, height, alt_text, created_at FROM media WHERE storage_path IN ("+strings.Join(placeholders, ",")+")",
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m domain.Media
		var createdRaw any
		if err := rows.Scan(&m.ID, &m.Hash, &m.Filename, &m.StoragePath, &m.MimeType, &m.SizeBytes, &m.Width, &m.Height, &m.AltText, &createdRaw); err != nil {
			return nil, err
		}
		m.CreatedAt = parseTime(createdRaw)
		m.URL = "/uploads/" + strings.TrimLeft(m.StoragePath, "/")
		out[m.StoragePath] = m
	}
	return out, rows.Err()
}

// ListMedia 分页查询媒体库列表（按创建时间倒序）。
func (s *Store) ListMedia(ctx context.Context, page, pageSize int) (*domain.PagedResult[domain.Media], error) {
	return s.ListMediaFiltered(ctx, "", "", page, pageSize)
}

const (
	mediaPredImage    = `mime_type LIKE 'image/%'`
	mediaPredVideo    = `mime_type LIKE 'video/%'`
	mediaPredAudio    = `mime_type LIKE 'audio/%'`
	mediaPredArchive  = `(lower(storage_path) LIKE '%.zip' OR lower(storage_path) LIKE '%.rar' OR lower(storage_path) LIKE '%.7z' OR lower(storage_path) LIKE '%.tar' OR lower(storage_path) LIKE '%.gz' OR lower(storage_path) LIKE '%.tgz' OR lower(storage_path) LIKE '%.bz2' OR lower(storage_path) LIKE '%.xz' OR lower(storage_path) LIKE '%.zst' OR lower(storage_path) LIKE '%.lz4' OR lower(storage_path) LIKE '%.cab')`
	mediaPredPackage  = `(lower(storage_path) LIKE '%.apk' OR lower(storage_path) LIKE '%.aab' OR lower(storage_path) LIKE '%.xapk' OR lower(storage_path) LIKE '%.apkm' OR lower(storage_path) LIKE '%.apks' OR lower(storage_path) LIKE '%.ipa' OR lower(storage_path) LIKE '%.jar' OR lower(storage_path) LIKE '%.war' OR lower(storage_path) LIKE '%.xpi' OR lower(storage_path) LIKE '%.vsix' OR lower(storage_path) LIKE '%.crx' OR lower(storage_path) LIKE '%.exe' OR lower(storage_path) LIKE '%.dll' OR lower(storage_path) LIKE '%.msi' OR lower(storage_path) LIKE '%.dmg' OR lower(storage_path) LIKE '%.pkg' OR lower(storage_path) LIKE '%.deb' OR lower(storage_path) LIKE '%.rpm' OR lower(storage_path) LIKE '%.appimage' OR lower(storage_path) LIKE '%.iso')`
	mediaPredDocument = `(lower(storage_path) LIKE '%.pdf' OR lower(storage_path) LIKE '%.doc' OR lower(storage_path) LIKE '%.docx' OR lower(storage_path) LIKE '%.xls' OR lower(storage_path) LIKE '%.xlsx' OR lower(storage_path) LIKE '%.ppt' OR lower(storage_path) LIKE '%.pptx' OR lower(storage_path) LIKE '%.odt' OR lower(storage_path) LIKE '%.ods' OR lower(storage_path) LIKE '%.odp' OR lower(storage_path) LIKE '%.wps' OR lower(storage_path) LIKE '%.et' OR lower(storage_path) LIKE '%.dps' OR lower(storage_path) LIKE '%.epub' OR lower(storage_path) LIKE '%.xmind' OR lower(storage_path) LIKE '%.rtf' OR lower(storage_path) LIKE '%.txt' OR lower(storage_path) LIKE '%.md' OR lower(storage_path) LIKE '%.markdown' OR lower(storage_path) LIKE '%.csv' OR lower(storage_path) LIKE '%.tsv' OR lower(storage_path) LIKE '%.log')`
)

// ListMediaFiltered 按分类（image/video/audio/archive/package/document/other）与关键词分页查询媒体资源。
func (s *Store) ListMediaFiltered(ctx context.Context, kind, keyword string, page, pageSize int) (*domain.PagedResult[domain.Media], error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 24
	}
	if pageSize > 100 {
		pageSize = 100
	}

	var (
		whereClauses []string
		args         []any
	)

	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "all":
	case "image":
		whereClauses = append(whereClauses, mediaPredImage)
	case "video":
		whereClauses = append(whereClauses, mediaPredVideo)
	case "audio":
		whereClauses = append(whereClauses, mediaPredAudio)
	case "archive":
		whereClauses = append(whereClauses, mediaPredArchive)
	case "package":
		whereClauses = append(whereClauses, mediaPredPackage)
	case "document":
		whereClauses = append(whereClauses, mediaPredDocument)
	case "other":
		whereClauses = append(whereClauses, "NOT ("+mediaPredImage+" OR "+mediaPredVideo+" OR "+mediaPredAudio+" OR "+mediaPredArchive+" OR "+mediaPredPackage+" OR "+mediaPredDocument+")")
	}

	if kw := strings.ToLower(strings.TrimSpace(keyword)); kw != "" {
		pat := "%" + escapeSQLLike(kw) + "%"
		whereClauses = append(whereClauses, `(lower(filename) LIKE ? ESCAPE '\' OR lower(alt_text) LIKE ? ESCAPE '\')`)
		args = append(args, pat, pat)
	}

	whereSQL := ""
	if len(whereClauses) > 0 {
		whereSQL = " WHERE " + strings.Join(whereClauses, " AND ")
	}

	var total int
	if err := s.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM media"+whereSQL, args...).Scan(&total); err != nil {
		return nil, err
	}

	queryArgs := append(append([]any(nil), args...), pageSize, (page-1)*pageSize)
	rows, err := s.readDB.QueryContext(ctx,
		"SELECT id, hash, filename, storage_path, mime_type, size_bytes, width, height, alt_text, created_at FROM media"+whereSQL+" ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?",
		queryArgs...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []domain.Media
	for rows.Next() {
		var m domain.Media
		var createdRaw any
		if err := rows.Scan(&m.ID, &m.Hash, &m.Filename, &m.StoragePath, &m.MimeType, &m.SizeBytes, &m.Width, &m.Height, &m.AltText, &createdRaw); err != nil {
			return nil, err
		}
		m.CreatedAt = parseTime(createdRaw)
		m.URL = "/uploads/" + strings.TrimLeft(m.StoragePath, "/")
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	return &domain.PagedResult[domain.Media]{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
	}, nil
}

func escapeSQLLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// CountMediaReferences 统计该媒体在文章、独立页、站点设置、友链与用户头像中的引用次数，用于安全删除提示。
func (s *Store) CountMediaReferences(ctx context.Context, mediaID int64, urlPath string) (int, error) {
	urlPath = strings.TrimSpace(urlPath)
	const jsonMatchExpr = `(json_valid(cover_images) AND EXISTS (SELECT 1 FROM json_each(cover_images) WHERE json_extract(value, '$.media_id') = ?))`
	var postCount, pageCount, settingCount, linkCount, userCount int
	if urlPath == "" {
		if err := s.readDB.QueryRowContext(ctx,
			"SELECT COUNT(1) FROM posts WHERE "+jsonMatchExpr,
			mediaID,
		).Scan(&postCount); err != nil {
			return 0, err
		}
		return postCount, nil
	}
	urlPattern := "%" + escapeSQLLike(urlPath) + "%"
	if err := s.readDB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM posts WHERE `+jsonMatchExpr+` OR cover_images LIKE ? ESCAPE '\' OR content_md LIKE ? ESCAPE '\'`,
		mediaID, urlPattern, urlPattern,
	).Scan(&postCount); err != nil {
		return 0, err
	}
	if err := s.readDB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM pages WHERE content_md LIKE ? ESCAPE '\'`,
		urlPattern,
	).Scan(&pageCount); err != nil {
		return 0, err
	}
	if err := s.readDB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM settings WHERE key IN ('site_logo','site_favicon','og_default_image','hero_image','author_avatar','author_cover') AND value LIKE ? ESCAPE '\'`,
		urlPattern,
	).Scan(&settingCount); err != nil {
		return 0, err
	}
	if err := s.readDB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM links WHERE avatar LIKE ? ESCAPE '\'`,
		urlPattern,
	).Scan(&linkCount); err != nil {
		return 0, err
	}
	if err := s.readDB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM users WHERE avatar LIKE ? ESCAPE '\'`,
		urlPattern,
	).Scan(&userCount); err != nil {
		return 0, err
	}
	return postCount + pageCount + settingCount + linkCount + userCount, nil
}

// UpdateMediaAltText 更新已上传媒体记录的替代文本 alt_text。
func (s *Store) UpdateMediaAltText(ctx context.Context, id int64, altText string) error {
	res, err := s.writeDB.ExecContext(ctx, "UPDATE media SET alt_text = ? WHERE id = ?", strings.TrimSpace(altText), id)
	if err != nil {
		return mapSQLiteErr(err)
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return domain.ErrNotFound
	}
	return err
}

// DeleteMedia 删除媒体数据库记录并返回被删实体（物理文件清理由 MediaManager 执行）。
func (s *Store) DeleteMedia(ctx context.Context, id int64) (*domain.Media, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var m domain.Media
	var createdRaw any
	err = tx.QueryRowContext(ctx,
		"SELECT id, hash, filename, storage_path, mime_type, size_bytes, width, height, alt_text, created_at FROM media WHERE id = ?",
		id,
	).Scan(&m.ID, &m.Hash, &m.Filename, &m.StoragePath, &m.MimeType, &m.SizeBytes, &m.Width, &m.Height, &m.AltText, &createdRaw)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	m.CreatedAt = parseTime(createdRaw)
	m.URL = "/uploads/" + strings.TrimLeft(m.StoragePath, "/")

	if _, err := tx.ExecContext(ctx, "DELETE FROM media WHERE id = ?", id); err != nil {
		return nil, mapSQLiteErr(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &m, nil
}

func preparePageForSave(page *domain.Page) error {
	page.Title = strings.TrimSpace(page.Title)
	if page.Title == "" {
		return domain.NewValidationError("title", "独立页标题不能为空")
	}
	page.Slug = strings.TrimSpace(page.Slug)
	if err := domain.ValidatePageSlug(page.Slug, "", ""); err != nil {
		return err
	}
	if page.Template == "" {
		page.Template = domain.PageTemplatePage
	}
	if !page.Template.IsValid() {
		return domain.NewValidationError("template", "非法的独立页模板类型")
	}
	if page.Status == "" {
		page.Status = domain.StatusDraft
	}
	if !page.Status.IsValid() {
		return domain.NewValidationError("status", "非法的独立页发布状态")
	}
	if page.TOC == nil {
		page.TOC = []domain.TOCItem{}
	}
	return nil
}

func scanPage(r rowScanner) (domain.Page, error) {
	var (
		p                            domain.Page
		tocRaw, tmpl, status         string
		showInNav                    int
		contentUpdRaw, createdRaw    any
		updatedRaw                   any
	)
	err := r.Scan(
		&p.ID, &p.Slug, &p.Title, &p.ContentMD, &p.ContentHTML, &tocRaw,
		&tmpl, &status, &p.SEOTitle, &p.SEODescription, &p.SortOrder, &showInNav,
		&contentUpdRaw, &createdRaw, &updatedRaw,
	)
	if err != nil {
		return domain.Page{}, err
	}
	p.Template = domain.PageTemplate(tmpl)
	p.Status = domain.PostStatus(status)
	p.ShowInNav = showInNav != 0
	p.ContentUpdatedAt = parseTime(contentUpdRaw)
	p.CreatedAt = parseTime(createdRaw)
	p.UpdatedAt = parseTime(updatedRaw)
	if strings.TrimSpace(tocRaw) != "" {
		_ = json.Unmarshal([]byte(tocRaw), &p.TOC)
	}
	if p.TOC == nil {
		p.TOC = []domain.TOCItem{}
	}
	return p, nil
}

func pageSubstantivelyChanged(oldPage, newPage *domain.Page) bool {
	return oldPage.Title != newPage.Title ||
		oldPage.Slug != newPage.Slug ||
		oldPage.ContentMD != newPage.ContentMD ||
		oldPage.SEOTitle != newPage.SEOTitle ||
		oldPage.SEODescription != newPage.SEODescription ||
		oldPage.Template != newPage.Template
}
