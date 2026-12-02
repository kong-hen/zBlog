package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"zblog/internal/domain"
)

const userSelectCols = `
	u.id, u.username, u.email, u.nickname, u.avatar, u.website, u.bio,
	u.password_hash, u.status,
	(SELECT COUNT(1) FROM comments c WHERE c.user_id = u.id) AS comment_count,
	(SELECT COUNT(1) FROM post_likes pl JOIN posts p ON p.id = pl.post_id WHERE pl.user_id = u.id AND p.status = 'published') AS like_count,
	u.last_login_at, u.created_at, u.updated_at
`

// CreateUser 写入新的注册用户记录并回填自增 ID。
func (s *Store) CreateUser(ctx context.Context, u *domain.User) error {
	if err := prepareUserForCreate(u); err != nil {
		return err
	}
	res, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO users (
			username, email, nickname, avatar, website, bio,
			password_hash, status, last_login_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.Username,
		u.Email,
		u.Nickname,
		u.Avatar,
		u.Website,
		u.Bio,
		u.PasswordHash,
		string(u.Status),
		formatTimePtr(u.LastLoginAt),
		formatTime(u.CreatedAt),
		formatTime(u.UpdatedAt),
	)
	if err != nil {
		return mapUserUniqueErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	u.ID = id
	return nil
}

// GetUserByID 按 ID 查询注册用户完整信息（附带评论数与点赞数统计）。
func (s *Store) GetUserByID(ctx context.Context, id int64) (*domain.User, error) {
	if id <= 0 {
		return nil, domain.ErrNotFound
	}
	row := s.readDB.QueryRowContext(ctx, "SELECT "+userSelectCols+" FROM users u WHERE u.id = ?", id)
	u, err := scanUser(row)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	return &u, nil
}

// GetUserByUsername 按用户名大小写不敏感查询注册用户。
func (s *Store) GetUserByUsername(ctx context.Context, username string) (*domain.User, error) {
	name := strings.TrimSpace(username)
	if name == "" {
		return nil, domain.ErrNotFound
	}
	row := s.readDB.QueryRowContext(ctx, "SELECT "+userSelectCols+" FROM users u WHERE u.username = ?", name)
	u, err := scanUser(row)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	return &u, nil
}

// GetUserByEmail 按邮箱大小写不敏感查询注册用户。
func (s *Store) GetUserByEmail(ctx context.Context, email string) (*domain.User, error) {
	addr := strings.ToLower(strings.TrimSpace(email))
	if addr == "" {
		return nil, domain.ErrNotFound
	}
	row := s.readDB.QueryRowContext(ctx, "SELECT "+userSelectCols+" FROM users u WHERE u.email = ?", addr)
	u, err := scanUser(row)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	return &u, nil
}

// UpdateUserProfile 更新用户公开个人资料并返回最新用户实体。
func (s *Store) UpdateUserProfile(ctx context.Context, id int64, input domain.UserProfileInput) (*domain.User, error) {
	if id <= 0 {
		return nil, domain.NewValidationError("id", "无效的用户 ID")
	}
	nickname := strings.TrimSpace(input.Nickname)
	if err := domain.ValidateUserNickname(nickname); err != nil {
		return nil, err
	}
	avatar := strings.TrimSpace(input.Avatar)
	if err := domain.ValidateMediaOrHTTPURL("avatar", avatar); err != nil {
		return nil, err
	}
	website := strings.TrimSpace(input.Website)
	if err := domain.ValidateHTTPURL("website", website); err != nil {
		return nil, err
	}
	bio := strings.TrimSpace(input.Bio)
	if err := domain.ValidateUserBio(bio); err != nil {
		return nil, err
	}

	res, err := s.writeDB.ExecContext(ctx, `
		UPDATE users
		SET nickname = ?, avatar = ?, website = ?, bio = ?, updated_at = ?
		WHERE id = ?`,
		nickname, avatar, website, bio, formatTime(time.Now().UTC()), id,
	)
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
	return s.GetUserByID(ctx, id)
}

// UpdateUserPassword 更新用户密码哈希并在同一事务内吊销该用户的全部既有会话。
func (s *Store) UpdateUserPassword(ctx context.Context, id int64, passwordHash string) error {
	if id <= 0 {
		return domain.NewValidationError("id", "无效的用户 ID")
	}
	if strings.TrimSpace(passwordHash) == "" {
		return domain.NewValidationError("password_hash", "密码哈希不能为空")
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		"UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?",
		passwordHash, formatTime(time.Now().UTC()), id,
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
	if _, err := tx.ExecContext(ctx, "DELETE FROM user_sessions WHERE user_id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateUserLastLogin 记录用户最近一次成功登录时间。
func (s *Store) UpdateUserLastLogin(ctx context.Context, id int64, loginAt time.Time) error {
	if id <= 0 {
		return domain.NewValidationError("id", "无效的用户 ID")
	}
	res, err := s.writeDB.ExecContext(ctx,
		"UPDATE users SET last_login_at = ? WHERE id = ?",
		formatTime(loginAt), id,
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

// UpdateUserStatus 更新用户启用/禁用状态；当禁用用户时在同一事务内清空其全部活跃会话。
func (s *Store) UpdateUserStatus(ctx context.Context, id int64, status domain.UserStatus) (*domain.User, error) {
	if id <= 0 {
		return nil, domain.NewValidationError("id", "无效的用户 ID")
	}
	if err := domain.ValidateUserStatus(status); err != nil {
		return nil, err
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		"UPDATE users SET status = ?, updated_at = ? WHERE id = ?",
		string(status), formatTime(time.Now().UTC()), id,
	)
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
	if status == domain.UserStatusDisabled {
		if _, err := tx.ExecContext(ctx, "DELETE FROM user_sessions WHERE user_id = ?", id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetUserByID(ctx, id)
}

// DeleteUser 在同一事务内回减该用户点赞文章的 posts.likes 计数（不碰触更新时间），并删除用户及其级联会话与点赞记录。
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	if id <= 0 {
		return domain.NewValidationError("id", "无效的用户 ID")
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(1) FROM users WHERE id = ?", id).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return domain.ErrNotFound
	}

	// 严格禁止修改 posts.content_updated_at 与 posts.updated_at。
	if _, err := tx.ExecContext(ctx, `
		UPDATE posts
		SET likes = CASE WHEN likes > 0 THEN likes - 1 ELSE 0 END
		WHERE id IN (SELECT post_id FROM post_likes WHERE user_id = ?)`,
		id,
	); err != nil {
		return mapSQLiteErr(err)
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id); err != nil {
		return mapSQLiteErr(err)
	}
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM settings WHERE key = ? AND value = ?",
		domain.SettingAuthorUserID, strconv.FormatInt(id, 10),
	); err != nil {
		return mapSQLiteErr(err)
	}
	return tx.Commit()
}

// ListUsers 按过滤条件分页查询注册用户列表（按注册时间倒序）。
func (s *Store) ListUsers(ctx context.Context, filter domain.UserFilter) (*domain.PagedResult[domain.User], error) {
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
		if err := domain.ValidateUserStatus(filter.Status); err != nil {
			return nil, err
		}
		where = append(where, "u.status = ?")
		args = append(args, string(filter.Status))
	}
	if q := strings.TrimSpace(filter.Search); q != "" {
		like := "%" + escapeSQLLike(q) + "%"
		where = append(where, `(u.username LIKE ? ESCAPE '\' OR u.nickname LIKE ? ESCAPE '\' OR u.email LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like)
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM users u"+whereClause, args...).Scan(&total); err != nil {
		return nil, err
	}

	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}

	listArgs := append(append([]any(nil), args...), pageSize, (page-1)*pageSize)
	rows, err := s.readDB.QueryContext(ctx,
		"SELECT "+userSelectCols+" FROM users u"+whereClause+" ORDER BY u.created_at DESC, u.id DESC LIMIT ? OFFSET ?",
		listArgs...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]domain.User, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &domain.PagedResult[domain.User]{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
	}, nil
}

// CountUsersByStatus 汇总注册用户总数与各状态人数。
func (s *Store) CountUsersByStatus(ctx context.Context) (domain.UserStats, error) {
	var st domain.UserStats
	err := s.readDB.QueryRowContext(ctx, `
		SELECT
			COUNT(1),
			COALESCE(SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'disabled' THEN 1 ELSE 0 END), 0)
		FROM users
	`).Scan(&st.Total, &st.Active, &st.Disabled)
	return st, err
}

// CreateUserSession 持久化新的用户服务端会话（仅存 Token 哈希）。
func (s *Store) CreateUserSession(ctx context.Context, sess *domain.UserSession) error {
	if sess == nil {
		return domain.NewValidationError("session", "会话对象不能为空")
	}
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = time.Now().UTC()
	}
	_, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO user_sessions (token_hash, user_id, user_agent, ip_addr, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		sess.TokenHash, sess.UserID, sess.UserAgent, sess.IPAddr, formatTime(sess.ExpiresAt), formatTime(sess.CreatedAt),
	)
	return mapSQLiteErr(err)
}

// GetUserSessionByTokenHash 按 Token 哈希查询用户会话记录。
func (s *Store) GetUserSessionByTokenHash(ctx context.Context, tokenHash string) (*domain.UserSession, error) {
	var sess domain.UserSession
	var expRaw, createdRaw any
	err := s.readDB.QueryRowContext(ctx,
		"SELECT token_hash, user_id, user_agent, ip_addr, expires_at, created_at FROM user_sessions WHERE token_hash = ?",
		tokenHash,
	).Scan(&sess.TokenHash, &sess.UserID, &sess.UserAgent, &sess.IPAddr, &expRaw, &createdRaw)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	sess.ExpiresAt = parseTime(expRaw)
	sess.CreatedAt = parseTime(createdRaw)
	return &sess, nil
}

// DeleteUserSession 注销单条用户会话。
func (s *Store) DeleteUserSession(ctx context.Context, tokenHash string) error {
	_, err := s.writeDB.ExecContext(ctx, "DELETE FROM user_sessions WHERE token_hash = ?", tokenHash)
	return err
}

// DeleteAllUserSessions 吊销指定用户的全部服务端会话。
func (s *Store) DeleteAllUserSessions(ctx context.Context, userID int64) error {
	_, err := s.writeDB.ExecContext(ctx, "DELETE FROM user_sessions WHERE user_id = ?", userID)
	return err
}

// CleanExpiredUserSessions 清理已过期的用户会话并返回清理条数。
func (s *Store) CleanExpiredUserSessions(ctx context.Context) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx, "DELETE FROM user_sessions WHERE expires_at <= ?", formatTime(time.Now().UTC()))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CreateEmailVerificationCode 写入新的邮箱验证码哈希记录并回填 ID。
func (s *Store) CreateEmailVerificationCode(ctx context.Context, code *domain.EmailVerificationCode) error {
	if code == nil {
		return domain.NewValidationError("code", "验证码记录不能为空")
	}
	code.Email = strings.ToLower(strings.TrimSpace(code.Email))
	if err := domain.ValidateUserEmail(code.Email); err != nil {
		return err
	}
	if strings.TrimSpace(code.Purpose) == "" {
		code.Purpose = "register"
	}
	if strings.TrimSpace(code.CodeHash) == "" {
		return domain.NewValidationError("code_hash", "验证码哈希不能为空")
	}
	now := time.Now().UTC()
	if code.CreatedAt.IsZero() {
		code.CreatedAt = now
	} else {
		code.CreatedAt = code.CreatedAt.UTC()
	}
	code.ExpiresAt = code.ExpiresAt.UTC()

	res, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO email_verification_codes (
			email, purpose, code_hash, attempts, expires_at, used_at, ip_addr, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		code.Email,
		code.Purpose,
		code.CodeHash,
		code.Attempts,
		formatTime(code.ExpiresAt),
		formatTimePtr(code.UsedAt),
		strings.TrimSpace(code.IPAddr),
		formatTime(code.CreatedAt),
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	code.ID = id
	return nil
}

// GetLatestEmailVerificationCode 获取指定邮箱与用途的最新一条验证码记录。
func (s *Store) GetLatestEmailVerificationCode(ctx context.Context, email, purpose string) (*domain.EmailVerificationCode, error) {
	addr := strings.ToLower(strings.TrimSpace(email))
	if addr == "" {
		return nil, domain.ErrNotFound
	}
	if strings.TrimSpace(purpose) == "" {
		purpose = "register"
	}

	var rec domain.EmailVerificationCode
	var expRaw, usedRaw, createdRaw any
	err := s.readDB.QueryRowContext(ctx, `
		SELECT id, email, purpose, code_hash, attempts, expires_at, used_at, ip_addr, created_at
		FROM email_verification_codes
		WHERE email = ? AND purpose = ?
		ORDER BY created_at DESC, id DESC
		LIMIT 1`,
		addr, purpose,
	).Scan(
		&rec.ID,
		&rec.Email,
		&rec.Purpose,
		&rec.CodeHash,
		&rec.Attempts,
		&expRaw,
		&usedRaw,
		&rec.IPAddr,
		&createdRaw,
	)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	rec.ExpiresAt = parseTime(expRaw)
	rec.UsedAt = parseTimePtr(usedRaw)
	rec.CreatedAt = parseTime(createdRaw)
	return &rec, nil
}

// IncrementEmailVerificationCodeAttempts 原子累加验证码错误尝试次数。
func (s *Store) IncrementEmailVerificationCodeAttempts(ctx context.Context, id int64) error {
	if id <= 0 {
		return domain.NewValidationError("id", "无效的验证码 ID")
	}
	res, err := s.writeDB.ExecContext(ctx,
		"UPDATE email_verification_codes SET attempts = attempts + 1 WHERE id = ?",
		id,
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

// MarkEmailVerificationCodeUsed 将指定验证码原子标记为已使用。
func (s *Store) MarkEmailVerificationCodeUsed(ctx context.Context, id int64, usedAt time.Time) error {
	if id <= 0 {
		return domain.NewValidationError("id", "无效的验证码 ID")
	}
	res, err := s.writeDB.ExecContext(ctx,
		"UPDATE email_verification_codes SET used_at = ? WHERE id = ? AND used_at IS NULL",
		formatTime(usedAt), id,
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

// RegisterUserWithVerificationCode 在单一原子事务内核销验证码、创建用户并签发初始会话（若用户名/邮箱并发冲突则回滚返回 ErrConflict）。
func (s *Store) RegisterUserWithVerificationCode(ctx context.Context, codeID int64, usedAt time.Time, u *domain.User, sess *domain.UserSession) error {
	if codeID <= 0 {
		return domain.NewValidationError("code", "无效的验证码 ID")
	}
	if err := prepareUserForCreate(u); err != nil {
		return err
	}
	if sess == nil || strings.TrimSpace(sess.TokenHash) == "" {
		return domain.NewValidationError("session", "初始会话信息不能为空")
	}
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	} else {
		usedAt = usedAt.UTC()
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	useRes, err := tx.ExecContext(ctx, `
		UPDATE email_verification_codes
		SET used_at = ?
		WHERE id = ? AND used_at IS NULL AND attempts < ? AND expires_at > ?`,
		formatTime(usedAt), codeID, domain.MaxEmailVerificationAttempts, formatTime(usedAt),
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	affected, err := useRes.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return domain.NewValidationError("code", "验证码已失效、已使用或错误次数过多，请重新获取")
	}

	userRes, err := tx.ExecContext(ctx, `
		INSERT INTO users (
			username, email, nickname, avatar, website, bio,
			password_hash, status, last_login_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.Username,
		u.Email,
		u.Nickname,
		u.Avatar,
		u.Website,
		u.Bio,
		u.PasswordHash,
		string(u.Status),
		formatTimePtr(u.LastLoginAt),
		formatTime(u.CreatedAt),
		formatTime(u.UpdatedAt),
	)
	if err != nil {
		return mapUserUniqueErr(err)
	}
	uid, err := userRes.LastInsertId()
	if err != nil {
		return err
	}
	u.ID = uid
	sess.UserID = uid
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = usedAt
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO user_sessions (token_hash, user_id, user_agent, ip_addr, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		sess.TokenHash, sess.UserID, sess.UserAgent, sess.IPAddr, formatTime(sess.ExpiresAt), formatTime(sess.CreatedAt),
	); err != nil {
		return mapSQLiteErr(err)
	}

	return tx.Commit()
}

// CleanExpiredVerificationCodes 清理已过期的邮箱验证码记录并返回删除条数。
func (s *Store) CleanExpiredVerificationCodes(ctx context.Context) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx, "DELETE FROM email_verification_codes WHERE expires_at <= ?", formatTime(time.Now().UTC()))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// TogglePostLike 在单事务内切换用户对已发布文章的点赞状态，并同步更新 posts.likes（严禁碰触 content_updated_at 与 updated_at）。
func (s *Store) TogglePostLike(ctx context.Context, userID, postID int64) (domain.PostCounts, bool, error) {
	if userID <= 0 {
		return domain.PostCounts{}, false, domain.NewValidationError("user_id", "用户 ID 必须为正整数")
	}
	if postID <= 0 {
		return domain.PostCounts{}, false, domain.NewValidationError("post_id", "文章 ID 必须为正整数")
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
		return domain.PostCounts{}, false, domain.ErrForbidden
	}

	var postStatus string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM posts WHERE id = ?", postID).Scan(&postStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.PostCounts{}, false, domain.ErrNotFound
		}
		return domain.PostCounts{}, false, err
	}
	if domain.PostStatus(postStatus) != domain.StatusPublished {
		return domain.PostCounts{}, false, domain.ErrNotFound
	}

	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(1) FROM post_likes WHERE user_id = ? AND post_id = ?", userID, postID).Scan(&exists); err != nil {
		return domain.PostCounts{}, false, err
	}

	var liked bool
	if exists > 0 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM post_likes WHERE user_id = ? AND post_id = ?", userID, postID); err != nil {
			return domain.PostCounts{}, false, mapSQLiteErr(err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE posts SET likes = CASE WHEN likes > 0 THEN likes - 1 ELSE 0 END WHERE id = ?", postID); err != nil {
			return domain.PostCounts{}, false, mapSQLiteErr(err)
		}
		liked = false
	} else {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO post_likes (user_id, post_id, created_at) VALUES (?, ?, ?)",
			userID, postID, formatTime(time.Now().UTC()),
		); err != nil {
			return domain.PostCounts{}, false, mapSQLiteErr(err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE posts SET likes = likes + 1 WHERE id = ?", postID); err != nil {
			return domain.PostCounts{}, false, mapSQLiteErr(err)
		}
		liked = true
	}

	var counts domain.PostCounts
	if err := tx.QueryRowContext(ctx, "SELECT id, views, likes FROM posts WHERE id = ?", postID).Scan(&counts.PostID, &counts.Views, &counts.Likes); err != nil {
		return domain.PostCounts{}, false, mapSQLiteErr(err)
	}
	if err := tx.Commit(); err != nil {
		return domain.PostCounts{}, false, err
	}
	return counts, liked, nil
}

// ListUserLikedPostIDs 批量查询指定用户在给定文章 ID 集合中已点赞的文章 ID 列表。
func (s *Store) ListUserLikedPostIDs(ctx context.Context, userID int64, postIDs []int64) ([]int64, error) {
	if userID <= 0 || len(postIDs) == 0 {
		return []int64{}, nil
	}
	unique := make([]int64, 0, len(postIDs))
	seen := make(map[int64]struct{}, len(postIDs))
	for _, id := range postIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return []int64{}, nil
	}

	placeholders, idArgs := buildInt64InClause(unique)
	args := make([]any, 0, 1+len(idArgs))
	args = append(args, userID)
	args = append(args, idArgs...)

	rows, err := s.readDB.QueryContext(ctx,
		"SELECT post_id FROM post_likes WHERE user_id = ? AND post_id IN ("+placeholders+") ORDER BY post_id ASC",
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]int64, 0)
	for rows.Next() {
		var pid int64
		if err := rows.Scan(&pid); err != nil {
			return nil, err
		}
		out = append(out, pid)
	}
	return out, rows.Err()
}

