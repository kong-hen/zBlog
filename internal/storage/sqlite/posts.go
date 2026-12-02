package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"zblog/internal/domain"
)

const postSelectCols = `
	p.id, p.slug, p.title, p.content_md, p.content_html, p.toc_json,
	p.word_count, p.reading_time, p.summary, p.card_mode, p.cover_images,
	p.category_id, p.status, p.is_pinned, p.is_carousel, p.is_featured,
	p.seo_title, p.seo_description, p.views, p.likes,
	p.published_at, p.content_updated_at, p.created_at, p.updated_at`

// CreatePost 在单事务内插入文章、关联标签，并在发布态下清理同路径陈旧重定向。
func (s *Store) CreatePost(ctx context.Context, post *domain.Post, tagIDs []int64) error {
	if err := preparePostForSave(post); err != nil {
		return err
	}

	now := time.Now().UTC()
	if post.CreatedAt.IsZero() {
		post.CreatedAt = now
	}
	if post.UpdatedAt.IsZero() {
		post.UpdatedAt = now
	}
	if post.ContentUpdatedAt.IsZero() {
		post.ContentUpdatedAt = now
	}
	if post.Status == domain.StatusPublished && (post.PublishedAt == nil || post.PublishedAt.IsZero()) {
		t := now
		post.PublishedAt = &t
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO posts (
			slug, title, content_md, content_html, toc_json,
			word_count, reading_time, summary, card_mode, cover_images,
			category_id, status, is_pinned, is_carousel, is_featured,
			seo_title, seo_description, views, likes,
			published_at, content_updated_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		post.Slug, post.Title, post.ContentMD, post.ContentHTML, marshalJSONString(post.TOC, "[]"),
		post.WordCount, post.ReadingTime, post.Summary, string(post.CardMode), marshalJSONString(post.CoverImages, "[]"),
		nullableInt64(post.CategoryID), string(post.Status), boolToInt(post.IsPinned), boolToInt(post.IsCarousel), boolToInt(post.IsFeatured),
		post.SEOTitle, post.SEODescription, post.Views, post.Likes,
		formatTimePtr(post.PublishedAt), formatTime(post.ContentUpdatedAt), formatTime(post.CreatedAt), formatTime(post.UpdatedAt),
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	post.ID = id

	if err := replacePostTagsTx(ctx, tx, post.ID, tagIDs); err != nil {
		return err
	}

	// 若新发布文章占用了历史已废弃重定向源路径，清除该源映射避免冲突。
	if post.Status == domain.StatusPublished {
		if _, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE from_path = ?", post.URLPath()); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	return s.hydratePosts(ctx, []domain.Post{*post}, func(hydrated []domain.Post) {
		*post = hydrated[0]
	})
}

// UpdatePost 在单事务内更新文章与标签；若已发布文章修改 Slug，自动原子写入并扁平化 301 重定向，返回更新前的旧快照。
func (s *Store) UpdatePost(ctx context.Context, post *domain.Post, tagIDs []int64) (*domain.Post, error) {
	if post.ID <= 0 {
		return nil, domain.NewValidationError("id", "文章 ID 非法")
	}
	if err := preparePostForSave(post); err != nil {
		return nil, err
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	oldPost, err := getPostByIDTx(ctx, tx, post.ID)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	post.UpdatedAt = now
	if post.ContentUpdatedAt.IsZero() {
		post.ContentUpdatedAt = oldPost.ContentUpdatedAt
	}
	firstPublish := oldPost.Status != domain.StatusPublished && post.Status == domain.StatusPublished
	if (firstPublish || postSubstantivelyChanged(oldPost, post, tagIDs)) && (post.ContentUpdatedAt.IsZero() || post.ContentUpdatedAt.Equal(oldPost.ContentUpdatedAt)) {
		post.ContentUpdatedAt = now
	}
	if post.ContentUpdatedAt.IsZero() {
		post.ContentUpdatedAt = now
	}
	if post.Status == domain.StatusPublished && (post.PublishedAt == nil || post.PublishedAt.IsZero()) {
		if oldPost.PublishedAt != nil && !oldPost.PublishedAt.IsZero() {
			t := *oldPost.PublishedAt
			post.PublishedAt = &t
		} else {
			t := now
			post.PublishedAt = &t
		}
	}
	post.CreatedAt = oldPost.CreatedAt
	// 保留实时阅读量与点赞数，不因后台编辑表单回写而归零覆盖。
	post.Views = oldPost.Views
	post.Likes = oldPost.Likes

	_, err = tx.ExecContext(ctx, `
		UPDATE posts SET
			slug = ?, title = ?, content_md = ?, content_html = ?, toc_json = ?,
			word_count = ?, reading_time = ?, summary = ?, card_mode = ?, cover_images = ?,
			category_id = ?, status = ?, is_pinned = ?, is_carousel = ?, is_featured = ?,
			seo_title = ?, seo_description = ?, published_at = ?, content_updated_at = ?, updated_at = ?
		WHERE id = ?`,
		post.Slug, post.Title, post.ContentMD, post.ContentHTML, marshalJSONString(post.TOC, "[]"),
		post.WordCount, post.ReadingTime, post.Summary, string(post.CardMode), marshalJSONString(post.CoverImages, "[]"),
		nullableInt64(post.CategoryID), string(post.Status), boolToInt(post.IsPinned), boolToInt(post.IsCarousel), boolToInt(post.IsFeatured),
		post.SEOTitle, post.SEODescription, formatTimePtr(post.PublishedAt), formatTime(post.ContentUpdatedAt), formatTime(post.UpdatedAt),
		post.ID,
	)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}

	if err := replacePostTagsTx(ctx, tx, post.ID, tagIDs); err != nil {
		return nil, err
	}

	if post.Status == domain.StatusPublished {
		// 先清理目标路径可能存在的历史跳转，避免已发布/回退 Slug 的文章被旧跳转拦截或形成环路。
		if _, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE from_path = ?", post.URLPath()); err != nil {
			return nil, err
		}
		// 已发布文章改名时，在同一事务内自动写入 301 并执行链式扁平化与防环路处理。
		if oldPost.Status == domain.StatusPublished && oldPost.Slug != post.Slug {
			if err := upsertRedirectTx(ctx, tx, oldPost.URLPath(), post.URLPath(), 301); err != nil {
				return nil, err
			}
		}
	} else if oldPost.Status == domain.StatusPublished && post.Status == domain.StatusDraft {
		// 文章从已发布撤回为草稿时，同步清理指向该文章的历史重定向，避免悬空跳转目标。
		if _, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE to_path = ? OR to_path = ?", oldPost.URLPath(), post.URLPath()); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if err := s.hydratePosts(ctx, []domain.Post{*post}, func(hydrated []domain.Post) {
		*post = hydrated[0]
	}); err != nil {
		return nil, err
	}
	return oldPost, nil
}

