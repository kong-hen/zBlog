package owo

import (
	"encoding/json"
	stdhtml "html"
	"io/fs"
	"regexp"
	"strings"

	joelite "zblog/themes/joe-lite"
)

const (
	// ManifestRelPath 是 joe-lite 嵌入文件系统中的表情清单相对路径。
	ManifestRelPath = "assets/owo/owo.json"

	legacyPaopao = "::("
	legacyAru    = ":@("
)

var allowedSrcRegexp = regexp.MustCompile(`^/assets/owo/(paopao|aru)/[A-Za-z0-9_]+\.png$`)

// Group 表示一组表情配置（如「泡泡」「阿鲁」）。
type Group struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Items []Item `json:"items"`
}

// Item 表示单个表情项。
type Item struct {
	Label string `json:"label"`
	Code  string `json:"code"`
	Icon  string `json:"icon"`
}

type registry struct {
	rawJSON     []byte
	paopao      map[string]Item
	aru         map[string]Item
	validAssets map[string]struct{}
}

var defaultReg = mustLoadRegistry()

func mustLoadRegistry() *registry {
	raw, err := fs.ReadFile(joelite.FS, ManifestRelPath)
	if err != nil {
		panic("读取内置表情清单失败: " + err.Error())
	}
	var groups []Group
	if err := json.Unmarshal(raw, &groups); err != nil {
		panic("解析内置表情清单失败: " + err.Error())
	}
	reg := &registry{
		rawJSON:     raw,
		paopao:      make(map[string]Item, 80),
		aru:         make(map[string]Item, 80),
		validAssets: make(map[string]struct{}, len(groups)*70),
	}
	for _, g := range groups {
		for _, it := range g.Items {
			switch g.Key {
			case "paopao":
				reg.paopao[it.Label] = it
			case "aru":
				reg.aru[it.Label] = it
			}
			if strings.HasPrefix(it.Icon, "/assets/") {
				reg.validAssets[strings.TrimPrefix(it.Icon, "/assets/")] = struct{}{}
			}
		}
	}
	return reg
}

// ManifestJSON 返回内置表情清单 owo.json 的原始字节副本。
func ManifestJSON() []byte {
	out := make([]byte, len(defaultReg.rawJSON))
	copy(out, defaultReg.rawJSON)
	return out
}

// AllowedSrcRegexp 返回允许的表情图片 src 正则（用于消毒策略白名单）。
func AllowedSrcRegexp() *regexp.Regexp {
	return allowedSrcRegexp
}

// IsValidAssetPath 判断给定 /assets/ 下的相对路径（如 owo/paopao/xxx.png）是否为合法的内置表情图片。
func IsValidAssetPath(rel string) bool {
	_, ok := defaultReg.validAssets[rel]
	return ok
}

// OpenAsset 从嵌入主题文件系统中读取已校验过的表情资源内容。
func OpenAsset(rel string) ([]byte, error) {
	return fs.ReadFile(joelite.FS, "assets/"+rel)
}

// ReplaceHTML 将 HTML 正文中的泡泡与阿鲁表情短码安全替换为行内 <img> 标签。
// 自动跳过 HTML 标签内部以及 <pre>...</pre>、<code>...</code> 代码块内的文本。
func ReplaceHTML(input string) string {
	if !maybeHasShortcode(input) {
		return input
	}

	var out strings.Builder
	out.Grow(len(input) + 128)

	n := len(input)
	i := 0
	skipDepth := 0

	for i < n {
		if input[i] == '<' {
			end := findTagEnd(input, i)
			tag := input[i : end+1]
			out.WriteString(tag)
			skipDepth = updateCodeSkipDepth(tag, skipDepth)
			i = end + 1
			continue
		}

		nextTag := strings.IndexByte(input[i:], '<')
		var textSeg string
		if nextTag < 0 {
			textSeg = input[i:]
			i = n
		} else {
			textSeg = input[i : i+nextTag]
			i += nextTag
		}

		if skipDepth > 0 || !maybeHasShortcode(textSeg) {
			out.WriteString(textSeg)
			continue
		}
		out.WriteString(replaceTextSegment(textSeg, false))
	}

	return out.String()
}

// StripShortcodes 将纯文本（如自动摘要原文）中的已注册表情短码转为紧凑的 [名称] 形式。
func StripShortcodes(plain string) string {
	if !maybeHasShortcode(plain) {
		return plain
	}
	return replaceTextSegment(plain, true)
}

func maybeHasShortcode(s string) bool {
	return strings.Contains(s, "::(") || strings.Contains(s, ":@(")
}

