package renderer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"zblog/internal/domain"
	joelite "zblog/themes/joe-lite"
)

var cssOrder = []string{
	"assets/css/tokens.css",
	"assets/css/base.css",
	"assets/css/components.css",
}

type builtAssets struct {
	Manifest      domain.AssetManifest
	ProseCSSURL   string
	CommentsJSURL string
	AuthJSURL     string
	FxJSURL       string
	SearchJSURL   string
	AccountCSSURL string
	AccountJSURL  string
	OwoCSSURL     string
	OwoJSURL      string
	OwoJSONURL    string
	Version       string
}

// buildAssets 从嵌入的 joe-lite 主题中打包、压缩静态资源并生成带 8 位内容哈希的资产清单与模板版本。
func buildAssets(themeFS fs.FS) (builtAssets, error) {
	var cssBuf strings.Builder
	for _, p := range cssOrder {
		b, err := fs.ReadFile(themeFS, p)
		if err != nil {
			return builtAssets{}, fmt.Errorf("读取样式文件 %s 失败: %w", p, err)
		}
		cssBuf.Write(b)
		cssBuf.WriteByte('\n')
	}
	styleBytes := []byte(minifyCSS(cssBuf.String()))

	rawProseCSS, err := fs.ReadFile(themeFS, "assets/css/prose.css")
	if err != nil {
		return builtAssets{}, fmt.Errorf("读取样式文件 assets/css/prose.css 失败: %w", err)
	}
	proseCSSBytes := []byte(minifyCSS(string(rawProseCSS)))

	rawAccCSS, err := fs.ReadFile(themeFS, "assets/css/account.css")
	if err != nil {
		return builtAssets{}, fmt.Errorf("读取样式文件 assets/css/account.css 失败: %w", err)
	}
	accountCSSBytes := []byte(minifyCSS(string(rawAccCSS)))

	appJSBytes, err := readAndTrimJS(themeFS, "assets/js/app.js")
	if err != nil {
		return builtAssets{}, err
	}
	homeJSBytes, err := readAndTrimJS(themeFS, "assets/js/home.js")
	if err != nil {
		return builtAssets{}, err
	}
	postJSBytes, err := readAndTrimJS(themeFS, "assets/js/post.js")
	if err != nil {
		return builtAssets{}, err
	}
	commentsJSBytes, err := readAndTrimJS(themeFS, "assets/js/comments.js")
	if err != nil {
		return builtAssets{}, err
	}
	authJSBytes, err := readAndTrimJS(themeFS, "assets/js/auth.js")
	if err != nil {
		return builtAssets{}, err
	}
	fxJSBytes, err := readAndTrimJS(themeFS, "assets/js/fx.js")
	if err != nil {
		return builtAssets{}, err
	}
	searchJSBytes, err := readAndTrimJS(themeFS, "assets/js/search.js")
	if err != nil {
		return builtAssets{}, err
	}
	accountJSBytes, err := readAndTrimJS(themeFS, "assets/js/account.js")
	if err != nil {
		return builtAssets{}, err
	}
	rawOwoCSS, err := fs.ReadFile(themeFS, "assets/css/owo.css")
	if err != nil {
		return builtAssets{}, fmt.Errorf("读取样式文件 assets/css/owo.css 失败: %w", err)
	}
	owoCSSBytes := []byte(minifyCSS(string(rawOwoCSS)))
	owoJSBytes, err := readAndTrimJS(themeFS, "assets/js/owo.js")
	if err != nil {
		return builtAssets{}, err
	}
	owoJSONBytes, err := fs.ReadFile(themeFS, "assets/owo/owo.json")
	if err != nil {
		return builtAssets{}, fmt.Errorf("读取表情清单 assets/owo/owo.json 失败: %w", err)
	}
	spriteBytes, err := fs.ReadFile(themeFS, "assets/icons/sprite.svg")
	if err != nil {
		return builtAssets{}, fmt.Errorf("读取 SVG Sprite 失败: %w", err)
	}
	spriteBytes = []byte(minifySVG(string(spriteBytes)))

	colorIconsBytes, err := fs.ReadFile(themeFS, "assets/icons/color-icons.svg")
	if err != nil {
		return builtAssets{}, fmt.Errorf("读取彩色 SVG Sprite 失败: %w", err)
	}
	colorIconsBytes = []byte(minifySVG(string(colorIconsBytes)))

	styleFile := makeAssetFile("style.css", styleBytes)
	proseCSSFile := makeAssetFile("prose.css", proseCSSBytes)
	accountCSSFile := makeAssetFile("account.css", accountCSSBytes)
	appFile := makeAssetFile("app.js", appJSBytes)
	homeFile := makeAssetFile("home.js", homeJSBytes)
	postFile := makeAssetFile("post.js", postJSBytes)
	commentsFile := makeAssetFile("comments.js", commentsJSBytes)
	authFile := makeAssetFile("auth.js", authJSBytes)
	fxFile := makeAssetFile("fx.js", fxJSBytes)
	searchFile := makeAssetFile("search.js", searchJSBytes)
	accountJSFile := makeAssetFile("account.js", accountJSBytes)
	owoCSSFile := makeAssetFile("owo.css", owoCSSBytes)
	owoJSFile := makeAssetFile("owo.js", owoJSBytes)
	owoJSONFile := makeAssetFile("owo.json", owoJSONBytes)
	spriteFile := makeAssetFile("sprite.svg", spriteBytes)
	colorIconsFile := makeAssetFile("color-icons.svg", colorIconsBytes)

	manifest := domain.AssetManifest{
		StyleCSS:      styleFile.URLPath,
		AppJS:         appFile.URLPath,
		HomeJS:        homeFile.URLPath,
		PostJS:        postFile.URLPath,
		SpriteSVG:     spriteFile.URLPath,
		ColorIconsSVG: colorIconsFile.URLPath,
		Files: []domain.AssetFile{
			styleFile, proseCSSFile, accountCSSFile, appFile, homeFile, postFile,
			commentsFile, authFile, fxFile, searchFile, accountJSFile,
			owoCSSFile, owoJSFile, owoJSONFile, spriteFile, colorIconsFile,
		},
	}

	version, err := computeTemplateVersion(themeFS, manifest.Files)
	if err != nil {
		return builtAssets{}, err
	}
	return builtAssets{
		Manifest:      manifest,
		ProseCSSURL:   proseCSSFile.URLPath,
		CommentsJSURL: commentsFile.URLPath,
		AuthJSURL:     authFile.URLPath,
		FxJSURL:       fxFile.URLPath,
		SearchJSURL:   searchFile.URLPath,
		AccountCSSURL: accountCSSFile.URLPath,
		AccountJSURL:  accountJSFile.URLPath,
		OwoCSSURL:     owoCSSFile.URLPath,
		OwoJSURL:      owoJSFile.URLPath,
		OwoJSONURL:    owoJSONFile.URLPath,
		Version:       version,
	}, nil
}