// UpdatePostFlags 仅更新文章的置顶、首页轮播与首页推荐标志，保留正文、摘要、SEO、发布时间、content_updated_at 与计数不变。
func (s *Store) UpdatePostFlags(ctx context.Context, id int64, isPinned, isCarousel, isFeatured *bool) (*domain.Post, *domain.Post, error) {
	if id <= 0 {
		return nil, nil, domain.NewValidationError("id", "文章 ID 非法")
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	oldPost, err := getPostByIDTx(ctx, tx, id)
	if err != nil {
		return nil, nil, err
	}

	targetPinned := oldPost.IsPinned
	if isPinned != nil {
		targetPinned = *isPinned
	}
	targetCarousel := oldPost.IsCarousel
	if isCarousel != nil {
		targetCarousel = *isCarousel
	}
	targetFeatured := oldPost.IsFeatured
	if isFeatured != nil {
		targetFeatured = *isFeatured
	}

	updated := *oldPost
	if targetPinned != oldPost.IsPinned || targetCarousel != oldPost.IsCarousel || targetFeatured != oldPost.IsFeatured {
		now := time.Now().UTC()
		if _, err := tx.ExecContext(ctx, `
			UPDATE posts
			SET is_pinned = ?, is_carousel = ?, is_featured = ?, updated_at = ?
			WHERE id = ?`,
			boolToInt(targetPinned), boolToInt(targetCarousel), boolToInt(targetFeatured), formatTime(now), id,
		); err != nil {
			return nil, nil, mapSQLiteErr(err)
		}
		updated.IsPinned = targetPinned
		updated.IsCarousel = targetCarousel
		updated.IsFeatured = targetFeatured
		updated.UpdatedAt = now
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}

	if err := s.hydratePosts(ctx, []domain.Post{updated}, func(hydrated []domain.Post) {
		updated = hydrated[0]
	}); err != nil {
		return nil, nil, err
	}
	return oldPost, &updated, nil
}

// DeletePost 删除指定文章并返回删除前快照（外键级联清理 post_tags）。
func (s *Store) DeletePost(ctx context.Context, id int64) (*domain.Post, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	oldPost, err := getPostByIDTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM posts WHERE id = ?", id); err != nil {
		return nil, mapSQLiteErr(err)
	}
	// 同步清理关联评论，避免遗留孤儿评论记录。
	if _, err := tx.ExecContext(ctx, "DELETE FROM comments WHERE target_type = 'post' AND target_id = ?", id); err != nil {
		return nil, mapSQLiteErr(err)
	}
	// 同步清理指向被删文章路径的历史重定向，避免 301 跳转至 404。
	if _, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE to_path = ?", oldPost.URLPath()); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return oldPost, nil
}

