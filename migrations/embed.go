package migrations

import "embed"

// FS 内嵌全部递增编号的 SQLite 数据库迁移脚本。
//
//go:embed *.sql
var FS embed.FS
