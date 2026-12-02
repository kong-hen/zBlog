package joelite

import "embed"

// FS 内嵌 Joe 轻量化高还原主题的全部模板、原生样式、脚本与 SVG 图标雪碧图。
//
//go:embed templates assets
var FS embed.FS