// GetPostByID 按 ID 查询文章并加载所属分类与标签。
func (s *Store) GetPostByID(ctx context.Context, id int64) (*domain.Post, error) {
	row := s.readDB.QueryRowContext(ctx, "SELECT "+postSelectCols+" FROM posts p WHERE p.id = ?", id)
	post, err := scanPost(row)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	if err := s.hydratePosts(ctx, []domain.Post{post}, func(hydrated []domain.Post) {
		post = hydrated[0]
	}); err != nil {
		return nil, err
	}
	return &post, nil
}

// GetPostBySlug 按 Slug 查询文章并加载所属分类与标签。
func (s *Store) GetPostBySlug(ctx context.Context, slug string) (*domain.Post, error) {
	row := s.readDB.QueryRowContext(ctx, "SELECT "+postSelectCols+" FROM posts p WHERE p.slug = ?", slug)
	post, err := scanPost(row)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	if err := s.hydratePosts(ctx, []domain.Post{post}, func(hydrated []domain.Post) {
		post = hydrated[0]
	}); err != nil {
		return nil, err
	}
	return &post, nil
}

// ListPosts 按过滤条件分页查询文章列表。
func (s *Store) ListPosts(ctx context.Context, filter domain.PostFilter) (*domain.PagedResult[domain.Post], error) {
	page := filter.Page
	if page < 1 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = 10
	}
	if pageSize > 100 {
		pageSize = 100
	}

	var joins []string
	var where []string
	var args []any

	if filter.Status != "" {
		where = append(where, "p.status = ?")
		args = append(args, string(filter.Status))
	}
	if filter.CategoryID != nil {
		where = append(where, "(p.category_id = ? OR p.category_id IN (SELECT id FROM categories WHERE parent_id = ?))")
		args = append(args, *filter.CategoryID, *filter.CategoryID)
	}
	if slug := strings.TrimSpace(filter.CategorySlug); slug != "" {
		joins = append(joins, "JOIN categories c ON c.id = p.category_id LEFT JOIN categories pc ON pc.id = c.parent_id")
		where = append(where, "(c.slug = ? OR pc.slug = ?)")
		args = append(args, slug, slug)
	}
	if filter.TagID != nil {
		joins = append(joins, "JOIN post_tags pt ON pt.post_id = p.id")
		where = append(where, "pt.tag_id = ?")
		args = append(args, *filter.TagID)
	} else if strings.TrimSpace(filter.TagSlug) != "" {
		joins = append(joins, "JOIN post_tags pt ON pt.post_id = p.id JOIN tags t ON t.id = pt.tag_id")
		where = append(where, "t.slug = ?")
		args = append(args, strings.TrimSpace(filter.TagSlug))
	}
	if q := strings.TrimSpace(filter.Search); q != "" {
		like := "%" + escapeSQLLike(q) + "%"
		where = append(where, `(p.title LIKE ? ESCAPE '\' OR p.slug LIKE ? ESCAPE '\' OR p.summary LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like)
	}

	joinClause := ""
	if len(joins) > 0 {
		joinClause = " " + strings.Join(joins, " ")
	}
	whereClause := ""
	if len(where) > 0 {
		whereClause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	countSQL := "SELECT COUNT(DISTINCT p.id) FROM posts p" + joinClause + whereClause
	if err := s.readDB.QueryRowContext(ctx, countSQL, args...).Scan(&total); err != nil {
		return nil, err
	}

	orderClause := " ORDER BY COALESCE(p.published_at, p.created_at) DESC, p.id DESC"
	if filter.PinnedFirst {
		orderClause = " ORDER BY p.is_pinned DESC, COALESCE(p.published_at, p.created_at) DESC, p.id DESC"
	}

	offset := (page - 1) * pageSize
	queryArgs := append(append([]any{}, args...), pageSize, offset)
	querySQL := "SELECT DISTINCT " + postSelectCols + " FROM posts p" + joinClause + whereClause + orderClause + " LIMIT ? OFFSET ?"

	rows, err := s.readDB.QueryContext(ctx, querySQL, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	posts, err := scanPosts(rows)
	if err != nil {
		return nil, err
	}
	if err := s.hydratePosts(ctx, posts, func(hydrated []domain.Post) {
		posts = hydrated
	}); err != nil {
		return nil, err
	}

	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	return &domain.PagedResult[domain.Post]{
		Items:      posts,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
	}, nil
}

// ListAllPublishedPosts 一次性读取全部已发布文章（按置顶与发布时间倒序）并批量水合分类与标签，供 SSG 构建高速使用。
func (s *Store) ListAllPublishedPosts(ctx context.Context) ([]domain.Post, error) {
	rows, err := s.readDB.QueryContext(ctx,
		"SELECT "+postSelectCols+" FROM posts p WHERE p.status = 'published' ORDER BY p.is_pinned DESC, p.published_at DESC, p.id DESC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	posts, err := scanPosts(rows)
	if err != nil {
		return nil, err
	}
	if err := s.hydratePosts(ctx, posts, func(hydrated []domain.Post) {
		posts = hydrated
	}); err != nil {
		return nil, err
	}
	return posts, nil
}

// ListHotPosts 按阅读量降序返回热门已发布文章。
func (s *Store) ListHotPosts(ctx context.Context, limit int) ([]domain.Post, error) {
	if limit <= 0 {
		limit = 5
	}
	rows, err := s.readDB.QueryContext(ctx,
		"SELECT "+postSelectCols+" FROM posts p WHERE p.status = 'published' ORDER BY p.views DESC, p.published_at DESC, p.id DESC LIMIT ?",
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	posts, err := scanPosts(rows)
	if err != nil {
		return nil, err
	}
	if err := s.hydratePosts(ctx, posts, func(hydrated []domain.Post) {
		posts = hydrated
	}); err != nil {
		return nil, err
	}
	return posts, nil
}

// GetAdjacentPosts 按发布时间顺序查询指定已发布文章的上一篇（更早）与下一篇（更新）。
func (s *Store) GetAdjacentPosts(ctx context.Context, postID int64) (*domain.Post, *domain.Post, error) {
	var rawPub any
	err := s.readDB.QueryRowContext(ctx,
		"SELECT published_at FROM posts WHERE id = ? AND status = 'published'",
		postID,
	).Scan(&rawPub)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	pub := parseTimePtr(rawPub)
	if pub == nil {
		return nil, nil, nil
	}
	pubStr := formatTime(*pub)

	var prevPost, nextPost *domain.Post
	prevRow := s.readDB.QueryRowContext(ctx,
		"SELECT "+postSelectCols+" FROM posts p WHERE p.status = 'published' AND (p.published_at < ? OR (p.published_at = ? AND p.id < ?)) ORDER BY p.published_at DESC, p.id DESC LIMIT 1",
		pubStr, pubStr, postID,
	)
	if p, err := scanPost(prevRow); err == nil {
		prevPost = &p
	} else if err != sql.ErrNoRows {
		return nil, nil, err
	}

	nextRow := s.readDB.QueryRowContext(ctx,
		"SELECT "+postSelectCols+" FROM posts p WHERE p.status = 'published' AND (p.published_at > ? OR (p.published_at = ? AND p.id > ?)) ORDER BY p.published_at ASC, p.id ASC LIMIT 1",
		pubStr, pubStr, postID,
	)
	if p, err := scanPost(nextRow); err == nil {
		nextPost = &p
	} else if err != sql.ErrNoRows {
		return nil, nil, err
	}
	return prevPost, nextPost, nil
}

// ListRelatedPosts 基于共享标签权重（×3）、精确同分类（+2）与同顶级根分类（+1）查询相关推荐文章。
func (s *Store) ListRelatedPosts(ctx context.Context, postID int64, limit int) ([]domain.Post, error) {
	if limit <= 0 {
		limit = 4
	}
	var catID, rootCatID sql.NullInt64
	if err := s.readDB.QueryRowContext(ctx, `
		SELECT p.category_id, COALESCE(c.parent_id, c.id)
		FROM posts p
		LEFT JOIN categories c ON c.id = p.category_id
		WHERE p.id = ?`, postID).Scan(&catID, &rootCatID); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT `+postSelectCols+`
		FROM posts p
		LEFT JOIN categories cp ON cp.id = p.category_id
		LEFT JOIN (
			SELECT pt2.post_id, COUNT(*) AS shared_tags
			FROM post_tags pt1
			JOIN post_tags pt2 ON pt1.tag_id = pt2.tag_id
			WHERE pt1.post_id = ? AND pt2.post_id != ?
			GROUP BY pt2.post_id
		) st ON st.post_id = p.id
		WHERE p.status = 'published' AND p.id != ?
		  AND (COALESCE(st.shared_tags, 0) > 0 OR (? IS NOT NULL AND COALESCE(cp.parent_id, cp.id) = ?))
		ORDER BY (
			COALESCE(st.shared_tags, 0) * 3
			+ CASE
				WHEN ? IS NOT NULL AND p.category_id = ? THEN 2
				WHEN ? IS NOT NULL AND COALESCE(cp.parent_id, cp.id) = ? THEN 1
				ELSE 0
			END
		) DESC, p.published_at DESC, p.id DESC
		LIMIT ?`,
		postID, postID, postID,
		rootCatID, rootCatID,
		catID, catID, rootCatID, rootCatID,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	posts, err := scanPosts(rows)
	if err != nil {
		return nil, err
	}
	if err := s.hydratePosts(ctx, posts, func(hydrated []domain.Post) {
		posts = hydrated
	}); err != nil {
		return nil, err
	}
	return posts, nil
}

// FlushPostCounts 批量刷盘文章阅读量与点赞增量；严格禁止修改 content_updated_at 与 updated_at。
func (s *Store) FlushPostCounts(ctx context.Context, deltas []domain.PostCounts) error {
	if len(deltas) == 0 {
		return nil
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, "UPDATE posts SET views = views + ?, likes = likes + ? WHERE id = ? AND status = 'published'")
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, d := range deltas {
		if d.PostID <= 0 || (d.Views == 0 && d.Likes == 0) {
			continue
		}
		if _, err := stmt.ExecContext(ctx, d.Views, d.Likes, d.PostID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetPostCounts 批量读取指定文章集合的当前阅读量与点赞数。
func (s *Store) GetPostCounts(ctx context.Context, postIDs []int64) (map[int64]domain.PostCounts, error) {
	out := make(map[int64]domain.PostCounts, len(postIDs))
	if len(postIDs) == 0 {
		return out, nil
	}
	placeholders, args := buildInt64InClause(postIDs)
	rows, err := s.readDB.QueryContext(ctx,
		"SELECT id, views, likes FROM posts WHERE status = 'published' AND id IN ("+placeholders+")",
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var c domain.PostCounts
		if err := rows.Scan(&c.PostID, &c.Views, &c.Likes); err != nil {
			return nil, err
		}
		out[c.PostID] = c
	}
	return out, rows.Err()
}

func preparePostForSave(post *domain.Post) error {
	post.Title = strings.TrimSpace(post.Title)
	if post.Title == "" {
		return domain.NewValidationError("title", "文章标题不能为空")
	}
	post.Slug = strings.TrimSpace(post.Slug)
	if err := domain.ValidatePostSlug(post.Slug); err != nil {
		return err
	}
	if post.CardMode == "" {
		post.CardMode = domain.CardModeDefault
	}
	if !post.CardMode.IsValid() {
		return domain.NewValidationError("card_mode", "非法的文章卡片模式")
	}
	if post.Status == "" {
		post.Status = domain.StatusDraft
	}
	if !post.Status.IsValid() {
		return domain.NewValidationError("status", "非法的文章发布状态")
	}
	if post.CategoryID != nil && *post.CategoryID <= 0 {
		post.CategoryID = nil
	}
	// 先过滤空白 URL 项，校验地址合法性，再最多保留 3 张有效封面，防止空条目挤占三图模式名额。
	cleanedCovers := make([]domain.CoverImage, 0, 3)
	for _, c := range post.CoverImages {
		u := strings.TrimSpace(c.URL)
		if u == "" {
			continue
		}
		if err := domain.ValidateMediaOrHTTPURL("cover_images", u); err != nil {
			return err
		}
		c.URL = u
		c.Alt = strings.TrimSpace(c.Alt)
		cleanedCovers = append(cleanedCovers, c)
		if len(cleanedCovers) == 3 {
			break
		}
	}
	post.CoverImages = cleanedCovers
	if post.TOC == nil {
		post.TOC = []domain.TOCItem{}
	}
	if post.ReadingTime < 1 {
		post.ReadingTime = 1
	}
	return nil
}

func replacePostTagsTx(ctx context.Context, tx *sql.Tx, postID int64, tagIDs []int64) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM post_tags WHERE post_id = ?", postID); err != nil {
		return err
	}
	if len(tagIDs) == 0 {
		return nil
	}
	seen := make(map[int64]struct{}, len(tagIDs))
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO post_tags (post_id, tag_id) VALUES (?, ?)")
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, tid := range tagIDs {
		if tid <= 0 {
			continue
		}
		if _, dup := seen[tid]; dup {
			continue
		}
		seen[tid] = struct{}{}
		if _, err := stmt.ExecContext(ctx, postID, tid); err != nil {
			return mapSQLiteErr(err)
		}
	}
	return nil
}

func getPostByIDTx(ctx context.Context, tx *sql.Tx, id int64) (*domain.Post, error) {
	row := tx.QueryRowContext(ctx, "SELECT "+postSelectCols+" FROM posts p WHERE p.id = ?", id)
	post, err := scanPost(row)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	// 在写事务内加载已有标签以便调用方对比变更前后快照。
	rows, err := tx.QueryContext(ctx, `
		SELECT t.id, t.name, t.slug, t.created_at
		FROM tags t
		JOIN post_tags pt ON pt.tag_id = t.id
		WHERE pt.post_id = ?
		ORDER BY t.name ASC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var tag domain.Tag
		var createdRaw any
		if err := rows.Scan(&tag.ID, &tag.Name, &tag.Slug, &createdRaw); err != nil {
			return nil, err
		}
		tag.CreatedAt = parseTime(createdRaw)
		post.Tags = append(post.Tags, tag)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &post, nil
}

func (s *Store) hydratePosts(ctx context.Context, posts []domain.Post, apply func([]domain.Post)) error {
	if len(posts) == 0 {
		return nil
	}

	postIDs := make([]int64, 0, len(posts))
	catIDSet := make(map[int64]struct{})
	var catIDs []int64
	for _, p := range posts {
		postIDs = append(postIDs, p.ID)
		if p.CategoryID != nil && *p.CategoryID > 0 {
			if _, ok := catIDSet[*p.CategoryID]; !ok {
				catIDSet[*p.CategoryID] = struct{}{}
				catIDs = append(catIDs, *p.CategoryID)
			}
		}
	}

	catMap := make(map[int64]domain.Category, len(catIDs))
	if len(catIDs) > 0 {
		placeholders, args := buildInt64InClause(catIDs)
		rows, err := s.readDB.QueryContext(ctx,
			`SELECT c.id, c.parent_id, c.name, c.slug, c.description, c.sort_order, c.created_at,
			        pc.id, pc.name, pc.slug, pc.description, pc.sort_order, pc.created_at
			 FROM categories c
			 LEFT JOIN categories pc ON pc.id = c.parent_id
			 WHERE c.id IN (`+placeholders+`)`,
			args...,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				c                                               domain.Category
				cParentID                                       sql.NullInt64
				cCreatedRaw                                     any
				pcID, pcSort                                    sql.NullInt64
				pcName, pcSlug, pcDesc                          sql.NullString
				pcCreatedRaw                                    any
			)
			if err := rows.Scan(
				&c.ID, &cParentID, &c.Name, &c.Slug, &c.Description, &c.SortOrder, &cCreatedRaw,
				&pcID, &pcName, &pcSlug, &pcDesc, &pcSort, &pcCreatedRaw,
			); err != nil {
				return err
			}
			if cParentID.Valid && cParentID.Int64 > 0 {
				pid := cParentID.Int64
				c.ParentID = &pid
			}
			c.CreatedAt = parseTime(cCreatedRaw)
			if pcID.Valid && pcID.Int64 > 0 {
				c.Parent = &domain.Category{
					ID:          pcID.Int64,
					Name:        pcName.String,
					Slug:        pcSlug.String,
					Description: pcDesc.String,
					SortOrder:   int(pcSort.Int64),
					CreatedAt:   parseTime(pcCreatedRaw),
				}
			}
			catMap[c.ID] = c
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}

	tagMap := make(map[int64][]domain.Tag, len(postIDs))
	placeholders, args := buildInt64InClause(postIDs)
	tagRows, err := s.readDB.QueryContext(ctx,
		"SELECT pt.post_id, t.id, t.name, t.slug, t.created_at FROM post_tags pt JOIN tags t ON t.id = pt.tag_id WHERE pt.post_id IN ("+placeholders+") ORDER BY t.name ASC",
		args...,
	)
	if err != nil {
		return err
	}
	defer tagRows.Close()
	for tagRows.Next() {
		var pid int64
		var t domain.Tag
		var createdRaw any
		if err := tagRows.Scan(&pid, &t.ID, &t.Name, &t.Slug, &createdRaw); err != nil {
			return err
		}
		t.CreatedAt = parseTime(createdRaw)
		tagMap[pid] = append(tagMap[pid], t)
	}
	if err := tagRows.Err(); err != nil {
		return err
	}

	for i := range posts {
		if posts[i].CategoryID != nil {
			if c, ok := catMap[*posts[i].CategoryID]; ok {
				cp := c
				posts[i].Category = &cp
			}
		}
		if tags, ok := tagMap[posts[i].ID]; ok {
			posts[i].Tags = tags
		} else {
			posts[i].Tags = []domain.Tag{}
		}
	}
	apply(posts)
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanPost(r rowScanner) (domain.Post, error) {
	var (
		p                            domain.Post
		tocRaw, coversRaw            string
		cardMode, status             string
		catID                        sql.NullInt64
		pinned, carousel, featured   int
		pubRaw, contentUpdRaw        any
		createdRaw, updatedRaw       any
	)
	err := r.Scan(
		&p.ID, &p.Slug, &p.Title, &p.ContentMD, &p.ContentHTML, &tocRaw,
		&p.WordCount, &p.ReadingTime, &p.Summary, &cardMode, &coversRaw,
		&catID, &status, &pinned, &carousel, &featured,
		&p.SEOTitle, &p.SEODescription, &p.Views, &p.Likes,
		&pubRaw, &contentUpdRaw, &createdRaw, &updatedRaw,
	)
	if err != nil {
		return domain.Post{}, err
	}
	p.CardMode = domain.CardMode(cardMode)
	p.Status = domain.PostStatus(status)
	p.IsPinned = pinned != 0
	p.IsCarousel = carousel != 0
	p.IsFeatured = featured != 0
	if catID.Valid {
		v := catID.Int64
		p.CategoryID = &v
	}
	p.PublishedAt = parseTimePtr(pubRaw)
	p.ContentUpdatedAt = parseTime(contentUpdRaw)
	p.CreatedAt = parseTime(createdRaw)
	p.UpdatedAt = parseTime(updatedRaw)

	if strings.TrimSpace(tocRaw) != "" {
		_ = json.Unmarshal([]byte(tocRaw), &p.TOC)
	}
	if p.TOC == nil {
		p.TOC = []domain.TOCItem{}
	}
	if strings.TrimSpace(coversRaw) != "" {
		_ = json.Unmarshal([]byte(coversRaw), &p.CoverImages)
	}
	if p.CoverImages == nil {
		p.CoverImages = []domain.CoverImage{}
	}
	return p, nil
}

func scanPosts(rows *sql.Rows) ([]domain.Post, error) {
	var out []domain.Post
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			return nil, fmt.Errorf("扫描文章行失败: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func nullableInt64(v *int64) any {
	if v == nil || *v <= 0 {
		return nil
	}
	return *v
}

func buildInt64InClause(ids []int64) (string, []any) {
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	return strings.Join(placeholders, ","), args
}

func postSubstantivelyChanged(oldPost, newPost *domain.Post, newTagIDs []int64) bool {
	if oldPost.Title != newPost.Title ||
		oldPost.ContentMD != newPost.ContentMD ||
		oldPost.Summary != newPost.Summary ||
		oldPost.SEOTitle != newPost.SEOTitle ||
		oldPost.SEODescription != newPost.SEODescription ||
		oldPost.Slug != newPost.Slug {
		return true
	}
	if !equalInt64Ptr(oldPost.CategoryID, newPost.CategoryID) {
		return true
	}
	if marshalJSONString(oldPost.CoverImages, "[]") != marshalJSONString(newPost.CoverImages, "[]") {
		return true
	}
	oldSet := make(map[int64]struct{}, len(oldPost.Tags))
	for _, t := range oldPost.Tags {
		oldSet[t.ID] = struct{}{}
	}
	newSet := make(map[int64]struct{}, len(newTagIDs))
	for _, id := range newTagIDs {
		if id > 0 {
			newSet[id] = struct{}{}
		}
	}
	if len(oldSet) != len(newSet) {
		return true
	}
	for id := range oldSet {
		if _, ok := newSet[id]; !ok {
			return true
		}
	}
	return false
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
