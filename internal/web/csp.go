package web

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"zblog/internal/domain"
	"zblog/internal/renderer"
)

// BuildPublicCSP 根据站点评论提供方与自定义 <head> HTML 动态构造前台公开静态页面的 Content-Security-Policy 头：
//   - 未配置自定义 <script> 且使用 builtin/none 评论时：下发严格脚本策略（仅允许 'self' 与固定防闪白主题脚本 SHA-256 哈希，禁止 'unsafe-inline'）；
//   - 未配置自定义 <script> 但启用 giscus/twikoo/artalk 时：仅精准追加对应外部评论源白名单；
//   - 管理员显式在 custom_head_html 中注入了 <script 时：放宽脚本与统计连接源至 https:，但仍严格锁死 object-src/base-uri/frame-ancestors/form-action。
func BuildPublicCSP(siteCfg domain.SiteConfig, themeInitHash string) string {
	scriptSources := []string{"'self'"}
	styleSources := []string{"'self'", "'unsafe-inline'"}
	connectSources := []string{"'self'"}
	frameSources := []string{"'self'"}

	hasCustomScript := strings.Contains(strings.ToLower(siteCfg.CustomHeadHTML), "<script")
	if hasCustomScript {
		// 存在自定义 <script> 时不得同时输出 'sha256-...'，否则按 W3C CSP 规范浏览器将忽略 'unsafe-inline'。
		scriptSources = append(scriptSources, "'unsafe-inline'", "https:")
		styleSources = append(styleSources, "https:")
		connectSources = append(connectSources, "https:")
		frameSources = append(frameSources, "https:")
	} else if strings.TrimSpace(themeInitHash) != "" {
		scriptSources = append(scriptSources, "'"+strings.TrimSpace(themeInitHash)+"'")
	}

	switch strings.ToLower(strings.TrimSpace(siteCfg.CommentProvider)) {
	case "giscus":
		const giscusOrigin = "https://giscus.app"
		scriptSources = appendUniqueOrigin(scriptSources, giscusOrigin)
		styleSources = appendUniqueOrigin(styleSources, giscusOrigin)
		connectSources = appendUniqueOrigin(connectSources, giscusOrigin)
		frameSources = appendUniqueOrigin(frameSources, giscusOrigin)
	case "twikoo":
		cfg := parseCommentConfigMap(siteCfg.CommentConfigJSON)
		jsOrigin := extractURLOrigin(cfg["js_url"])
		if jsOrigin == "" {
			jsOrigin = "https://unpkg.com"
		}
		scriptSources = appendUniqueOrigin(scriptSources, jsOrigin)
		styleSources = appendUniqueOrigin(styleSources, jsOrigin)
		if envOrigin := extractURLOrigin(cfg["env_id"]); envOrigin != "" {
			connectSources = appendUniqueOrigin(connectSources, envOrigin)
		} else {
			connectSources = appendUniqueOrigin(connectSources, "https:")
		}
	case "artalk":
		cfg := parseCommentConfigMap(siteCfg.CommentConfigJSON)
		if srvOrigin := extractURLOrigin(cfg["server"]); srvOrigin != "" {
			scriptSources = appendUniqueOrigin(scriptSources, srvOrigin)
			styleSources = appendUniqueOrigin(styleSources, srvOrigin)
			connectSources = appendUniqueOrigin(connectSources, srvOrigin)
		}
	}

	directives := []string{
		"default-src 'self'",
		"script-src " + strings.Join(scriptSources, " "),
		"style-src " + strings.Join(styleSources, " "),
		"img-src 'self' data: blob: https: http:",
		"font-src 'self' data:",
		"media-src 'self' https: http:",
		"connect-src " + strings.Join(connectSources, " "),
		"frame-src " + strings.Join(frameSources, " "),
		"object-src 'none'",
		"base-uri 'self'",
		"frame-ancestors 'self'",
		"form-action 'self'",
	}
	return strings.Join(directives, "; ")
}

func resolveInitialPublicCSP(store domain.Store, siteURL string) string {
	var siteCfg domain.SiteConfig
	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if kv, err := store.GetSettings(ctx); err == nil {
			siteCfg = domain.ParseSiteConfig(kv, siteURL)
		}
	}
	return BuildPublicCSP(siteCfg, renderer.ThemeInitScriptSHA256())
}

func parseCommentConfigMap(raw string) map[string]string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil
	}
	return out
}

func extractURLOrigin(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	if strings.ContainsAny(u.Host, ";,% \t\r\n\"'<>") {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return scheme + "://" + u.Host
}

func appendUniqueOrigin(list []string, item string) []string {
	item = strings.TrimSpace(item)
	if item == "" {
		return list
	}
	for _, existing := range list {
		if existing == item {
			return list
		}
	}
	return append(list, item)
}