func readAndTrimJS(themeFS fs.FS, path string) ([]byte, error) {
	b, err := fs.ReadFile(themeFS, path)
	if err != nil {
		return nil, fmt.Errorf("读取脚本文件 %s 失败: %w", path, err)
	}
	return []byte(minifyJSLight(string(b))), nil
}

func makeAssetFile(logicalName string, content []byte) domain.AssetFile {
	hash8 := shortSHA256(content, 8)
	dot := strings.LastIndexByte(logicalName, '.')
	hashedName := logicalName + "." + hash8
	if dot > 0 {
		hashedName = logicalName[:dot] + "." + hash8 + logicalName[dot:]
	}
	return domain.AssetFile{
		Name:       logicalName,
		HashedName: hashedName,
		URLPath:    "/assets/" + hashedName,
		Content:    content,
	}
}

func shortSHA256(data []byte, hexLen int) string {
	sum := sha256.Sum256(data)
	encoded := hex.EncodeToString(sum[:])
	if hexLen <= 0 || hexLen >= len(encoded) {
		return encoded
	}
	return encoded[:hexLen]
}

// computeTemplateVersion 将全部模板文件与静态资产内容汇总计算确定性版本标识。
func computeTemplateVersion(themeFS fs.FS, assets []domain.AssetFile) (string, error) {
	var paths []string
	err := fs.WalkDir(themeFS, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("扫描模板目录失败: %w", err)
	}
	sort.Strings(paths)

	h := sha256.New()
	_, _ = h.Write([]byte("joe-lite-v1\n"))
	for _, p := range paths {
		b, err := fs.ReadFile(themeFS, p)
		if err != nil {
			return "", fmt.Errorf("读取模板文件 %s 失败: %w", p, err)
		}
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(b)
		_, _ = h.Write([]byte{0})
	}
	for _, a := range assets {
		_, _ = h.Write([]byte(a.HashedName))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(a.Content)
		_, _ = h.Write([]byte{0})
	}
	return "joe-lite-" + hex.EncodeToString(h.Sum(nil))[:16], nil
}