func prepareUserForCreate(u *domain.User) error {
	if u == nil {
		return domain.NewValidationError("user", "用户对象不能为空")
	}
	u.Username = strings.TrimSpace(u.Username)
	var usernameErr error
	if u.IsAuthor {
		usernameErr = domain.ValidateAuthorUsername(u.Username)
	} else {
		usernameErr = domain.ValidateUsername(u.Username)
	}
	if usernameErr != nil {
		return usernameErr
	}
	u.Email = strings.ToLower(strings.TrimSpace(u.Email))
	if err := domain.ValidateUserEmail(u.Email); err != nil {
		return err
	}
	u.Nickname = strings.TrimSpace(u.Nickname)
	if u.Nickname == "" {
		u.Nickname = u.Username
	}
	if err := domain.ValidateUserNickname(u.Nickname); err != nil {
		return err
	}
	u.Avatar = strings.TrimSpace(u.Avatar)
	if err := domain.ValidateMediaOrHTTPURL("avatar", u.Avatar); err != nil {
		return err
	}
	u.Website = strings.TrimSpace(u.Website)
	if err := domain.ValidateHTTPURL("website", u.Website); err != nil {
		return err
	}
	u.Bio = strings.TrimSpace(u.Bio)
	if err := domain.ValidateUserBio(u.Bio); err != nil {
		return err
	}
	if strings.TrimSpace(u.PasswordHash) == "" {
		return domain.NewValidationError("password_hash", "密码哈希不能为空")
	}
	if u.Status == "" {
		u.Status = domain.UserStatusActive
	}
	if err := domain.ValidateUserStatus(u.Status); err != nil {
		return err
	}
	now := time.Now().UTC()
	if u.CreatedAt.IsZero() {
		u.CreatedAt = now
	} else {
		u.CreatedAt = u.CreatedAt.UTC()
	}
	u.UpdatedAt = u.CreatedAt
	return nil
}

func scanUser(sc rowScanner) (domain.User, error) {
	var u domain.User
	var status string
	var lastLoginRaw, createdRaw, updatedRaw any
	err := sc.Scan(
		&u.ID,
		&u.Username,
		&u.Email,
		&u.Nickname,
		&u.Avatar,
		&u.Website,
		&u.Bio,
		&u.PasswordHash,
		&status,
		&u.CommentCount,
		&u.LikeCount,
		&lastLoginRaw,
		&createdRaw,
		&updatedRaw,
	)
	if err != nil {
		return domain.User{}, err
	}
	u.Status = domain.UserStatus(status)
	u.LastLoginAt = parseTimePtr(lastLoginRaw)
	u.CreatedAt = parseTime(createdRaw)
	u.UpdatedAt = parseTime(updatedRaw)
	return u, nil
}

func mapUserUniqueErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, "UNIQUE constraint failed") {
		switch {
		case strings.Contains(msg, "users.username"):
			return fmt.Errorf("%w: 用户名已被占用", domain.ErrConflict)
		case strings.Contains(msg, "users.email"):
			return fmt.Errorf("%w: 该邮箱已被注册", domain.ErrConflict)
		}
	}
	return mapSQLiteErr(err)
}
