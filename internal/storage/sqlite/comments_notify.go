package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"zblog/internal/domain"
)

const commentAdminSelect = `
	c.id, c.target_type, c.target_id,
	COALESCE(p.title, pg.title, '') AS target_title,
	COALESCE(p.slug, pg.slug, '')   AS target_slug,
	c.parent_id, c.root_id,
	c.user_id, c.author_name, c.author_email, c.author_email_hash, c.author_url, c.author_avatar,
	c.is_admin, c.content_raw, c.content_html, c.status,
	c.ip_hash, c.user_agent,
	COALESCE(pc.author_name, '') AS reply_to_author,
	c.created_at
`

const commentAdminFrom = `
FROM comments c
LEFT JOIN posts    p  ON c.target_type = 'post' AND c.target_id = p.id
LEFT JOIN pages    pg ON c.target_type = 'page' AND c.target_id = pg.id
LEFT JOIN comments pc ON c.parent_id = pc.id
`

// CreateComment 写入一条内置评论记录并回填自增 ID 与创建时间。
func (s *Store) CreateComment(ctx context.Context, c *domain.Comment) error {
	if c == nil {
		return domain.NewValidationError("comment", "评论对象不能为空")
	}
	if c.TargetType == "" {
		c.TargetType = domain.CommentTargetPost
	}
	if err := domain.ValidateCommentTargetType(c.TargetType); err != nil {
		return err
	}
	if c.TargetID <= 0 {
		return domain.NewValidationError("target_id", "评论目标 ID 必须大于 0")
	}
	c.AuthorName = strings.TrimSpace(c.AuthorName)
	if c.AuthorName == "" {
		return domain.NewValidationError("author_name", "评论者昵称不能为空")
	}
	c.ContentRaw = strings.TrimSpace(c.ContentRaw)
	if c.ContentRaw == "" {
		return domain.NewValidationError("content_raw", "评论内容不能为空")
	}
	if c.Status == "" {
		c.Status = domain.CommentStatusApproved
	}
	if err := domain.ValidateCommentStatus(c.Status); err != nil {
		return err
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	} else {
		c.CreatedAt = c.CreatedAt.UTC()
	}

	var parentVal any
	if c.ParentID != nil && *c.ParentID > 0 {
		parentVal = *c.ParentID
	} else {
		c.ParentID = nil
	}

	var userVal any
	if c.UserID != nil && *c.UserID > 0 {
		userVal = *c.UserID
	} else {
		c.UserID = nil
	}
	c.AuthorAvatar = strings.TrimSpace(c.AuthorAvatar)

	res, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO comments (
			target_type, target_id, parent_id, root_id, user_id,
			author_name, author_email, author_email_hash, author_url, author_avatar,
			is_admin, content_raw, content_html, status,
			ip_hash, user_agent, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(c.TargetType),
		c.TargetID,
		parentVal,
		c.RootID,
		userVal,
		c.AuthorName,
		strings.TrimSpace(c.AuthorEmail),
		strings.TrimSpace(c.AuthorEmailHash),
		strings.TrimSpace(c.AuthorURL),
		c.AuthorAvatar,
		boolToInt(c.IsAdmin),
		c.ContentRaw,
		c.ContentHTML,
		string(c.Status),
		strings.TrimSpace(c.IPHash),
		strings.TrimSpace(c.UserAgent),
		formatTime(c.CreatedAt),
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	c.ID = id
	return nil
}

// GetCommentByID 按 ID 查询单条评论详情（联表附带关联文章/独立页标题、Slug 及被回复作者）。
func (s *Store) GetCommentByID(ctx context.Context, id int64) (*domain.Comment, error) {
	row := s.readDB.QueryRowContext(ctx, "SELECT "+commentAdminSelect+commentAdminFrom+" WHERE c.id = ?", id)
	c, err := scanComment(row)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	return &c, nil
}

// ListComments 按过滤条件分页查询后台评论列表（联表附带关联文章/独立页标题与 Slug，按时间倒序）。
func (s *Store) ListComments(ctx context.Context, filter domain.CommentFilter) (*domain.PagedResult[domain.Comment], error) {
	page := filter.Page
	if page < 1 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	var where []string
	var args []any

	if filter.Status != "" {
		if err := domain.ValidateCommentStatus(filter.Status); err != nil {
			return nil, err
		}
		where = append(where, "c.status = ?")
		args = append(args, string(filter.Status))
	}
	if filter.TargetType != "" {
		if err := domain.ValidateCommentTargetType(filter.TargetType); err != nil {
			return nil, err
		}
		where = append(where, "c.target_type = ?")
		args = append(args, string(filter.TargetType))
	}
	if filter.TargetID > 0 {
		where = append(where, "c.target_id = ?")
		args = append(args, filter.TargetID)
	}
	if q := strings.TrimSpace(filter.Search); q != "" {
		like := "%" + escapeSQLLike(q) + "%"
		where = append(where, `(c.author_name LIKE ? ESCAPE '\' OR c.author_email LIKE ? ESCAPE '\' OR c.content_raw LIKE ? ESCAPE '\' OR COALESCE(p.title, pg.title, '') LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like, like)
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.readDB.QueryRowContext(ctx, "SELECT COUNT(1) "+commentAdminFrom+whereClause, args...).Scan(&total); err != nil {
		return nil, err
	}

	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}

	listArgs := append(append([]any(nil), args...), pageSize, (page-1)*pageSize)
	rows, err := s.readDB.QueryContext(ctx,
		"SELECT "+commentAdminSelect+commentAdminFrom+whereClause+" ORDER BY c.created_at DESC, c.id DESC LIMIT ? OFFSET ?",
		listArgs...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]domain.Comment, 0)
	for rows.Next() {
		c, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &domain.PagedResult[domain.Comment]{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
	}, nil
}

// ListPublicComments 返回指定文章或独立页下全部已审核通过的评论（按创建时间正序，供业务层拼装楼层与脱敏）。
func (s *Store) ListPublicComments(ctx context.Context, targetType domain.CommentTargetType, targetID int64) ([]domain.Comment, error) {
	if err := domain.ValidateCommentTargetType(targetType); err != nil {
		return nil, err
	}
	if targetID <= 0 {
		return []domain.Comment{}, nil
	}

	targetFilter := "p.status = 'published'"
	if targetType == domain.CommentTargetPage {
		targetFilter = "pg.status = 'published'"
	}
	rows, err := s.readDB.QueryContext(ctx,
		"SELECT "+commentAdminSelect+commentAdminFrom+
			" WHERE c.target_type = ? AND c.target_id = ? AND c.status = 'approved' AND "+targetFilter+" ORDER BY c.created_at ASC, c.id ASC",
		string(targetType), targetID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.Comment, 0)
	for rows.Next() {
		c, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CountCommentsByStatus 统计全部评论及各审核状态数量。
func (s *Store) CountCommentsByStatus(ctx context.Context) (domain.CommentStats, error) {
	var st domain.CommentStats
	err := s.readDB.QueryRowContext(ctx, `
		SELECT
			COUNT(1),
			COALESCE(SUM(CASE WHEN status = 'approved' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'pending'  THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'spam'     THEN 1 ELSE 0 END), 0)
		FROM comments
	`).Scan(&st.Total, &st.Approved, &st.Pending, &st.Spam)
	return st, err
}

// UpdateCommentStatus 更新单条评论审核状态并返回最新评论记录。
func (s *Store) UpdateCommentStatus(ctx context.Context, id int64, status domain.CommentStatus) (*domain.Comment, error) {
	if err := domain.ValidateCommentStatus(status); err != nil {
		return nil, err
	}
	res, err := s.writeDB.ExecContext(ctx, "UPDATE comments SET status = ? WHERE id = ?", string(status), id)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, domain.ErrNotFound
	}
	return s.GetCommentByID(ctx, id)
}

// DeleteComment 删除指定评论并级联清理同楼/后代子回复（根评论删除整栋楼，子回复递归删除自身及下级回复），返回总删除条数。
func (s *Store) DeleteComment(ctx context.Context, id int64) (int64, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var rootID int64
	if err := tx.QueryRowContext(ctx, "SELECT root_id FROM comments WHERE id = ?", id).Scan(&rootID); err != nil {
		return 0, mapSQLiteErr(err)
	}

	var res sql.Result
	if rootID == 0 {
		// 根评论：删除自身及整栋楼内全部子回复。
		res, err = tx.ExecContext(ctx, "DELETE FROM comments WHERE id = ? OR root_id = ?", id, id)
	} else {
		// 子回复：递归删除该回复及其全部直接/间接后代回复。
		res, err = tx.ExecContext(ctx, `
			WITH RECURSIVE to_del(id) AS (
				SELECT id FROM comments WHERE id = ?
				UNION ALL
				SELECT c.id FROM comments c JOIN to_del d ON c.parent_id = d.id
			)
			DELETE FROM comments WHERE id IN (SELECT id FROM to_del)
		`, id)
	}
	if err != nil {
		return 0, mapSQLiteErr(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return affected, nil
}

func scanComment(sc rowScanner) (domain.Comment, error) {
	var c domain.Comment
	var targetType, status string
	var parentID, userID sql.NullInt64
	var isAdmin int
	var createdRaw any
	err := sc.Scan(
		&c.ID,
		&targetType,
		&c.TargetID,
		&c.TargetTitle,
		&c.TargetSlug,
		&parentID,
		&c.RootID,
		&userID,
		&c.AuthorName,
		&c.AuthorEmail,
		&c.AuthorEmailHash,
		&c.AuthorURL,
		&c.AuthorAvatar,
		&isAdmin,
		&c.ContentRaw,
		&c.ContentHTML,
		&status,
		&c.IPHash,
		&c.UserAgent,
		&c.ReplyToAuthor,
		&createdRaw,
	)
	if err != nil {
		return domain.Comment{}, err
	}
	c.TargetType = domain.CommentTargetType(targetType)
	c.Status = domain.CommentStatus(status)
	c.IsAdmin = isAdmin == 1
	if parentID.Valid {
		v := parentID.Int64
		c.ParentID = &v
	}
	if userID.Valid {
		v := userID.Int64
		c.UserID = &v
	}
	c.CreatedAt = parseTime(createdRaw)
	return c, nil
}

// CreateNotificationChannel 新增通知渠道配置（要求凭据已在业务层完成 AES-256-GCM 加密）。
func (s *Store) CreateNotificationChannel(ctx context.Context, ch *domain.NotificationChannel) error {
	if ch == nil {
		return domain.NewValidationError("channel", "通知渠道对象不能为空")
	}
	if err := validateChannelForStore(ch); err != nil {
		return err
	}
	now := time.Now().UTC()
	if ch.CreatedAt.IsZero() {
		ch.CreatedAt = now
	}
	ch.UpdatedAt = now
	events := ch.Events
	if events == nil {
		events = []domain.NotifyEventType{}
	}
	eventsJSON := marshalJSONString(events, "[]")

	res, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO notification_channels (name, type, enabled, events_json, config_encrypted, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ch.Name,
		string(ch.Type),
		boolToInt(ch.Enabled),
		eventsJSON,
		ch.ConfigEncrypted,
		formatTime(ch.CreatedAt),
		formatTime(ch.UpdatedAt),
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	ch.ID = id
	ch.Events = events
	return nil
}

// UpdateNotificationChannel 更新指定通知渠道记录。
func (s *Store) UpdateNotificationChannel(ctx context.Context, ch *domain.NotificationChannel) error {
	if ch == nil || ch.ID <= 0 {
		return domain.NewValidationError("id", "无效的通知渠道 ID")
	}
	if err := validateChannelForStore(ch); err != nil {
		return err
	}
	ch.UpdatedAt = time.Now().UTC()
	events := ch.Events
	if events == nil {
		events = []domain.NotifyEventType{}
	}
	eventsJSON := marshalJSONString(events, "[]")

	res, err := s.writeDB.ExecContext(ctx, `
		UPDATE notification_channels
		SET name = ?, type = ?, enabled = ?, events_json = ?, config_encrypted = ?, updated_at = ?
		WHERE id = ?`,
		ch.Name,
		string(ch.Type),
		boolToInt(ch.Enabled),
		eventsJSON,
		ch.ConfigEncrypted,
		formatTime(ch.UpdatedAt),
		ch.ID,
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
	ch.Events = events
	return nil
}

// DeleteNotificationChannel 删除指定通知渠道。
func (s *Store) DeleteNotificationChannel(ctx context.Context, id int64) error {
	res, err := s.writeDB.ExecContext(ctx, "DELETE FROM notification_channels WHERE id = ?", id)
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

// GetNotificationChannelByID 按 ID 查询单条通知渠道记录。
func (s *Store) GetNotificationChannelByID(ctx context.Context, id int64) (*domain.NotificationChannel, error) {
	row := s.readDB.QueryRowContext(ctx,
		"SELECT id, name, type, enabled, events_json, config_encrypted, created_at, updated_at FROM notification_channels WHERE id = ?",
		id,
	)
	ch, err := scanNotificationChannel(row)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	return &ch, nil
}

// ListNotificationChannels 查询通知渠道列表（enabledOnly 为 true 时仅返回启用渠道）。
func (s *Store) ListNotificationChannels(ctx context.Context, enabledOnly bool) ([]domain.NotificationChannel, error) {
	q := "SELECT id, name, type, enabled, events_json, config_encrypted, created_at, updated_at FROM notification_channels"
	if enabledOnly {
		q += " WHERE enabled = 1"
	}
	q += " ORDER BY id ASC"

	rows, err := s.readDB.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.NotificationChannel, 0)
	for rows.Next() {
		ch, err := scanNotificationChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, rows.Err()
}

func validateChannelForStore(ch *domain.NotificationChannel) error {
	ch.Name = strings.TrimSpace(ch.Name)
	if ch.Name == "" {
		return domain.NewValidationError("name", "通知渠道名称不能为空")
	}
	if err := domain.ValidateNotifyChannelType(ch.Type); err != nil {
		return err
	}
	if err := domain.ValidateNotifyEvents(ch.Events); err != nil {
		return err
	}
	ch.ConfigEncrypted = strings.TrimSpace(ch.ConfigEncrypted)
	if ch.ConfigEncrypted == "" {
		return domain.NewValidationError("config_encrypted", "通知渠道加密配置不能为空")
	}
	return nil
}

func scanNotificationChannel(sc rowScanner) (domain.NotificationChannel, error) {
	var ch domain.NotificationChannel
	var typ, eventsRaw string
	var enabled int
	var createdRaw, updatedRaw any
	err := sc.Scan(
		&ch.ID,
		&ch.Name,
		&typ,
		&enabled,
		&eventsRaw,
		&ch.ConfigEncrypted,
		&createdRaw,
		&updatedRaw,
	)
	if err != nil {
		return domain.NotificationChannel{}, err
	}
	ch.Type = domain.NotifyChannelType(typ)
	ch.Enabled = enabled == 1
	ch.Events = []domain.NotifyEventType{}
	if strings.TrimSpace(eventsRaw) != "" {
		_ = json.Unmarshal([]byte(eventsRaw), &ch.Events)
		if ch.Events == nil {
			ch.Events = []domain.NotifyEventType{}
		}
	}
	ch.CreatedAt = parseTime(createdRaw)
	ch.UpdatedAt = parseTime(updatedRaw)
	return ch, nil
}
