package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // 注册纯 Go SQLite 驱动（零 CGO）

	"zblog/internal/domain"
	"zblog/migrations"
)

// timeLayout 采用固定长度 UTC ISO-8601 格式，保证 SQLite 字符串排序与时间顺序完全一致。
const timeLayout = "2006-01-02T15:04:05.000000Z"

// 编译期断言 Store 完整实现 domain.Store 契约。
var _ domain.Store = (*Store)(nil)

// Store 实现基于 SQLite WAL 读写分离连接池的持久化仓储。
type Store struct {
	writeDB *sql.DB
	readDB  *sql.DB
}

// Open 初始化 SQLite WAL 连接池、执行幂等内嵌迁移并返回读写分离 Store。
func Open(ctx context.Context, dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, domain.NewValidationError("db_path", "数据库路径不能为空")
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("解析数据库路径失败: %w", err)
	}

	writeDSN := buildDSN(absPath, false)
	writeDB, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 写连接池失败: %w", err)
	}
	// 严格串行化写入连接，避免高并发场景触发 SQLITE_BUSY 争用。
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)

	if err := writeDB.PingContext(ctx); err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("探测 SQLite 写库失败: %w", err)
	}

	// 显式确认关键 PRAGMA 生效。
	initPragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA temp_store = MEMORY;",
	}
	for _, stmt := range initPragmas {
		if _, err := writeDB.ExecContext(ctx, stmt); err != nil {
			_ = writeDB.Close()
			return nil, fmt.Errorf("执行 %s 失败: %w", stmt, err)
		}
	}

	if err := runMigrations(ctx, writeDB); err != nil {
		_ = writeDB.Close()
		return nil, err
	}

	readDSN := buildDSN(absPath, true)
	readDB, err := sql.Open("sqlite", readDSN)
	if err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("打开 SQLite 只读连接池失败: %w", err)
	}
	readDB.SetMaxOpenConns(4)
	readDB.SetMaxIdleConns(4)

	if err := readDB.PingContext(ctx); err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		return nil, fmt.Errorf("探测 SQLite 读库失败: %w", err)
	}

	return &Store{
		writeDB: writeDB,
		readDB:  readDB,
	}, nil
}

// Ping 检查数据库读写连接是否健康（供 /healthz 探针调用）。
func (s *Store) Ping(ctx context.Context) error {
	var one int
	if err := s.readDB.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("SQLite 只读探活失败: %w", err)
	}
	if err := s.writeDB.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("SQLite 写库探活失败: %w", err)
	}
	return nil
}

// Checkpoint 在优雅退出前执行 WAL TRUNCATE 检查点合并日志。
func (s *Store) Checkpoint(ctx context.Context) error {
	var busy, logFrames, checkpointed int
	err := s.writeDB.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed)
	if err != nil {
		return fmt.Errorf("执行 WAL Checkpoint 失败: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("SQLite WAL Checkpoint 未完成（仍有活动事务阻塞: busy=%d, log=%d, checkpointed=%d）", busy, logFrames, checkpointed)
	}
	return nil
}

// Close 关闭读写连接池。
func (s *Store) Close() error {
	var errs []error
	if s.readDB != nil {
		if err := s.readDB.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.writeDB != nil {
		if err := s.writeDB.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func buildDSN(absPath string, readOnly bool) string {
	// 对路径中的特殊字符（如空格、?、#）做安全 URL 编码。
	u := &url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(absPath),
	}
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "temp_store(MEMORY)")
	if readOnly {
		q.Set("mode", "ro")
		q.Add("_pragma", "query_only(ON)")
	} else {
		q.Set("_txlock", "immediate")
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "synchronous(NORMAL)")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func runMigrations(ctx context.Context, db *sql.DB) error {
	const createMeta = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version    TEXT PRIMARY KEY,
	applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);`
	if _, err := db.ExecContext(ctx, createMeta); err != nil {
		return fmt.Errorf("创建迁移元数据表失败: %w", err)
	}

	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return fmt.Errorf("读取内嵌迁移脚本失败: %w", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)

	for _, name := range files {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("开启迁移事务 %s 失败: %w", name, err)
		}
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(1) FROM schema_migrations WHERE version = ?", name).Scan(&exists); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("查询迁移版本 %s 失败: %w", name, err)
		}
		if exists > 0 {
			_ = tx.Rollback()
			continue
		}

		rawSQL, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("读取迁移文件 %s 失败: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, string(rawSQL)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("执行迁移脚本 %s 失败: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)", name, formatTime(time.Now().UTC())); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("记录迁移版本 %s 失败: %w", name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("提交迁移事务 %s 失败: %w", name, err)
		}
	}
	return nil
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		t = time.Now().UTC()
	}
	return t.UTC().Format(timeLayout)
}

func formatTimePtr(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Format(timeLayout)
}

func parseTime(raw any) time.Time {
	switch v := raw.(type) {
	case time.Time:
		return v.UTC()
	case []byte:
		return parseTimeString(string(v))
	case string:
		return parseTimeString(v)
	default:
		return time.Time{}
	}
}

func parseTimePtr(raw any) *time.Time {
	if raw == nil {
		return nil
	}
	t := parseTime(raw)
	if t.IsZero() {
		return nil
	}
	return &t
}

func parseTimeString(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	layouts := []string{
		timeLayout,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func marshalJSONString(v any, fallback string) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return fallback
	}
	return string(b)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func mapSQLiteErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrNotFound
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "UNIQUE constraint failed"),
		strings.Contains(msg, "PRIMARY KEY constraint failed"):
		return fmt.Errorf("%w: %v", domain.ErrConflict, err)
	case strings.Contains(msg, "CHECK constraint failed"),
		strings.Contains(msg, "FOREIGN KEY constraint failed"),
		strings.Contains(msg, "NOT NULL constraint failed"):
		return fmt.Errorf("%w: %v", domain.ErrValidation, err)
	default:
		return err
	}
}

func normalizeRedirectPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if p != "/" && !strings.HasSuffix(p, "/") && !hasRedirectFileExtension(p) {
		p += "/"
	}
	return p
}

func hasRedirectFileExtension(p string) bool {
	if p == "" || strings.HasSuffix(p, "/") {
		return false
	}
	base := p
	if idx := strings.LastIndexByte(p, '/'); idx >= 0 {
		base = p[idx+1:]
	}
	dot := strings.LastIndexByte(base, '.')
	return dot > 0 && dot < len(base)-1
}
