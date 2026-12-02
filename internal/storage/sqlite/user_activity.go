package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"zblog/internal/domain"
)

const maxUserActivityPageSize = 50

func normalizeActivityPage(page, pageSize int) (int, int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > maxUserActivityPageSize {
		pageSize = maxUserActivityPageSize
	}
	return page, pageSize, (page - 1) * pageSize
}

func calcPagedTotalPages(total, pageSize int) int {
	if total <= 0 || pageSize <= 0 {
		return 0
	}
	return (total + pageSize - 1) / pageSize
}

func buildTargetCommentURL(targetType domain.CommentTargetType, slug, targetStatus string, commentID int64) string {
	slug = strings.TrimSpace(slug)
	if slug == "" || domain.PostStatus(targetStatus) != domain.StatusPublished {
		return ""
	}
	var base string
	if targetType == domain.CommentTargetPage {
		base = "/" + slug + "/"
	} else {
		base = "/posts/" + slug + ".html"
	}
	if commentID > 0 {
		return base + "#comment-" + strconv.FormatInt(commentID, 10)
	}
	return base
}

// CreateUserNotification 写入单条用户站内消息通知并回填自增 ID 与创建时间。
func (s *Store) CreateUserNotification(ctx context.Context, n *domain.UserNotification) error {
	if n == nil {
		return domain.NewValidationError("notification", "通知对象不能为空")
	}
	if n.UserID <= 0 {
		return domain.NewValidationError("user_id", "接收用户 ID 必须大于 0")
	}
	if err := domain.ValidateUserNotificationType(n.Type); err != nil {
		return err
	}
	n.Title = strings.TrimSpace(n.Title)
	if n.Title == "" {
		return domain.NewValidationError("title", "通知标题不能为空")
	}
	n.Content = strings.TrimSpace(n.Content)
	n.LinkURL = strings.TrimSpace(n.LinkURL)
	if err := domain.ValidateNotificationLinkURL("link_url", n.LinkURL); err != nil {
		return err
	}
	n.ActorName = strings.TrimSpace(n.ActorName)

	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now().UTC()
	} else {
		n.CreatedAt = n.CreatedAt.UTC()
	}

	var commentVal any
	if n.CommentID != nil && *n.CommentID > 0 {
		cid := *n.CommentID
		n.CommentID = &cid
		commentVal = cid
	} else {
		n.CommentID = nil
	}

	var readAtPtr *time.Time
	if n.IsRead {
		if n.ReadAt != nil && !n.ReadAt.IsZero() {
			t := n.ReadAt.UTC()
			readAtPtr = &t
		} else {
			t := n.CreatedAt
			readAtPtr = &t
		}
		n.ReadAt = readAtPtr
	} else {
		n.ReadAt = nil
	}

	res, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO user_notifications (
			user_id, type, title, content, link_url, actor_name,
			comment_id, is_read, read_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.UserID,
		string(n.Type),
		n.Title,
		n.Content,
		n.LinkURL,
		n.ActorName,
		commentVal,
		boolToInt(n.IsRead),
		formatTimePtr(n.ReadAt),
		formatTime(n.CreatedAt),
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	n.ID = id
	return nil
}

