package sqlite

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"

	"zblog/internal/domain"
)

// upsertRedirectTx 实现设计规范 4.3 节 301/308 链式扁平化（A->B->C 变为 A->C, B->C）与防环路逻辑。
func upsertRedirectTx(ctx context.Context, tx *sql.Tx, fromPath, toPath string, statusCode int) error {
	fromPath = normalizeRedirectPath(fromPath)
	toPath = normalizeRedirectPath(toPath)
	if statusCode != 301 && statusCode != 308 {
		statusCode = 301
	}

	if fromPath == toPath {
		_, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE from_path = ?", fromPath)
		return err
	}

	// 1. 检查目标路径是否已有下游重定向（如已存在 B -> C，现新增 A -> B）。
	var nextTo string
	lookupErr := tx.QueryRowContext(ctx, "SELECT to_path FROM redirects WHERE from_path = ?", toPath).Scan(&nextTo)
	if lookupErr == nil {
		nextTo = normalizeRedirectPath(nextTo)
		if nextTo == fromPath {
			// 若构成 A -> B -> A 双向环路，删除反向旧映射。
			if _, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE from_path = ?", toPath); err != nil {
				return err
			}
		} else {
			// 保留既有 B -> C 映射，将本次落点扁平化直指终点 C（使 A -> C）。
			toPath = nextTo
		}
	} else if lookupErr != sql.ErrNoRows {
		return lookupErr
	}

	// 2. 扁平化既有链条：所有 X -> fromPath 全部改写为 X -> toPath。
	if _, err := tx.ExecContext(ctx, "UPDATE redirects SET to_path = ? WHERE to_path = ?", toPath, fromPath); err != nil {
		return err
	}

	// 3. 兜底清理任何意外产生的自指行（如原存在 toPath -> fromPath 经扁平化后变为 toPath -> toPath）。
	if _, err := tx.ExecContext(ctx, "DELETE FROM redirects WHERE from_path = to_path"); err != nil {
		return err
	}

	// 4. 写入或更新当前跳转映射。
	_, err := tx.ExecContext(ctx, `
		INSERT INTO redirects (from_path, to_path, status_code, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(from_path) DO UPDATE SET
			to_path = excluded.to_path,
			status_code = excluded.status_code`,
		fromPath, toPath, statusCode, formatTime(time.Now().UTC()),
	)
	return mapSQLiteErr(err)
}

