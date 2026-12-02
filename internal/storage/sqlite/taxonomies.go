package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"zblog/internal/domain"
)

// CreateCategory 创建文章分类（支持一级分类或挂载在一级分类下的二级子分类）。
func (s *Store) CreateCategory(ctx context.Context, cat *domain.Category) error {
	cat.Name = strings.TrimSpace(cat.Name)
	cat.Slug = strings.TrimSpace(cat.Slug)
	if cat.Name == "" {
		return domain.NewValidationError("name", "分类名称不能为空")
	}
	if err := domain.ValidateSlug(cat.Slug); err != nil {
		return err
	}
	if cat.ParentID != nil && *cat.ParentID <= 0 {
		cat.ParentID = nil
	}
	if cat.CreatedAt.IsZero() {
		cat.CreatedAt = time.Now().UTC()
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if cat.ParentID != nil {
		if err := validateCategoryParentTx(ctx, tx, 0, *cat.ParentID); err != nil {
			return err
		}
	}

	res, err := tx.ExecContext(ctx,
		"INSERT INTO categories (parent_id, name, slug, description, sort_order, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		nullableInt64(cat.ParentID), cat.Name, cat.Slug, strings.TrimSpace(cat.Description), cat.SortOrder, formatTime(cat.CreatedAt),
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	cat.ID = id
	return nil
}

// UpdateCategory 更新分类父级、名称、Slug、描述与排序值（严格限制最多两级且已有子分类不可降级）。
func (s *Store) UpdateCategory(ctx context.Context, cat *domain.Category) error {
	if cat.ID <= 0 {
		return domain.NewValidationError("id", "分类 ID 非法")
	}
	cat.Name = strings.TrimSpace(cat.Name)
	cat.Slug = strings.TrimSpace(cat.Slug)
	if cat.Name == "" {
		return domain.NewValidationError("name", "分类名称不能为空")
	}
	if err := domain.ValidateSlug(cat.Slug); err != nil {
		return err
	}
	if cat.ParentID != nil && *cat.ParentID <= 0 {
		cat.ParentID = nil
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(1) FROM categories WHERE id = ?", cat.ID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return domain.ErrNotFound
	}

	if cat.ParentID != nil {
		if err := validateCategoryParentTx(ctx, tx, cat.ID, *cat.ParentID); err != nil {
			return err
		}
		var childCount int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(1) FROM categories WHERE parent_id = ?", cat.ID).Scan(&childCount); err != nil {
			return err
		}
		if childCount > 0 {
			return domain.NewValidationError("parent_id", "该分类下已存在子分类，请先移出或删除子分类后再变更父分类")
		}
	}

	res, err := tx.ExecContext(ctx,
		"UPDATE categories SET parent_id = ?, name = ?, slug = ?, description = ?, sort_order = ? WHERE id = ?",
		nullableInt64(cat.ParentID), cat.Name, cat.Slug, strings.TrimSpace(cat.Description), cat.SortOrder, cat.ID,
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
	return tx.Commit()
}

func validateCategoryParentTx(ctx context.Context, tx *sql.Tx, selfID, parentID int64) error {
	if selfID > 0 && parentID == selfID {
		return domain.NewValidationError("parent_id", "不能将分类自身设为父分类")
	}
	var grandParent sql.NullInt64
	err := tx.QueryRowContext(ctx, "SELECT parent_id FROM categories WHERE id = ?", parentID).Scan(&grandParent)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NewValidationError("parent_id", "指定的父分类不存在")
	}
	if err != nil {
		return err
	}
	if grandParent.Valid && grandParent.Int64 > 0 {
		return domain.NewValidationError("parent_id", "仅支持二级子分类，不能挂载在二级分类下")
	}
	return nil
}

// DeleteCategory 删除分类（外键 ON DELETE SET NULL 自动提升子分类为一级并置空直属文章分类）。
func (s *Store) DeleteCategory(ctx context.Context, id int64) error {
	res, err := s.writeDB.ExecContext(ctx, "DELETE FROM categories WHERE id = ?", id)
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

// GetCategoryByID 按 ID 查询分类（含父分类摘要、子分类列表与聚合文章数）。
func (s *Store) GetCategoryByID(ctx context.Context, id int64) (*domain.Category, error) {
	cats, err := s.ListCategories(ctx)
	if err != nil {
		return nil, err
	}
	for i := range cats {
		if cats[i].ID == id {
			c := cats[i]
			return &c, nil
		}
	}
	return nil, domain.ErrNotFound
}

// ListCategories 按树形前序（一级分类及其子分类各自按 sort_order ASC, id ASC）返回全部分类及文章统计。
func (s *Store) ListCategories(ctx context.Context) ([]domain.Category, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT c.id, c.parent_id, c.name, c.slug, c.description, c.sort_order, c.created_at,
		       COUNT(p.id) AS direct_post_count
		FROM categories c
		LEFT JOIN posts p ON p.category_id = c.id AND p.status = 'published'
		GROUP BY c.id
		ORDER BY c.sort_order ASC, c.id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var raw []domain.Category
	for rows.Next() {
		var (
			c          domain.Category
			parentID   sql.NullInt64
			createdRaw any
		)
		if err := rows.Scan(&c.ID, &parentID, &c.Name, &c.Slug, &c.Description, &c.SortOrder, &createdRaw, &c.DirectPostCount); err != nil {
			return nil, err
		}
		if parentID.Valid && parentID.Int64 > 0 {
			pid := parentID.Int64
			c.ParentID = &pid
		}
		c.PostCount = c.DirectPostCount
		c.CreatedAt = parseTime(createdRaw)
		raw = append(raw, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return assembleCategoryHierarchy(raw), nil
}

// assembleCategoryHierarchy 将扁平分类集合装配为「一级分类紧随其二级子分类」的前序树形列表，
// 汇总父分类聚合文章数，并严格避免 Parent/Children 指针交叉形成 JSON 循环引用。
func assembleCategoryHierarchy(raw []domain.Category) []domain.Category {
	if len(raw) == 0 {
		return nil
	}
	byID := make(map[int64]domain.Category, len(raw))
	for _, c := range raw {
		byID[c.ID] = c
	}

	var roots []domain.Category
	childrenByParent := make(map[int64][]domain.Category)
	for _, c := range raw {
		if c.ParentID != nil && *c.ParentID > 0 && *c.ParentID != c.ID {
			if p, ok := byID[*c.ParentID]; ok && (p.ParentID == nil || *p.ParentID <= 0) {
				childrenByParent[*c.ParentID] = append(childrenByParent[*c.ParentID], c)
				continue
			}
			// 孤儿节点或超过两级/自引用的脏数据兜底视为一级分类。
			c.ParentID = nil
		} else if c.ParentID != nil {
			c.ParentID = nil
		}
		roots = append(roots, c)
	}

	out := make([]domain.Category, 0, len(raw))
	emitted := make(map[int64]bool, len(raw))
	for _, root := range roots {
		kids := childrenByParent[root.ID]
		sumChildPosts := 0
		for i := range kids {
			kids[i].PostCount = kids[i].DirectPostCount
			kids[i].Parent = nil
			kids[i].Children = nil
			sumChildPosts += kids[i].DirectPostCount
		}
		root.ChildCount = len(kids)
		root.PostCount = root.DirectPostCount + sumChildPosts
		if len(kids) > 0 {
			root.Children = append([]domain.Category(nil), kids...)
		}

		// 构造轻量父级摘要供子分类展示，不携带 Parent/Children 以防序列化循环。
		parentSummary := root
		parentSummary.Parent = nil
		parentSummary.Children = nil

		out = append(out, root)
		emitted[root.ID] = true
		for _, kid := range kids {
			pCopy := parentSummary
			kid.Parent = &pCopy
			kid.Children = nil
			out = append(out, kid)
			emitted[kid.ID] = true
		}
	}

	// 兜底输出因环路或畸形父子引用未被主循环遍历到的节点，避免分类静默丢失。
	if len(emitted) < len(raw) {
		for _, c := range raw {
			if emitted[c.ID] {
				continue
			}
			c.ParentID = nil
			c.Parent = nil
			c.Children = nil
			c.ChildCount = 0
			c.PostCount = c.DirectPostCount
			out = append(out, c)
			emitted[c.ID] = true
		}
	}
	return out
}

// UpsertTagByName 按名称或 Slug 复用已有标签，不存在时创建新标签。
func (s *Store) UpsertTagByName(ctx context.Context, name, slug string) (*domain.Tag, error) {
	name = strings.TrimSpace(name)
	slug = strings.TrimSpace(slug)
	if name == "" {
		return nil, domain.NewValidationError("name", "标签名称不能为空")
	}
	if err := domain.ValidateSlug(slug); err != nil {
		return nil, err
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var tag domain.Tag
	var createdRaw any
	err = tx.QueryRowContext(ctx,
		"SELECT id, name, slug, created_at FROM tags WHERE LOWER(name) = LOWER(?) OR slug = ? LIMIT 1",
		name, slug,
	).Scan(&tag.ID, &tag.Name, &tag.Slug, &createdRaw)
	if err == nil {
		tag.CreatedAt = parseTime(createdRaw)
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return &tag, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, mapSQLiteErr(err)
	}

	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx,
		"INSERT INTO tags (name, slug, created_at) VALUES (?, ?, ?)",
		name, slug, formatTime(now),
	)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &domain.Tag{
		ID:        id,
		Name:      name,
		Slug:      slug,
		CreatedAt: now,
	}, nil
}

// UpdateTag 更新标签名称与 Slug。
func (s *Store) UpdateTag(ctx context.Context, tag *domain.Tag) error {
	if tag.ID <= 0 {
		return domain.NewValidationError("id", "标签 ID 非法")
	}
	tag.Name = strings.TrimSpace(tag.Name)
	tag.Slug = strings.TrimSpace(tag.Slug)
	if tag.Name == "" {
		return domain.NewValidationError("name", "标签名称不能为空")
	}
	if err := domain.ValidateSlug(tag.Slug); err != nil {
		return err
	}

	res, err := s.writeDB.ExecContext(ctx,
		"UPDATE tags SET name = ?, slug = ? WHERE id = ?",
		tag.Name, tag.Slug, tag.ID,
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

// DeleteTag 删除标签（外键级联清理 post_tags）。
func (s *Store) DeleteTag(ctx context.Context, id int64) error {
	res, err := s.writeDB.ExecContext(ctx, "DELETE FROM tags WHERE id = ?", id)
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

// CleanUnusedTags 清理未关联任何文章的孤立标签，返回清理数量。
func (s *Store) CleanUnusedTags(ctx context.Context) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx,
		"DELETE FROM tags WHERE id NOT IN (SELECT DISTINCT tag_id FROM post_tags)",
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ListTags 返回全部标签及其关联的已发布文章数。
func (s *Store) ListTags(ctx context.Context) ([]domain.Tag, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT t.id, t.name, t.slug, t.created_at,
		       COUNT(p.id) AS post_count
		FROM tags t
		LEFT JOIN post_tags pt ON pt.tag_id = t.id
		LEFT JOIN posts p ON p.id = pt.post_id AND p.status = 'published'
		GROUP BY t.id
		ORDER BY post_count DESC, t.name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Tag
	for rows.Next() {
		var tag domain.Tag
		var createdRaw any
		if err := rows.Scan(&tag.ID, &tag.Name, &tag.Slug, &createdRaw, &tag.PostCount); err != nil {
			return nil, err
		}
		tag.CreatedAt = parseTime(createdRaw)
		out = append(out, tag)
	}
	return out, rows.Err()
}

// ListTopTags 按关联已发布文章数降序返回前 limit 个标签（供侧栏标签云与 AI SEO 优先复用）。
func (s *Store) ListTopTags(ctx context.Context, limit int) ([]domain.Tag, error) {
	if limit <= 0 {
		limit = 30
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT t.id, t.name, t.slug, t.created_at,
		       COUNT(p.id) AS post_count
		FROM tags t
		LEFT JOIN post_tags pt ON pt.tag_id = t.id
		LEFT JOIN posts p ON p.id = pt.post_id AND p.status = 'published'
		GROUP BY t.id
		ORDER BY post_count DESC, t.name ASC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Tag
	for rows.Next() {
		var tag domain.Tag
		var createdRaw any
		if err := rows.Scan(&tag.ID, &tag.Name, &tag.Slug, &createdRaw, &tag.PostCount); err != nil {
			return nil, err
		}
		tag.CreatedAt = parseTime(createdRaw)
		out = append(out, tag)
	}
	return out, rows.Err()
}
