package adminassets

import "embed"

// FS 打包极简管理后台的全部静态资源（零 Node 构建依赖、零 Emoji 图标）。
//
//go:embed index.html assets/*
var FS embed.FS