// DeleteRedirect 删除指定重定向规则。
func (s *Store) DeleteRedirect(ctx context.Context, id int64) error {
	res, err := s.writeDB.ExecContext(ctx, "DELETE FROM redirects WHERE id = ?", id)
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

// ListRedirects 列出全部重定向规则。
func (s *Store) ListRedirects(ctx context.Context) ([]domain.Redirect, error) {
	rows, err := s.readDB.QueryContext(ctx,
		"SELECT id, from_path, to_path, status_code, created_at FROM redirects ORDER BY id DESC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Redirect
	for rows.Next() {
		var r domain.Redirect
		var createdRaw any
		if err := rows.Scan(&r.ID, &r.FromPath, &r.ToPath, &r.StatusCode, &createdRaw); err != nil {
			return nil, err
		}
		r.CreatedAt = parseTime(createdRaw)
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetSettings 一次性读取全部站点 KV 配置。
func (s *Store) GetSettings(ctx context.Context) (map[string]string, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT key, value FROM settings")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// GetSetting 读取单个站点配置项，不存在时返回 domain.ErrNotFound。
func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var val string
	err := s.readDB.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&val)
	if err != nil {
		return "", mapSQLiteErr(err)
	}
	return val, nil
}

// SetSettings 在单事务内批量写入或更新站点配置项（自动校验站长验证 Token 等红线字段）。
func (s *Store) SetSettings(ctx context.Context, kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	// 在存储边界兜底校验安全关键配置项，防绕过写库注入。
	if v, ok := kv[domain.SettingGoogleSiteVerification]; ok {
		if err := domain.ValidateVerificationToken(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingBingSiteVerification]; ok {
		if err := domain.ValidateVerificationToken(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingAIBaseURL]; ok {
		if err := domain.ValidateAIBaseURL(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingCommentProvider]; ok {
		if err := domain.ValidateCommentProvider(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingShowHero]; ok {
		s := strings.ToLower(strings.TrimSpace(v))
		if s != "" && s != "true" && s != "false" {
			return domain.NewValidationError(domain.SettingShowHero, "show_hero 仅允许 true 或 false")
		}
	}
	if v, ok := kv[domain.SettingHeroImage]; ok {
		if err := domain.ValidateMediaOrHTTPURL(domain.SettingHeroImage, v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingSiteFoundedAt]; ok {
		if err := domain.ValidateFoundedAt(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingNavItemsJSON]; ok {
		if err := domain.ValidateNavItemsJSON(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingThemeColor]; ok {
		if err := domain.ValidateHexColor(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingNavMaxVisible]; ok {
		if err := domain.ValidateNavMaxVisible(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingLoadingAnimation]; ok {
		if err := domain.ValidateLoadingAnimation(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingAuthorGitHub]; ok {
		if err := domain.ValidateAuthorGitHub(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingAuthorQQ]; ok {
		if err := domain.ValidateAuthorQQ(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingAuthorWechat]; ok {
		if err := domain.ValidateAuthorWechat(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingCommentModeration]; ok {
		s := strings.ToLower(strings.TrimSpace(v))
		if s != "" && s != "true" && s != "false" {
			return domain.NewValidationError(domain.SettingCommentModeration, "comment_moderation 仅允许 true 或 false")
		}
	}
	if v, ok := kv[domain.SettingUserRegistrationEnabled]; ok {
		s := strings.ToLower(strings.TrimSpace(v))
		if s != "" && s != "true" && s != "false" {
			return domain.NewValidationError(domain.SettingUserRegistrationEnabled, "user_registration_enabled 仅允许 true 或 false")
		}
	}
	if v, ok := kv[domain.SettingDockerListenHost]; ok {
		if err := domain.ValidateDockerListenHost(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingRealIPHeader]; ok {
		if err := domain.ValidateRealIPHeader(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingTrustedProxies]; ok {
		if err := domain.ValidateTrustedProxies(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingAnalyticsRetentionDays]; ok {
		if err := domain.ValidateAnalyticsRetentionDays(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingCustomHeadHTML]; ok {
		if err := domain.ValidateCustomHeadHTML(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingRobotsTxt]; ok {
		if err := domain.ValidateRobotsTxt(v); err != nil {
			return err
		}
	}
	for _, k := range []string{
		domain.SettingSiteLogo,
		domain.SettingSiteFavicon,
		domain.SettingOGDefaultImage,
		domain.SettingAuthorAvatar,
		domain.SettingAuthorCover,
	} {
		if v, ok := kv[k]; ok {
			if err := domain.ValidateMediaOrHTTPURL(k, v); err != nil {
				return err
			}
		}
	}
	if v, ok := kv[domain.SettingAuthorJobTitle]; ok {
		if err := domain.ValidateAuthorJobTitle(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingAuthorSameAs]; ok {
		if err := domain.ValidateAuthorSameAsJSON(v); err != nil {
			return err
		}
	}
	if v, ok := kv[domain.SettingThemeDefaultMode]; ok {
		switch strings.TrimSpace(v) {
		case "", "auto", "light", "dark":
		default:
			return domain.NewValidationError(domain.SettingThemeDefaultMode, "theme_default_mode 仅允许 auto、light 或 dark")
		}
	}
	if v, ok := kv[domain.SettingFeedFullContent]; ok {
		s := strings.ToLower(strings.TrimSpace(v))
		if s != "" && s != "true" && s != "false" {
			return domain.NewValidationError(domain.SettingFeedFullContent, "feed_full_content 仅允许 true 或 false")
		}
	}
	if v, ok := kv[domain.SettingPostsPerPage]; ok {
		if s := strings.TrimSpace(v); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > 100 {
				return domain.NewValidationError(domain.SettingPostsPerPage, "posts_per_page 须为 1–100 之间的整数")
			}
		}
	}
	if v, ok := kv[domain.SettingOverdueDays]; ok {
		if s := strings.TrimSpace(v); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 {
				return domain.NewValidationError(domain.SettingOverdueDays, "overdue_days 须为大于等于 0 的整数")
			}
		}
	}
	if v, ok := kv[domain.SettingTagIndexMinPosts]; ok {
		if s := strings.TrimSpace(v); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 {
				return domain.NewValidationError(domain.SettingTagIndexMinPosts, "tag_index_min_posts 须为大于等于 1 的整数")
			}
		}
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO settings (key, value, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			value = excluded.value,
			updated_at = excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	now := formatTime(time.Now().UTC())
	for k, v := range kv {
		if strings.TrimSpace(k) == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx, k, v, now); err != nil {
			return mapSQLiteErr(err)
		}
	}
	return tx.Commit()
}

// HasAdminUser 判断系统是否已完成单管理员账号初始化。
func (s *Store) HasAdminUser(ctx context.Context) (bool, error) {
	var count int
	if err := s.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM admin_users").Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

// CreateAdminUser 创建唯一管理员账号（id = 1，重复创建返回 ErrSetupCompleted）。
func (s *Store) CreateAdminUser(ctx context.Context, username, passwordHash string) (*domain.AdminUser, error) {
	username = strings.TrimSpace(username)
	if username == "" || strings.TrimSpace(passwordHash) == "" {
		return nil, domain.NewValidationError("admin", "管理员用户名与密码哈希不能为空")
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(1) FROM admin_users").Scan(&count); err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, domain.ErrSetupCompleted
	}

	now := time.Now().UTC()
	_, err = tx.ExecContext(ctx,
		"INSERT INTO admin_users (id, username, password_hash, updated_at) VALUES (1, ?, ?, ?)",
		username, passwordHash, formatTime(now),
	)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &domain.AdminUser{
		ID:           1,
		Username:     username,
		PasswordHash: passwordHash,
		UpdatedAt:    now,
	}, nil
}

// GetAdminByUsername 按用户名查询管理员账号。
func (s *Store) GetAdminByUsername(ctx context.Context, username string) (*domain.AdminUser, error) {
	var u domain.AdminUser
	var updatedRaw any
	err := s.readDB.QueryRowContext(ctx,
		"SELECT id, username, password_hash, updated_at FROM admin_users WHERE username = ?",
		strings.TrimSpace(username),
	).Scan(&u.ID, &u.Username, &u.PasswordHash, &updatedRaw)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	u.UpdatedAt = parseTime(updatedRaw)
	return &u, nil
}

// GetAdminByID 按 ID 查询管理员账号。
func (s *Store) GetAdminByID(ctx context.Context, id int64) (*domain.AdminUser, error) {
	var u domain.AdminUser
	var updatedRaw any
	err := s.readDB.QueryRowContext(ctx,
		"SELECT id, username, password_hash, updated_at FROM admin_users WHERE id = ?",
		id,
	).Scan(&u.ID, &u.Username, &u.PasswordHash, &updatedRaw)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	u.UpdatedAt = parseTime(updatedRaw)
	return &u, nil
}

// UpdateAdminPassword 更新管理员密码哈希并在同一事务内吊销全部既有会话。
func (s *Store) UpdateAdminPassword(ctx context.Context, id int64, passwordHash string) error {
	if strings.TrimSpace(passwordHash) == "" {
		return domain.NewValidationError("password_hash", "密码哈希不能为空")
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		"UPDATE admin_users SET password_hash = ?, updated_at = ? WHERE id = ?",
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
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// CreateSession 持久化新的管理员会话（仅存 Token 哈希）。
func (s *Store) CreateSession(ctx context.Context, sess *domain.Session) error {
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = time.Now().UTC()
	}
	_, err := s.writeDB.ExecContext(ctx,
		"INSERT INTO sessions (token_hash, user_id, user_agent, ip_addr, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		sess.TokenHash, sess.UserID, sess.UserAgent, sess.IPAddr, formatTime(sess.ExpiresAt), formatTime(sess.CreatedAt),
	)
	return mapSQLiteErr(err)
}

// GetSessionByTokenHash 按 Token 哈希查询会话记录。
func (s *Store) GetSessionByTokenHash(ctx context.Context, tokenHash string) (*domain.Session, error) {
	var sess domain.Session
	var expRaw, createdRaw any
	err := s.readDB.QueryRowContext(ctx,
		"SELECT token_hash, user_id, user_agent, ip_addr, expires_at, created_at FROM sessions WHERE token_hash = ?",
		tokenHash,
	).Scan(&sess.TokenHash, &sess.UserID, &sess.UserAgent, &sess.IPAddr, &expRaw, &createdRaw)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	sess.ExpiresAt = parseTime(expRaw)
	sess.CreatedAt = parseTime(createdRaw)
	return &sess, nil
}

// DeleteSession 注销单条会话。
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.writeDB.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
	return err
}

// CleanExpiredSessions 清理已过期会话并返回删除条数。
func (s *Store) CleanExpiredSessions(ctx context.Context) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", formatTime(time.Now().UTC()))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GetDashboardStats 汇总后台概览页所需统计数字。
func (s *Store) GetDashboardStats(ctx context.Context) (*domain.DashboardStats, error) {
	var stats domain.DashboardStats
	err := s.readDB.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(1) FROM posts WHERE status = 'published'),
			(SELECT COUNT(1) FROM posts WHERE status = 'draft'),
			(SELECT COUNT(1) FROM categories),
			(SELECT COUNT(1) FROM tags),
			(SELECT COUNT(1) FROM pages),
			(SELECT COUNT(1) FROM media),
			(SELECT COALESCE(SUM(views), 0) FROM posts),
			(SELECT COALESCE(SUM(likes), 0) FROM posts),
			(SELECT COUNT(1) FROM comments),
			(SELECT COUNT(1) FROM comments WHERE status = 'pending'),
			(SELECT COUNT(1) FROM notification_channels WHERE enabled = 1),
			(SELECT COUNT(1) FROM users),
			(SELECT COUNT(1) FROM users WHERE status = 'active')
	`).Scan(
		&stats.PublishedPosts,
		&stats.DraftPosts,
		&stats.Categories,
		&stats.Tags,
		&stats.Pages,
		&stats.Media,
		&stats.TotalViews,
		&stats.TotalLikes,
		&stats.TotalComments,
		&stats.PendingComments,
		&stats.EnabledNotifyChannels,
		&stats.TotalUsers,
		&stats.ActiveUsers,
	)
	if err != nil {
		return nil, err
	}
	return &stats, nil
}