// BroadcastUserNotification 在单事务内向所有正常可用（active）的注册用户群发站内通知，返回实际投递人数。
func (s *Store) BroadcastUserNotification(ctx context.Context, n domain.UserNotification) (int, error) {
	if n.Type == "" {
		n.Type = domain.UserNotifySystem
	}
	if err := domain.ValidateUserNotificationType(n.Type); err != nil {
		return 0, err
	}
	title := strings.TrimSpace(n.Title)
	if title == "" {
		return 0, domain.NewValidationError("title", "通知标题不能为空")
	}
	content := strings.TrimSpace(n.Content)
	linkURL := strings.TrimSpace(n.LinkURL)
	if err := domain.ValidateNotificationLinkURL("link_url", linkURL); err != nil {
		return 0, err
	}
	actorName := strings.TrimSpace(n.ActorName)
	now := n.CreatedAt.UTC()
	if n.CreatedAt.IsZero() {
		now = time.Now().UTC()
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO user_notifications (
			user_id, type, title, content, link_url, actor_name,
			comment_id, is_read, read_at, created_at
		)
		SELECT id, ?, ?, ?, ?, ?, NULL, 0, NULL, ?
		FROM users
		WHERE status = 'active'`,
		string(n.Type), title, content, linkURL, actorName, formatTime(now),
	)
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
	return int(affected), nil
}

// HasUserNotificationForComment 检查指定用户针对某条评论与通知类型是否已生成过消息，防止审核反复切换重复投递。
func (s *Store) HasUserNotificationForComment(ctx context.Context, userID, commentID int64, typ domain.UserNotificationType) (bool, error) {
	if userID <= 0 || commentID <= 0 || !typ.IsValid() {
		return false, nil
	}
	var exists int
	err := s.readDB.QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM user_notifications WHERE user_id = ? AND comment_id = ? AND type = ?)",
		userID, commentID, string(typ),
	).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists > 0, nil
}

// CountUserUnreadNotifications 查询指定用户的未读站内消息总数。
func (s *Store) CountUserUnreadNotifications(ctx context.Context, userID int64) (int, error) {
	if userID <= 0 {
		return 0, nil
	}
	var cnt int
	err := s.readDB.QueryRowContext(ctx,
		"SELECT COUNT(1) FROM user_notifications WHERE user_id = ? AND is_read = 0",
		userID,
	).Scan(&cnt)
	return cnt, err
}

// ListUserNotifications 按创建时间倒序分页查询指定用户的站内消息，并同步返回当前未读总数。
func (s *Store) ListUserNotifications(ctx context.Context, filter domain.UserNotificationFilter) (*domain.PagedResult[domain.UserNotification], int, error) {
	if filter.UserID <= 0 {
		return nil, 0, domain.NewValidationError("user_id", "用户 ID 必须大于 0")
	}
	page, pageSize, offset := normalizeActivityPage(filter.Page, filter.PageSize)

	unread, err := s.CountUserUnreadNotifications(ctx, filter.UserID)
	if err != nil {
		return nil, 0, err
	}

	where := "WHERE user_id = ?"
	args := []any{filter.UserID}
	if filter.OnlyUnread {
		where += " AND is_read = 0"
	}

	var total int
	if err := s.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM user_notifications "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	listArgs := append(append([]any(nil), args...), pageSize, offset)
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT id, user_id, type, title, content, link_url, actor_name, comment_id, is_read, read_at, created_at
		FROM user_notifications `+where+`
		ORDER BY created_at DESC, id DESC
		LIMIT ? OFFSET ?`,
		listArgs...,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	items := make([]domain.UserNotification, 0)
	for rows.Next() {
		var (
			n          domain.UserNotification
			typ        string
			commentID  sql.NullInt64
			isReadInt  int
			readAtRaw  any
			createdRaw any
		)
		if err := rows.Scan(
			&n.ID, &n.UserID, &typ, &n.Title, &n.Content, &n.LinkURL, &n.ActorName,
			&commentID, &isReadInt, &readAtRaw, &createdRaw,
		); err != nil {
			return nil, 0, err
		}
		n.Type = domain.UserNotificationType(typ)
		if commentID.Valid && commentID.Int64 > 0 {
			cid := commentID.Int64
			n.CommentID = &cid
		}
		n.IsRead = isReadInt == 1
		n.ReadAt = parseTimePtr(readAtRaw)
		n.CreatedAt = parseTime(createdRaw)
		items = append(items, n)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	return &domain.PagedResult[domain.UserNotification]{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: calcPagedTotalPages(total, pageSize),
	}, unread, nil
}

// MarkUserNotificationRead 将用户本人名下指定消息标记为已读，并返回最新未读总数。
func (s *Store) MarkUserNotificationRead(ctx context.Context, userID, id int64) (int, error) {
	if userID <= 0 {
		return 0, domain.NewValidationError("user_id", "用户 ID 必须大于 0")
	}
	if id <= 0 {
		return 0, domain.ErrNotFound
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var isRead int
	if err := tx.QueryRowContext(ctx,
		"SELECT is_read FROM user_notifications WHERE id = ? AND user_id = ?",
		id, userID,
	).Scan(&isRead); err != nil {
		return 0, mapSQLiteErr(err)
	}

	if isRead == 0 {
		if _, err := tx.ExecContext(ctx,
			"UPDATE user_notifications SET is_read = 1, read_at = ? WHERE id = ? AND user_id = ? AND is_read = 0",
			formatTime(time.Now().UTC()), id, userID,
		); err != nil {
			return 0, mapSQLiteErr(err)
		}
	}

	var unread int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(1) FROM user_notifications WHERE user_id = ? AND is_read = 0",
		userID,
	).Scan(&unread); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return unread, nil
}

// MarkAllUserNotificationsRead 一键将用户全部未读站内消息标记为已读，返回更新条数。
func (s *Store) MarkAllUserNotificationsRead(ctx context.Context, userID int64) (int64, error) {
	if userID <= 0 {
		return 0, domain.NewValidationError("user_id", "用户 ID 必须大于 0")
	}
	res, err := s.writeDB.ExecContext(ctx,
		"UPDATE user_notifications SET is_read = 1, read_at = ? WHERE user_id = ? AND is_read = 0",
		formatTime(time.Now().UTC()), userID,
	)
	if err != nil {
		return 0, mapSQLiteErr(err)
	}
	return res.RowsAffected()
}

// DeleteUserNotification 删除用户本人名下指定站内消息，并返回最新未读总数。
func (s *Store) DeleteUserNotification(ctx context.Context, userID, id int64) (int, error) {
	if userID <= 0 {
		return 0, domain.NewValidationError("user_id", "用户 ID 必须大于 0")
	}
	if id <= 0 {
		return 0, domain.ErrNotFound
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, "DELETE FROM user_notifications WHERE id = ? AND user_id = ?", id, userID)
	if err != nil {
		return 0, mapSQLiteErr(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if affected == 0 {
		return 0, domain.ErrNotFound
	}

	var unread int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(1) FROM user_notifications WHERE user_id = ? AND is_read = 0",
		userID,
	).Scan(&unread); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return unread, nil
}

// GetUserAccountSummary 汇总指定用户的未读消息、全部消息、评论记录与有效点赞文章数。
func (s *Store) GetUserAccountSummary(ctx context.Context, userID int64) (domain.UserAccountSummary, error) {
	if userID <= 0 {
		return domain.UserAccountSummary{}, domain.NewValidationError("user_id", "用户 ID 必须大于 0")
	}
	var out domain.UserAccountSummary
	err := s.readDB.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(1) FROM user_notifications WHERE user_id = ? AND is_read = 0),
			(SELECT COUNT(1) FROM user_notifications WHERE user_id = ?),
			(SELECT COUNT(1) FROM comments WHERE user_id = ?),
			(SELECT COUNT(1) FROM post_likes pl JOIN posts p ON p.id = pl.post_id AND p.status = 'published' WHERE pl.user_id = ?)`,
		userID, userID, userID, userID,
	).Scan(&out.UnreadNotifications, &out.TotalNotifications, &out.TotalComments, &out.TotalLikes)
	return out, err
}

// ListUserComments 按时间倒序分页查询指定用户的全部历史评论记录。
func (s *Store) ListUserComments(ctx context.Context, filter domain.UserCommentFilter) (*domain.PagedResult[domain.UserCommentRecord], error) {
	if filter.UserID <= 0 {
		return nil, domain.NewValidationError("user_id", "用户 ID 必须大于 0")
	}
	page, pageSize, offset := normalizeActivityPage(filter.Page, filter.PageSize)

	where := []string{"c.user_id = ?"}
	args := []any{filter.UserID}
	if filter.Status != "" {
		if err := domain.ValidateCommentStatus(filter.Status); err != nil {
			return nil, err
		}
		where = append(where, "c.status = ?")
		args = append(args, string(filter.Status))
	}
	whereClause := "WHERE " + strings.Join(where, " AND ")

	var total int
	if err := s.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM comments c "+whereClause, args...).Scan(&total); err != nil {
		return nil, err
	}

	listArgs := append(append([]any(nil), args...), pageSize, offset)
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT
			c.id, c.target_type, c.target_id,
			COALESCE(p.title, pg.title, ''),
			COALESCE(p.slug, pg.slug, ''),
			COALESCE(p.status, pg.status, ''),
			c.parent_id, c.root_id,
			COALESCE(pc.author_name, ''),
			c.content_raw, c.content_html, c.status, c.created_at
		FROM comments c
		LEFT JOIN posts    p  ON c.target_type = 'post' AND c.target_id = p.id
		LEFT JOIN pages    pg ON c.target_type = 'page' AND c.target_id = pg.id
		LEFT JOIN comments pc ON c.parent_id = pc.id
		`+whereClause+`
		ORDER BY c.created_at DESC, c.id DESC
		LIMIT ? OFFSET ?`,
		listArgs...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]domain.UserCommentRecord, 0)
	for rows.Next() {
		var (
			rec          domain.UserCommentRecord
			targetType   string
			targetStatus string
			parentID     sql.NullInt64
			statusStr    string
			createdRaw   any
		)
		if err := rows.Scan(
			&rec.ID, &targetType, &rec.TargetID,
			&rec.TargetTitle, &rec.TargetSlug, &targetStatus,
			&parentID, &rec.RootID, &rec.ReplyToAuthor,
			&rec.ContentRaw, &rec.ContentHTML, &statusStr, &createdRaw,
		); err != nil {
			return nil, err
		}
		rec.TargetType = domain.CommentTargetType(targetType)
		rec.Status = domain.CommentStatus(statusStr)
		if parentID.Valid && parentID.Int64 > 0 {
			pid := parentID.Int64
			rec.ParentID = &pid
		}
		rec.TargetURL = buildTargetCommentURL(rec.TargetType, rec.TargetSlug, targetStatus, rec.ID)
		rec.CreatedAt = parseTime(createdRaw)
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &domain.PagedResult[domain.UserCommentRecord]{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: calcPagedTotalPages(total, pageSize),
	}, nil
}

// DeleteUserOwnComment 允许已登录且未被禁用的用户删除自己发表的评论，并级联清理其楼内或后代子回复。
func (s *Store) DeleteUserOwnComment(ctx context.Context, userID, commentID int64) (int64, error) {
	if userID <= 0 {
		return 0, domain.NewValidationError("user_id", "用户 ID 必须大于 0")
	}
	if commentID <= 0 {
		return 0, domain.ErrNotFound
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var userStatus string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM users WHERE id = ?", userID).Scan(&userStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, domain.ErrUnauthorized
		}
		return 0, err
	}
	if domain.UserStatus(userStatus) == domain.UserStatusDisabled {
		return 0, fmt.Errorf("%w: 账号已被禁用", domain.ErrForbidden)
	}

	var (
		ownerID sql.NullInt64
		rootID  int64
	)
	if err := tx.QueryRowContext(ctx, "SELECT user_id, root_id FROM comments WHERE id = ?", commentID).Scan(&ownerID, &rootID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, domain.ErrNotFound
		}
		return 0, err
	}
	if !ownerID.Valid || ownerID.Int64 != userID {
		return 0, fmt.Errorf("%w: 无权删除他人发表的评论", domain.ErrForbidden)
	}

	var res sql.Result
	if rootID == 0 {
		res, err = tx.ExecContext(ctx, "DELETE FROM comments WHERE id = ? OR root_id = ?", commentID, commentID)
	} else {
		res, err = tx.ExecContext(ctx, `
			WITH RECURSIVE to_del(id) AS (
				SELECT id FROM comments WHERE id = ?
				UNION ALL
				SELECT c.id FROM comments c JOIN to_del d ON c.parent_id = d.id
			)
			DELETE FROM comments WHERE id IN (SELECT id FROM to_del)
		`, commentID)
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

// ListUserLikedPosts 按点赞时间倒序分页查询指定用户已点赞的已发布文章列表。
func (s *Store) ListUserLikedPosts(ctx context.Context, userID int64, page, pageSize int) (*domain.PagedResult[domain.UserLikedPostRecord], error) {
	if userID <= 0 {
		return nil, domain.NewValidationError("user_id", "用户 ID 必须大于 0")
	}
	page, pageSize, offset := normalizeActivityPage(page, pageSize)

	var total int
	if err := s.readDB.QueryRowContext(ctx,
		"SELECT COUNT(1) FROM post_likes pl JOIN posts p ON p.id = pl.post_id WHERE pl.user_id = ? AND p.status = 'published'",
		userID,
	).Scan(&total); err != nil {
		return nil, err
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT
			p.id, p.slug, p.title, p.summary, p.content_html, p.cover_images,
			COALESCE(c.name, ''), COALESCE(c.slug, ''),
			p.views, p.likes, p.published_at, pl.created_at
		FROM post_likes pl
		JOIN posts p ON p.id = pl.post_id
		LEFT JOIN categories c ON c.id = p.category_id
		WHERE pl.user_id = ? AND p.status = 'published'
		ORDER BY pl.created_at DESC, pl.post_id DESC
		LIMIT ? OFFSET ?`,
		userID, pageSize, offset,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]domain.UserLikedPostRecord, 0)
	for rows.Next() {
		var (
			rec          domain.UserLikedPostRecord
			summary      string
			contentHTML  string
			coverJSON    string
			publishedRaw any
			likedAtRaw   any
		)
		if err := rows.Scan(
			&rec.PostID, &rec.Slug, &rec.Title, &summary, &contentHTML, &coverJSON,
			&rec.CategoryName, &rec.CategorySlug,
			&rec.Views, &rec.Likes, &publishedRaw, &likedAtRaw,
		); err != nil {
			return nil, err
		}
		rec.Summary = domain.EffectiveSummary(summary, contentHTML, 120)
		rec.CoverImage = extractFirstCoverImage(coverJSON)
		rec.URL = "/posts/" + strings.TrimSpace(rec.Slug) + ".html"
		rec.PublishedAt = parseTimePtr(publishedRaw)
		rec.LikedAt = parseTime(likedAtRaw)
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &domain.PagedResult[domain.UserLikedPostRecord]{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: calcPagedTotalPages(total, pageSize),
	}, nil
}

// UnlikePost 幂等取消指定用户对文章的点赞；仅当实际存在点赞记录被移除时扣减 posts.likes（严禁碰触 content_updated_at 与 updated_at）。
func (s *Store) UnlikePost(ctx context.Context, userID, postID int64) (domain.PostCounts, bool, error) {
	if userID <= 0 {
		return domain.PostCounts{}, false, domain.NewValidationError("user_id", "用户 ID 必须大于 0")
	}
	if postID <= 0 {
		return domain.PostCounts{}, false, domain.NewValidationError("post_id", "文章 ID 必须大于 0")
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.PostCounts{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var userStatus string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM users WHERE id = ?", userID).Scan(&userStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.PostCounts{}, false, domain.ErrUnauthorized
		}
		return domain.PostCounts{}, false, err
	}
	if domain.UserStatus(userStatus) == domain.UserStatusDisabled {
		return domain.PostCounts{}, false, fmt.Errorf("%w: 账号已被禁用", domain.ErrForbidden)
	}

	res, err := tx.ExecContext(ctx, "DELETE FROM post_likes WHERE user_id = ? AND post_id = ?", userID, postID)
	if err != nil {
		return domain.PostCounts{}, false, mapSQLiteErr(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return domain.PostCounts{}, false, err
	}
	removed := affected > 0
	if removed {
		if _, err := tx.ExecContext(ctx,
			"UPDATE posts SET likes = CASE WHEN likes > 0 THEN likes - 1 ELSE 0 END WHERE id = ?",
			postID,
		); err != nil {
			return domain.PostCounts{}, false, mapSQLiteErr(err)
		}
	}

	counts := domain.PostCounts{PostID: postID}
	err = tx.QueryRowContext(ctx, "SELECT id, views, likes FROM posts WHERE id = ? AND status = 'published'", postID).Scan(&counts.PostID, &counts.Views, &counts.Likes)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if !removed {
				return domain.PostCounts{}, false, domain.ErrNotFound
			}
			// 若用户曾为已发布文章点赞、后续文章撤回草稿再取消点赞，仅清理记录且不回显草稿实时计数。
			counts = domain.PostCounts{PostID: postID}
		} else {
			return domain.PostCounts{}, false, mapSQLiteErr(err)
		}
	}

	if err := tx.Commit(); err != nil {
		return domain.PostCounts{}, false, err
	}
	return counts, removed, nil
}

func extractFirstCoverImage(coverJSON string) string {
	s := strings.TrimSpace(coverJSON)
	if s == "" || s == "[]" {
		return ""
	}
	var covers []domain.CoverImage
	if err := json.Unmarshal([]byte(s), &covers); err == nil {
		for _, c := range covers {
			first := strings.TrimSpace(c.URL)
			if first != "" && domain.ValidateMediaOrHTTPURL("cover_image", first) == nil {
				return first
			}
		}
		return ""
	}
	var imgs []string
	if err := json.Unmarshal([]byte(s), &imgs); err == nil {
		for _, u := range imgs {
			first := strings.TrimSpace(u)
			if first != "" && domain.ValidateMediaOrHTTPURL("cover_image", first) == nil {
				return first
			}
		}
	}
	return ""
}