func findTagEnd(s string, start int) int {
	n := len(s)
	if strings.HasPrefix(s[start:], "<!--") {
		if idx := strings.Index(s[start+4:], "-->"); idx >= 0 {
			return start + 4 + idx + 2
		}
		return n - 1
	}
	var quote byte
	for i := start + 1; i < n; i++ {
		ch := s[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == '>' {
			return i
		}
	}
	return n - 1
}

func updateCodeSkipDepth(tag string, depth int) int {
	if len(tag) < 3 || tag[0] != '<' {
		return depth
	}
	inner := strings.TrimSpace(tag[1 : len(tag)-1])
	if inner == "" || strings.HasPrefix(inner, "!") || strings.HasPrefix(inner, "?") {
		return depth
	}
	closing := false
	if inner[0] == '/' {
		closing = true
		inner = strings.TrimSpace(inner[1:])
	}
	// 自闭合标签不改变嵌套深度。
	if strings.HasSuffix(inner, "/") {
		return depth
	}
	nameEnd := strings.IndexAny(inner, " \t\r\n/")
	var name string
	if nameEnd < 0 {
		name = inner
	} else {
		name = inner[:nameEnd]
	}
	if strings.EqualFold(name, "pre") || strings.EqualFold(name, "code") {
		if closing {
			if depth > 0 {
				return depth - 1
			}
			return 0
		}
		return depth + 1
	}
	return depth
}

func replaceTextSegment(seg string, plainMode bool) string {
	var out strings.Builder
	out.Grow(len(seg))

	n := len(seg)
	i := 0
	for i < n {
		// 1. 优先识别完整的 $[分组]::(名称) 语法，防止其他分组（如 $[经典表情]::(流泪)）被裸 ::( 误匹配。
		if seg[i] == '$' && strings.HasPrefix(seg[i:], "$[") {
			if closeBracket := strings.Index(seg[i+2:], "]::("); closeBracket > 0 && closeBracket <= 32 {
				groupPrefixEnd := i + 2 + closeBracket + len("]::(")
				if closeParen := strings.IndexByte(seg[groupPrefixEnd:], ')'); closeParen > 0 && closeParen <= 48 {
					groupName := seg[i+2 : i+2+closeBracket]
					label := seg[groupPrefixEnd : groupPrefixEnd+closeParen]
					if item, ok := lookupScoped(groupName, label); ok {
						writeReplacement(&out, item, plainMode)
						i = groupPrefixEnd + closeParen + 1
						continue
					}
					// 未命中的带分组短码整段原样保留，避免落入裸 ::( 分支。
					fullEnd := groupPrefixEnd + closeParen + 1
					out.WriteString(seg[i:fullEnd])
					i = fullEnd
					continue
				}
			}
		}

		// 2. 兼容旧版 Typecho/Joe 裸短码：::(名称) -> 泡泡；:@(名称) -> 阿鲁。
		if strings.HasPrefix(seg[i:], legacyPaopao) {
			if closeParen := strings.IndexByte(seg[i+len(legacyPaopao):], ')'); closeParen > 0 && closeParen <= 48 {
				label := seg[i+len(legacyPaopao) : i+len(legacyPaopao)+closeParen]
				if item, ok := defaultReg.paopao[label]; ok {
					writeReplacement(&out, item, plainMode)
					i += len(legacyPaopao) + closeParen + 1
					continue
				}
			}
		}

		if strings.HasPrefix(seg[i:], legacyAru) {
			if closeParen := strings.IndexByte(seg[i+len(legacyAru):], ')'); closeParen > 0 && closeParen <= 48 {
				label := seg[i+len(legacyAru) : i+len(legacyAru)+closeParen]
				if item, ok := defaultReg.aru[label]; ok {
					writeReplacement(&out, item, plainMode)
					i += len(legacyAru) + closeParen + 1
					continue
				}
			}
		}

		out.WriteByte(seg[i])
		i++
	}
	return out.String()
}

func lookupScoped(groupName, label string) (Item, bool) {
	switch groupName {
	case "泡泡表情":
		it, ok := defaultReg.paopao[label]
		return it, ok
	case "阿鲁表情":
		it, ok := defaultReg.aru[label]
		return it, ok
	default:
		return Item{}, false
	}
}

func writeReplacement(out *strings.Builder, item Item, plainMode bool) {
	if plainMode {
		out.WriteByte('[')
		out.WriteString(item.Label)
		out.WriteByte(']')
		return
	}
	escLabel := stdhtml.EscapeString(item.Label)
	out.WriteString(`<img class="owo-emoji" src="`)
	out.WriteString(item.Icon)
	out.WriteString(`" alt="`)
	out.WriteString(escLabel)
	out.WriteString(`" title="`)
	out.WriteString(escLabel)
	out.WriteString(`" width="24" height="24" loading="lazy" decoding="async">`)
}
