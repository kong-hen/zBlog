package web

import (
	"path"
	"strings"
)

// resolveCanonicalRedirect 在内存中一次算净规范化路径与历史 301 重定向，确保全程单跳 301（零链式跳转）。
// 规则：
// 1. 合并连续斜杠（如 //posts//hello/ -> /posts/hello/）；
// 2. 收敛显式 /index.html（如 /index.html -> /、/posts/foo/index.html -> /posts/foo/）；
// 3. 非文件扩展名路由路径大写转小写；
// 4. 收敛第 1 页分页（/page/1[/] -> /、/{categories|tags}/{slug}/page/1[/] -> /{categories|tags}/{slug}/）；
// 5. 目录路径缺尾斜杠时试探补 /；
// 6. 若规范化路径命中内存 redirects 表，直接替换为最终目标（单跳直达）；
// 7. 保留原 Query String 并严格校验防开放重定向。
func resolveCanonicalRedirect(
	rawPath string,
	rawQuery string,
	staticExists func(urlPath string) bool,
	lookupRedirect func(urlPath string) (string, int, bool),
) (location string, statusCode int, shouldRedirect bool) {
	if rawPath == "" || strings.ContainsRune(rawPath, '\\') || strings.ContainsAny(rawPath, "\r\n") {
		return "", 0, false
	}

	norm := collapseSlashes(rawPath)

	// 收敛显式 /index.html（大小写不敏感）。
	lower := strings.ToLower(norm)
	if lower == "/index.html" {
		norm = "/"
	} else if strings.HasSuffix(lower, "/index.html") {
		norm = norm[:len(norm)-len("index.html")]
	}

	// 非文件扩展名路径及 /posts/* 文章路径统一小写化（保留根级 /{indexnow_key}.txt 等带扩展名文件大小写）。
	if !hasFileExtension(norm) || strings.HasPrefix(strings.ToLower(norm), "/posts/") {
		if lowered := strings.ToLower(norm); lowered != norm {
			norm = lowered
		}
	}

	// 若规范化后的文章路径末尾误带斜杠（如 /posts/hello.html/ 或 /posts/hello.md/），直接收敛去尾斜杠。
	if strings.HasPrefix(norm, "/posts/") && (strings.HasSuffix(norm, ".html/") || strings.HasSuffix(norm, ".md/")) {
		norm = strings.TrimSuffix(norm, "/")
	}

	// 收敛第 1 页分页至目录根路径。
	if collapsedPage, changed := collapseFirstPagePath(norm); changed {
		norm = collapsedPage
	}

	// 兼容旧目录型文章路径（/posts/{slug} 或 /posts/{slug}/），单跳跳转至 /posts/{slug}.html 或最终改名目标。
	candidate := norm
	redirectHit := false
	redirectCode := 301

	normalizeCode := func(code int) int {
		if code == 308 {
			return 308
		}
		return 301
	}

	if legacySlug, isLegacyPost := extractLegacyPostSlug(norm); isLegacyPost {
		htmlPath := "/posts/" + legacySlug + ".html"
		if target, code, ok := lookupRedirect(htmlPath); ok {
			candidate = target
			redirectCode = normalizeCode(code)
			redirectHit = true
		} else if target, code, ok := lookupRedirect("/posts/" + legacySlug + "/"); ok {
			candidate = target
			redirectCode = normalizeCode(code)
			redirectHit = true
		} else if target, code, ok := lookupRedirect("/posts/" + legacySlug); ok {
			candidate = target
			redirectCode = normalizeCode(code)
			redirectHit = true
		} else if staticExists(htmlPath) {
			candidate = htmlPath
		}
	} else if candidate != "/" && !strings.HasSuffix(candidate, "/") && !hasFileExtension(candidate) {
		// 对非根且无扩展名、缺少尾斜杠的路径试探目录形式（优先查 redirects 表，再查静态存在性）。
		withSlash := candidate + "/"
		if target, code, ok := lookupRedirect(withSlash); ok {
			candidate = target
			redirectCode = normalizeCode(code)
			redirectHit = true
		} else if staticExists(withSlash) {
			candidate = withSlash
		}
	}

	// 若规范化后的路径直接命中内存 redirects 表，一步替换为最终目标（彻底消除多跳跳转）。
	if !redirectHit {
		if target, code, ok := lookupRedirect(candidate); ok {
			candidate = target
			redirectCode = normalizeCode(code)
			redirectHit = true
		} else if strings.HasPrefix(candidate, "/posts/") && strings.HasSuffix(candidate, ".md") && !staticExists(candidate) {
			// 兼容文章改名重定向：当 /posts/{old}.md 无静态文件时，复用 /posts/{old}.html 重定向映射单跳跳转至 /posts/{new}.md。
			oldSlug := strings.TrimSuffix(strings.TrimPrefix(candidate, "/posts/"), ".md")
			if oldSlug != "" && !strings.ContainsRune(oldSlug, '/') {
				if target, code, ok := lookupRedirect("/posts/" + oldSlug + ".html"); ok {
					restTarget := strings.TrimPrefix(target, "/posts/")
					if strings.HasPrefix(target, "/posts/") && strings.HasSuffix(target, ".html") && !strings.ContainsRune(restTarget, '/') && len(restTarget) > len(".html") {
						candidate = strings.TrimSuffix(target, ".html") + ".md"
						redirectCode = normalizeCode(code)
						redirectHit = true
					}
				}
			}
		}
	}

	if candidate == rawPath {
		return "", 0, false
	}

	// 仅在目标实际存在、或命中 redirects 表时发出跳转；避免为根本不存在的死链制造无意义重定向（让其直落 404）。
	if !redirectHit && !staticExists(candidate) {
		return "", 0, false
	}

	if !isSafeRedirectTarget(candidate) {
		return "", 0, false
	}
	if rawQuery != "" {
		return candidate + "?" + rawQuery, redirectCode, true
	}
	return candidate, redirectCode, true
}