// minifyCSS 执行零依赖且语义安全的 CSS 压缩：
// 剥离块注释、折叠空白并裁剪定界符周围空白，同时完整保留引号内字符串、calc() 运算符空格与伪类前空格。
func minifyCSS(src string) string {
	out := make([]byte, 0, len(src))

	n := len(src)
	var quote byte
	pendingSpace := false

	for i := 0; i < n; i++ {
		ch := src[i]

		// 字符串字面量原样保留，避免误伤 content 或属性选择器中的内容。
		if quote != 0 {
			out = append(out, ch)
			if ch == '\\' && i+1 < n {
				i++
				out = append(out, src[i])
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}

		// 跳过 /* ... */ 注释，非定界符之间补发空白防止相邻词法单元粘连。
		if ch == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i++
			if len(out) > 0 {
				prev := out[len(out)-1]
				if prev != '{' && prev != '}' && prev != ';' && prev != ',' && prev != '(' && prev != ':' && prev != ' ' {
					pendingSpace = true
				}
			}
			continue
		}

		if ch == '"' || ch == '\'' {
			if pendingSpace && len(out) > 0 {
				out = append(out, ' ')
			}
			pendingSpace = false
			quote = ch
			out = append(out, ch)
			continue
		}

		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '\f' {
			pendingSpace = true
			continue
		}

		// 定界符前后可安全省略空格（不触碰 + / - / ( / ) 及冒号前空格，保障 calc() 与后代伪类选择器安全）。
		if ch == '{' || ch == '}' || ch == ';' || ch == ',' {
			pendingSpace = false
			// 移除 } 前紧邻的分号以进一步瘦身。
			if ch == '}' && len(out) > 0 && out[len(out)-1] == ';' {
				out = out[:len(out)-1]
			}
			out = append(out, ch)
			continue
		}

		if pendingSpace && len(out) > 0 {
			last := out[len(out)-1]
			if last != '{' && last != '}' && last != ';' && last != ',' && last != ':' {
				out = append(out, ' ')
			}
		}
		pendingSpace = false
		out = append(out, ch)
	}
	return strings.TrimSpace(string(out))
}

