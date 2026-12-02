package sqlite

import (
	"context"
	"strings"
	"time"

	"zblog/internal/domain"
)

// RerenderResult 记录历史正文与评论重渲染的扫描及实际更新条数。
type RerenderResult struct {
	PostsScanned    int
	PostsUpdated    int
	PagesScanned    int
	PagesUpdated    int
	CommentsScanned int
	CommentsUpdated int
}

type postRerenderRow struct {
	id          int64
	contentMD   string
	contentHTML string
	tocJSON     string
}

type commentRerenderRow struct {
	id          int64
	contentRaw  string
	contentHTML string
}

// RerenderAllContent 扫描文章、独立页与评论中含表情短码的记录，重渲染 HTML 并仅原地更新 content_html/toc_json（不改动时间戳）。
func (s *Store) RerenderAllContent(
	ctx context.Context,
	renderMD func(context.Context, string) (*domain.RenderedMarkdown, error),
	renderComment func(string) string,
) (RerenderResult, error) {
	var res RerenderResult

	// 1. 收集文章待更新项
	var postUpdates []postRerenderRow
	if renderMD != nil {
		rows, err := s.readDB.QueryContext(ctx, `SELECT id, content_md, content_html, toc_json FROM posts ORDER BY id ASC`)
		if err != nil {
			return res, err
		}
		var loaded []postRerenderRow
		for rows.Next() {
			var r postRerenderRow
			if err := rows.Scan(&r.id, &r.contentMD, &r.contentHTML, &r.tocJSON); err != nil {
				_ = rows.Close()
				return res, err
			}
			loaded = append(loaded, r)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return res, err
		}
		_ = rows.Close()

		res.PostsScanned = len(loaded)
		for _, r := range loaded {
			if !containsEmojiShortcode(r.contentMD) {
				continue
			}
			rendered, err := renderMD(ctx, r.contentMD)
			if err != nil {
				return res, err
			}
			newTOC := marshalJSONString(rendered.TOC, "[]")
			if rendered.HTML != r.contentHTML || newTOC != r.tocJSON {
				postUpdates = append(postUpdates, postRerenderRow{
					id:          r.id,
					contentMD:   r.contentMD,
					contentHTML: rendered.HTML,
					tocJSON:     newTOC,
				})
			}
		}
	}

	// 2. 收集独立页待更新项
	var pageUpdates []postRerenderRow
	if renderMD != nil {
		rows, err := s.readDB.QueryContext(ctx, `SELECT id, content_md, content_html, toc_json FROM pages ORDER BY id ASC`)
		if err != nil {
			return res, err
		}
		var loaded []postRerenderRow
		for rows.Next() {
			var r postRerenderRow
			if err := rows.Scan(&r.id, &r.contentMD, &r.contentHTML, &r.tocJSON); err != nil {
				_ = rows.Close()
				return res, err
			}
			loaded = append(loaded, r)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return res, err
		}
		_ = rows.Close()

		res.PagesScanned = len(loaded)
		for _, r := range loaded {
			if !containsEmojiShortcode(r.contentMD) {
				continue
			}
			rendered, err := renderMD(ctx, r.contentMD)
			if err != nil {
				return res, err
			}
			newTOC := marshalJSONString(rendered.TOC, "[]")
			if rendered.HTML != r.contentHTML || newTOC != r.tocJSON {
				pageUpdates = append(pageUpdates, postRerenderRow{
					id:          r.id,
					contentMD:   r.contentMD,
					contentHTML: rendered.HTML,
					tocJSON:     newTOC,
				})
			}
		}
	}

	// 3. 收集评论待更新项
	var commentUpdates []commentRerenderRow
	if renderComment != nil {
		rows, err := s.readDB.QueryContext(ctx, `SELECT id, content_raw, content_html FROM comments ORDER BY id ASC`)
		if err != nil {
			return res, err
		}
		var loaded []commentRerenderRow
		for rows.Next() {
			var r commentRerenderRow
			if err := rows.Scan(&r.id, &r.contentRaw, &r.contentHTML); err != nil {
				_ = rows.Close()
				return res, err
			}
			loaded = append(loaded, r)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return res, err
		}
		_ = rows.Close()

		res.CommentsScanned = len(loaded)
		for _, r := range loaded {
			if !containsEmojiShortcode(r.contentRaw) {
				continue
			}
			newHTML := renderComment(r.contentRaw)
			if newHTML != r.contentHTML {
				commentUpdates = append(commentUpdates, commentRerenderRow{
					id:          r.id,
					contentRaw:  r.contentRaw,
					contentHTML: newHTML,
				})
			}
		}
	}

	if len(postUpdates) == 0 && len(pageUpdates) == 0 && len(commentUpdates) == 0 {
		return res, nil
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()

	var postsUpdated, pagesUpdated, commentsUpdated int
	for _, u := range postUpdates {
		execRes, err := tx.ExecContext(ctx, `UPDATE posts SET content_html = ?, toc_json = ? WHERE id = ? AND content_md = ?`, u.contentHTML, u.tocJSON, u.id, u.contentMD)
		if err != nil {
			return res, err
		}
		if n, _ := execRes.RowsAffected(); n > 0 {
			postsUpdated++
		}
	}
	for _, u := range pageUpdates {
		execRes, err := tx.ExecContext(ctx, `UPDATE pages SET content_html = ?, toc_json = ? WHERE id = ? AND content_md = ?`, u.contentHTML, u.tocJSON, u.id, u.contentMD)
		if err != nil {
			return res, err
		}
		if n, _ := execRes.RowsAffected(); n > 0 {
			pagesUpdated++
		}
	}
	for _, u := range commentUpdates {
		execRes, err := tx.ExecContext(ctx, `UPDATE comments SET content_html = ? WHERE id = ? AND content_raw = ?`, u.contentHTML, u.id, u.contentRaw)
		if err != nil {
			return res, err
		}
		if n, _ := execRes.RowsAffected(); n > 0 {
			commentsUpdated++
		}
	}

	if postsUpdated > 0 || pagesUpdated > 0 {
		// 重渲染正文 HTML 后清空模板版本标记，确保服务下次启动时自动触发 L2 全量静态化重建。
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO settings (key, value, updated_at)
			VALUES (?, '', ?)
			ON CONFLICT(key) DO UPDATE SET value = '', updated_at = excluded.updated_at`,
			domain.SettingLastTemplateVersion, formatTime(time.Now().UTC()),
		); err != nil {
			return res, err
		}
	}

	if err := tx.Commit(); err != nil {
		return res, err
	}

	res.PostsUpdated = postsUpdated
	res.PagesUpdated = pagesUpdated
	res.CommentsUpdated = commentsUpdated
	return res, nil
}

func containsEmojiShortcode(s string) bool {
	return strings.Contains(s, "::(") || strings.Contains(s, ":@(")
}