func collapseSlashes(p string) string {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	var b strings.Builder
	b.Grow(len(p))
	prevSlash := false
	for i := 0; i < len(p); i++ {
		ch := p[i]
		if ch == '/' {
			if prevSlash {
				continue
			}
			prevSlash = true
		} else {
			prevSlash = false
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func hasFileExtension(p string) bool {
	if p == "" || strings.HasSuffix(p, "/") {
		return false
	}
	base := path.Base(p)
	dot := strings.LastIndexByte(base, '.')
	return dot > 0 && dot < len(base)-1
}

func collapseFirstPagePath(p string) (string, bool) {
	if p == "/page/1" || p == "/page/1/" {
		return "/", true
	}
	for _, prefix := range []string{"/categories/", "/tags/"} {
		if !strings.HasPrefix(p, prefix) {
			continue
		}
		rest := strings.TrimPrefix(p, prefix)
		trimmed := strings.TrimSuffix(rest, "/")
		segs := strings.Split(trimmed, "/")
		if len(segs) == 3 && segs[0] != "" && segs[1] == "page" && segs[2] == "1" {
			return prefix + segs[0] + "/", true
		}
	}
	return p, false
}

// isSafeRedirectTarget 校验重定向目标必须为单斜杠开头的站内相对路径，杜绝 //evil.com 类开放重定向。
func isSafeRedirectTarget(target string) bool {
	if target == "" || !strings.HasPrefix(target, "/") {
		return false
	}
	if strings.HasPrefix(target, "//") {
		return false
	}
	if strings.ContainsAny(target, "\\\r\n") {
		return false
	}
	return true
}

func extractLegacyPostSlug(norm string) (string, bool) {
	if !strings.HasPrefix(norm, "/posts/") {
		return "", false
	}
	rest := strings.TrimPrefix(norm, "/posts/")
	rest = strings.TrimSuffix(rest, "/")
	if rest == "" || strings.ContainsRune(rest, '/') || hasFileExtension("/posts/"+rest) {
		return "", false
	}
	return rest, true
}