// minifyJSLight 执行零依赖且语义安全的轻量 JS 压缩：
// 剥离单行/块注释、空行与定界符/操作符周围可安全省略的空白，完整保留字符串、嵌套模板字符串、
// 正则字面量、换行符（100% 兼容 ASI）以及冒号后空格（兼容键名结构可读性）。
func minifyJSLight(src string) string {
	n := len(src)
	out := make([]byte, 0, n)

	// tmplStack 记录嵌套模板字符串状态：0 表示处于模板文本中，>0 表示处于 ${...} 表达式的花括号深度。
	var tmplStack []int
	var parenControlStack []bool
	var quote byte
	pendingSpace := false
	lineHasContent := false
	afterControlParen := false
	var prevSig byte
	var prevPrevSig byte
	var lastWord strings.Builder
	var endedWord string

	emitByte := func(b byte) {
		out = append(out, b)
		if b == '\n' {
			lineHasContent = false
			return
		}
		lineHasContent = true
		if b != ' ' && b != '\t' {
			prevPrevSig = prevSig
			prevSig = b
			afterControlParen = false
			endedWord = ""
			if isJSIdentByte(b) {
				lastWord.WriteByte(b)
			} else {
				lastWord.Reset()
			}
		}
	}

	canSkipSpaceAfter := func(b byte) bool {
		switch b {
		case '{', '}', '(', ')', '[', ']', ';', ',', '=', '<', '>', '!', '&', '|', '?', '*', '%', '^', '~':
			return true
		}
		return false
	}
	canSkipSpaceBefore := func(b, next byte) bool {
		switch b {
		case '{', '}', '(', ')', '[', ']', ';', ',', '=', '<', '>', '&', '|', '?', ':', '*', '%', '^', '~':
			return true
		case '!':
			return next == '='
		}
		return false
	}

	for i := 0; i < n; i++ {
		ch := src[i]

		// 普通单/双引号字符串：原样保留。
		if quote != 0 {
			emitByte(ch)
			if ch == '\\' && i+1 < n {
				i++
				emitByte(src[i])
				continue
			}
			if ch == quote {
				quote = 0
				prevSig = ch
				lastWord.Reset()
			}
			continue
		}

		// 模板字符串文本段：原样保留，直到遇未转义反引号或 ${ 进入表达式段。
		if len(tmplStack) > 0 && tmplStack[len(tmplStack)-1] == 0 {
			emitByte(ch)
			if ch == '\\' && i+1 < n {
				i++
				emitByte(src[i])
				continue
			}
			if ch == '`' {
				tmplStack = tmplStack[:len(tmplStack)-1]
				prevSig = '`'
				lastWord.Reset()
				continue
			}
			if ch == '$' && i+1 < n && src[i+1] == '{' {
				i++
				emitByte('{')
				tmplStack[len(tmplStack)-1] = 1
				prevSig = '{'
				lastWord.Reset()
			}
			continue
		}

		// 规范化换行，跳过空行与行尾空白；当行末紧跟 ; , { ( [ 时安全折叠换行以缩减体积。
		if ch == '\r' {
			continue
		}
		if ch == '\n' {
			pendingSpace = false
			if lineHasContent && !canSkipNewlineAfter(prevSig) {
				emitByte('\n')
			}
			continue
		}

		// 水平空白折叠。
		if ch == ' ' || ch == '\t' || ch == '\f' {
			if lineHasContent {
				pendingSpace = true
			}
			continue
		}

		// 单行注释 // ...
		if ch == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			pendingSpace = false
			if lineHasContent && i < n && !canSkipNewlineAfter(prevSig) {
				emitByte('\n')
			}
			continue
		}

		// 块注释 /* ... */
		if ch == '/' && i+1 < n && src[i+1] == '*' {
			hasNL := false
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				if src[i] == '\n' {
					hasNL = true
				}
				i++
			}
			i++
			if hasNL && lineHasContent && !canSkipNewlineAfter(prevSig) {
				pendingSpace = false
				emitByte('\n')
			} else if lineHasContent {
				pendingSpace = true
			}
			continue
		}

		// 按需补发前导空格（不破坏标识符边界、冒号后空格及 +/- 运算符安全）。
		var next byte
		if i+1 < n {
			next = src[i+1]
		}
		if len(out) > 0 && out[len(out)-1] == '\n' && (ch == '}' || ch == ')' || ch == ']' || ch == ',' || ch == ';') {
			out = out[:len(out)-1]
		}
		if pendingSpace && lineHasContent && len(out) > 0 {
			prev := out[len(out)-1]
			if !canSkipSpaceAfter(prev) && !canSkipSpaceBefore(ch, next) {
				out = append(out, ' ')
				endedWord = lastWord.String()
				lastWord.Reset()
			}
		}
		pendingSpace = false

		// 模板表达式花括号深度跟踪：回到 0 即切回模板文本段。
		if len(tmplStack) > 0 && tmplStack[len(tmplStack)-1] > 0 {
			if ch == '{' {
				tmplStack[len(tmplStack)-1]++
			} else if ch == '}' {
				tmplStack[len(tmplStack)-1]--
			}
		}

		// 进入字符串 / 模板字符串 / 正则字面量。
		if ch == '\'' || ch == '"' {
			quote = ch
			emitByte(ch)
			continue
		}
		if ch == '`' {
			tmplStack = append(tmplStack, 0)
			emitByte(ch)
			continue
		}
		kw := lastWord.String()
		if kw == "" {
			kw = endedWord
		}
		if ch == '/' && isRegexPrefix(prevSig, prevPrevSig, kw, afterControlParen) {
			emitByte(ch)
			inClass := false
			for i+1 < n {
				i++
				rc := src[i]
				emitByte(rc)
				if rc == '\\' && i+1 < n {
					i++
					emitByte(src[i])
					continue
				}
				if rc == '[' {
					inClass = true
				} else if rc == ']' {
					inClass = false
				} else if rc == '/' && !inClass {
					break
				}
			}
			prevPrevSig = 0
			prevSig = '/'
			afterControlParen = false
			lastWord.Reset()
			endedWord = ""
			continue
		}

		if ch == '(' {
			parenControlStack = append(parenControlStack, kw == "if" || kw == "while" || kw == "for" || kw == "with")
		}
		emitByte(ch)
		if ch == ')' && len(parenControlStack) > 0 {
			wasCtrl := parenControlStack[len(parenControlStack)-1]
			parenControlStack = parenControlStack[:len(parenControlStack)-1]
			afterControlParen = wasCtrl
		}
	}

	return strings.TrimSpace(string(out))
}

func canSkipNewlineAfter(prev byte) bool {
	switch prev {
	case ';', ',', '{', '(', '[', '=', '?', ':', '&', '|', '>':
		return true
	}
	return false
}

func isJSIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func isRegexPrefix(prevSig, prevPrevSig byte, word string, afterControlParen bool) bool {
	if afterControlParen {
		return true
	}
	if (prevSig == '+' && prevPrevSig == '+') || (prevSig == '-' && prevPrevSig == '-') {
		return false
	}
	switch word {
	case "return", "typeof", "void", "delete", "throw", "case", "in", "of", "new", "else", "do", "yield", "await":
		return true
	}
	if prevSig == 0 {
		return true
	}
	if isJSIdentByte(prevSig) || prevSig == ')' || prevSig == ']' || prevSig == '\'' || prevSig == '"' || prevSig == '`' {
		return false
	}
	return true
}

// minifySVG 去掉每行首尾缩进和空行，保持 SVG 标签结构完整可读。
func minifySVG(src string) string {
	lines := strings.Split(src, "\n")
	var out strings.Builder
	out.Grow(len(src))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		out.WriteString(trimmed)
	}
	return out.String()
}

// defaultThemeFS 暴露默认嵌入的主题文件系统，便于包内构造与测试复用。
func defaultThemeFS() fs.FS {
	return joelite.FS
}
