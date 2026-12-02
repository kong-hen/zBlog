package markdown

import (
	"bytes"
	"context"
	"fmt"
	stdhtml "html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	highlighting "github.com/yuin/goldmark-highlighting/v2"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"zblog/internal/domain"
	"zblog/internal/owo"
)

const (
	defaultAutoSummaryRunes = 140
	wordsPerMinute          = 300
)

var (
	// urlStripRegexp 用于从自动摘要纯文本中剥离裸露 URL。
	urlStripRegexp = regexp.MustCompile(`https?://[^\s<>()]+`)

	// bluemonday 严格属性白名单正则。
	reSafeID          = regexp.MustCompile(`^[\p{L}\p{N}_:.-]{1,128}$`)
	reFootnoteID      = regexp.MustCompile(`^(fn|fnref):[a-zA-Z0-9_.-]{1,64}$`)
	reAnchorTag       = regexp.MustCompile(`(?is)<a\b[^>]*>`)
	reAttrTargetBlank = regexp.MustCompile(`(?i)\btarget\s*=\s*"_blank"`)
	reAttrRelExact    = regexp.MustCompile(`(?i)\brel\s*=\s*"([^"]*)"`)
	reSafeLangClass = regexp.MustCompile(`^language-[a-zA-Z0-9_+-]{1,32}$`)
	rePreClass      = regexp.MustCompile(`^(chroma|language-[a-zA-Z0-9_+-]{1,32})(\s+(chroma|language-[a-zA-Z0-9_+-]{1,32}))*$`)
	reDivClass      = regexp.MustCompile(`^(code-block|code-header|footnotes)$`)
	reSpanClass     = regexp.MustCompile(`^(code-dots|code-dot(\s+code-dot-(red|yellow|green))?|code-lang|chroma|line|cl|ln|lnt|hl|w|err|lnlinks|lntd|lntable|[a-z][a-z0-9]{0,3})$`)
	reLinkClass     = regexp.MustCompile(`^(footnote-ref|footnote-backref)$`)
	reLinkRole      = regexp.MustCompile(`^(doc-noteref|doc-backlink)$`)
	reDigits        = regexp.MustCompile(`^[0-9]{1,5}$`)
	reTextAlign     = regexp.MustCompile(`^(left|center|right)$`)
	reImgLoading    = regexp.MustCompile(`^(lazy|eager)$`)
	reImgDecoding   = regexp.MustCompile(`^(async|sync|auto)$`)
	reImgClass      = regexp.MustCompile(`^owo-emoji$`)
	reTargetBlank   = regexp.MustCompile(`^_blank$`)
	reRelExternal   = regexp.MustCompile(`^noopener noreferrer$`)
	reSafeMediaURL  = regexp.MustCompile("(?i)^(?:/(?:[^/\\\\\\x00-\\x1f\\x7f][^\\x00-\\x1f\\x7f]*)?|https?://[^\\x00-\\x1f\\x7f]+)$")
	reButtonType    = regexp.MustCompile(`^button$`)
	reButtonClass   = regexp.MustCompile(`^code-copy$`)
	reCopyAriaLabel = regexp.MustCompile(`^复制代码$`)
	reCopyDataLabel = regexp.MustCompile(`^复制$`)
	reCheckboxType  = regexp.MustCompile(`^checkbox$`)
	reBoolAttr      = regexp.MustCompile(`^(|disabled|checked)$`)
	reTaskAriaLabel = regexp.MustCompile(`^(已完成|未完成)$`)
	reAriaHidden    = regexp.MustCompile(`^true$`)
	reZeroTabIndex  = regexp.MustCompile(`^0$`)
	reEndnotesRole  = regexp.MustCompile(`^doc-endnotes$`)
	reSafeDownload  = regexp.MustCompile(`^[^/\\\r\n]{0,180}$`)
	reMediaFlagAttr = regexp.MustCompile(`^(|controls|playsinline|muted|loop)$`)
	reMediaPreload  = regexp.MustCompile(`^(none|metadata)$`)
	reMediaLazyLoad = regexp.MustCompile(`^lazy$`)
	reSourceType    = regexp.MustCompile(`^(video|audio)/[a-zA-Z0-9.+-]{1,48}$`)
)

// MediaLookup 抽象批量查询本地媒体尺寸的最小依赖接口（由 domain.Store 满足）。
type MediaLookup interface {
	GetMediaByStoragePaths(ctx context.Context, paths []string) (map[string]domain.Media, error)
}

// Options 配置 Markdown 渲染管线。
type Options struct {
	// SiteURL 为站点规范基址，用于识别站内同源链接保持 dofollow，外部链接自动附加 noopener noreferrer。
	SiteURL string
	// MediaLookup 用于批量查询正文引用的 /uploads/... 图片宽高以消除 CLS；可为 nil。
	MediaLookup MediaLookup
}

// Renderer 实现 domain.MarkdownRenderer 接口（Goldmark + GFM + Chroma + AST TOC + 严格白名单消毒）。
type Renderer struct {
	md          goldmark.Markdown
	sanitizer   *bluemonday.Policy
	siteHost    string
	mediaLookup MediaLookup
}

// 编译期接口契约检查。
var _ domain.MarkdownRenderer = (*Renderer)(nil)

// New 创建线程安全的 Markdown 渲染器实例。
func New(opts Options) *Renderer {
	var siteHost string
	if raw := strings.TrimSpace(opts.SiteURL); raw != "" {
		if u, err := url.Parse(raw); err == nil {
			siteHost = strings.ToLower(u.Host)
		}
	}

	md := goldmark.New(
		goldmark.WithExtensions(
			extension.GFM,
			extension.Footnote,
			highlighting.NewHighlighting(
				highlighting.WithStyle("github"),
				highlighting.WithFormatOptions(
					chromahtml.WithClasses(true),
					chromahtml.TabWidth(4),
				),
				highlighting.WithWrapperRenderer(renderCodeBlockWrapper),
			),
		),
		goldmark.WithRendererOptions(
			// 允许解析安全语义内联 HTML（如 <kbd>/<details>/<sup>），随后统一由 bluemonday 严格白名单消毒。
			html.WithUnsafe(),
			// 以更高优先级（400 < 默认 500）覆写 GFM 任务列表复选框渲染器，补齐无障碍名称通过 Lighthouse label 审计。
			renderer.WithNodeRenderers(
				util.Prioritized(&accessibleTaskCheckBoxRenderer{}, 400),
			),
		),
	)

	return &Renderer{
		md:          md,
		sanitizer:   buildSanitizePolicy(),
		siteHost:    siteHost,
		mediaLookup: opts.MediaLookup,
	}
}

// Render 将原始 Markdown 预编译为安全 HTML、静态 TOC、字数、阅读时长与干净首段摘要。
func (r *Renderer) Render(ctx context.Context, md string) (*domain.RenderedMarkdown, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	source := []byte(md)
	doc := r.md.Parser().Parse(text.NewReader(source))

	// 第一阶段：遍历 AST 完成 H1 降级、去重标题锚点与 TOC 提取、链接属性标记及本地图片路径收集。
	var (
		toc         []domain.TOCItem
		usedIDs     = make(map[string]struct{})
		headingSeq  int
		localImages []imageRef
		pathSeen    = make(map[string]struct{})
		uniquePaths []string
	)

	err := ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.Heading:
			// 正文内一级标题统一降级为 H2，确保文章页全局唯一 H1。
			if n.Level == 1 {
				n.Level = 2
			}
			headingSeq++
			headingText := strings.TrimSpace(extractNodeText(n, source))
			id := generateUniqueHeadingID(headingText, headingSeq, usedIDs)
			n.SetAttributeString("id", []byte(id))
			if n.Level >= 2 && n.Level <= 4 && headingText != "" {
				toc = append(toc, domain.TOCItem{
					ID:    id,
					Text:  headingText,
					Level: n.Level,
				})
			}

		case *ast.Link:
			if r.isExternalURL(string(n.Destination)) {
				n.SetAttributeString("target", []byte("_blank"))
				n.SetAttributeString("rel", []byte("noopener noreferrer"))
			}

		case *ast.AutoLink:
			if n.AutoLinkType == ast.AutoLinkURL && r.isExternalURL(string(n.URL(source))) {
				n.SetAttributeString("target", []byte("_blank"))
				n.SetAttributeString("rel", []byte("noopener noreferrer"))
			}

		case *ast.Image:
			// 所有正文图片默认启用懒加载与异步解码，减少首屏阻塞。
			n.SetAttributeString("loading", []byte("lazy"))
			n.SetAttributeString("decoding", []byte("async"))
			if storagePath, ok := r.extractLocalUploadPath(string(n.Destination)); ok {
				localImages = append(localImages, imageRef{node: n, storagePath: storagePath})
				if _, exists := pathSeen[storagePath]; !exists {
					pathSeen[storagePath] = struct{}{}
					uniquePaths = append(uniquePaths, storagePath)
				}
			}
		}
		return ast.WalkContinue, nil
	})
	if err != nil {
		return nil, fmt.Errorf("遍历 Markdown AST 失败: %w", err)
	}

	// 第二阶段：批量查询本地上传图片尺寸，补齐 width/height 防正文阅读 CLS。
	if len(uniquePaths) > 0 && r.mediaLookup != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		mediaMap, err := r.mediaLookup.GetMediaByStoragePaths(ctx, uniquePaths)
		if err != nil {
			return nil, fmt.Errorf("查询正文图片媒体尺寸失败: %w", err)
		}
		for _, ref := range localImages {
			if m, ok := mediaMap[ref.storagePath]; ok && m.Width > 0 && m.Height > 0 {
				ref.node.SetAttributeString("width", []byte(strconv.Itoa(m.Width)))
				ref.node.SetAttributeString("height", []byte(strconv.Itoa(m.Height)))
			}
		}
	}

	// 第三阶段：渲染 HTML、替换泡泡/阿鲁表情短码并通过 bluemonday 严格白名单消毒。
	var buf bytes.Buffer
	if err := r.md.Renderer().Render(&buf, source, doc); err != nil {
		return nil, fmt.Errorf("渲染 Markdown HTML 失败: %w", err)
	}
	withOwo := owo.ReplaceHTML(buf.String())
	sanitized := ensureTargetBlankRel(strings.TrimSpace(r.sanitizer.Sanitize(withOwo)))

	// 第四阶段：基于 AST 提取干净纯文本统计字数、阅读时间与无代码块/无 URL 摘要。
	proseText, codeText := extractPlainTexts(doc, source)
	wordCount := countWords(proseText)
	if wordCount == 0 && codeText != "" {
		wordCount = countWords(codeText)
	}
	readingTime := calcReadingTime(wordCount)
	autoSummary := buildAutoSummary(owo.StripShortcodes(proseText), defaultAutoSummaryRunes)

	if toc == nil {
		toc = []domain.TOCItem{}
	}

	return &domain.RenderedMarkdown{
		HTML:        sanitized,
		TOC:         toc,
		WordCount:   wordCount,
		ReadingTime: readingTime,
		AutoSummary: autoSummary,
	}, nil
}

type imageRef struct {
	node        *ast.Image
	storagePath string
}

// renderCodeBlockWrapper 为所有围栏代码块包裹 macOS 三点窗口头与复制按钮语义结构。
func renderCodeBlockWrapper(w util.BufWriter, c highlighting.CodeBlockContext, entering bool) {
	if entering {
		langLabel := "text"
		if rawLang, ok := c.Language(); ok {
			if cleaned := sanitizeLangLabel(string(rawLang)); cleaned != "" {
				langLabel = cleaned
			}
		}
		_, _ = w.WriteString(`<div class="code-block"><div class="code-header">`)
		_, _ = w.WriteString(`<span class="code-dots" aria-hidden="true"><span class="code-dot code-dot-red"></span><span class="code-dot code-dot-yellow"></span><span class="code-dot code-dot-green"></span></span>`)
		_, _ = w.WriteString(`<span class="code-lang">`)
		_, _ = w.WriteString(stdhtml.EscapeString(langLabel))
		_, _ = w.WriteString(`</span>`)
		_, _ = w.WriteString(`<button type="button" class="code-copy" aria-label="复制代码" data-copy-label="复制">复制</button>`)
		_, _ = w.WriteString(`</div>`)
		// 未命中 Chroma 高亮器时，需由 Wrapper 自行输出 <pre class="chroma"><code> 容器。
		if !c.Highlighted() {
			_, _ = w.WriteString(`<pre class="chroma" tabindex="0"><code>`)
		}
		return
	}

	if !c.Highlighted() {
		_, _ = w.WriteString(`</code></pre>`)
	}
	_, _ = w.WriteString("</div>\n")
}

// buildSanitizePolicy 构建保留语义标签、Chroma 类名、代码块头、图片尺寸与标题 id 的严格白名单策略。
func buildSanitizePolicy() *bluemonday.Policy {
	p := bluemonday.NewPolicy()

	// URL 协议严格限于 http/https/mailto 与相对路径；关闭全局自动加 nofollow，保留内外链差异策略。
	p.AllowStandardURLs()
	p.AllowRelativeURLs(true)
	p.RequireParseableURLs(true)
	p.RequireNoFollowOnLinks(false)
	p.RequireNoFollowOnFullyQualifiedLinks(false)
	p.RequireNoReferrerOnLinks(false)
	p.RequireNoReferrerOnFullyQualifiedLinks(false)
	p.AddTargetBlankToFullyQualifiedLinks(false)

	// 基础语义排版元素（明确排除 h1、script、iframe、svg、form 等危险或破坏单 H1 的标签）。
	p.AllowElements(
		"p", "br", "hr", "blockquote",
		"em", "strong", "b", "i", "u", "s", "del", "ins", "mark", "small",
		"sub", "sup", "abbr", "kbd", "samp", "var", "cite", "q", "dfn",
		"time", "details", "summary", "figure", "figcaption",
	)
	p.AllowLists()
	p.AllowTables()

	// 标题（仅允许 H2-H6）保留去重锚点 id。
	p.AllowAttrs("id").Matching(reSafeID).OnElements("h2", "h3", "h4", "h5", "h6")

	// GFM 表格列对齐支持（仅允许 left/center/right）。
	p.AllowStyles("text-align").Matching(reTextAlign).OnElements("th", "td")
	p.AllowAttrs("align").Matching(reTextAlign).OnElements("th", "td")
	p.AllowAttrs("start").Matching(reDigits).OnElements("ol")
	p.AllowAttrs("title").OnElements("abbr")
	p.AllowAttrs("datetime").OnElements("time")

	// 链接：保留站内 dofollow，允许外链 target="_blank" rel="noopener noreferrer"、附件 download 及脚注锚点。
	p.AllowAttrs("href", "title").OnElements("a")
	p.AllowAttrs("download").Matching(reSafeDownload).OnElements("a")
	p.AllowAttrs("id").Matching(reFootnoteID).OnElements("a", "sup", "li")
	p.AllowAttrs("target").Matching(reTargetBlank).OnElements("a")
	p.AllowAttrs("rel").Matching(reRelExternal).OnElements("a")
	p.AllowAttrs("class").Matching(reLinkClass).OnElements("a")
	p.AllowAttrs("role").Matching(reLinkRole).OnElements("a")

	// 音视频播放器：禁止 autoplay 与事件属性，保留安全播放控制、显式宽高与懒加载属性；
	// 显式使用正则约束 video[poster]/source[src] 协议，补齐 bluemonday v1.0.27 未校验 source/poster URL 的缺陷。
	p.AllowElements("video", "audio", "source")
	p.AllowAttrs("src", "poster").Matching(reSafeMediaURL).OnElements("video")
	p.AllowAttrs("title").OnElements("video")
	p.AllowAttrs("controls", "playsinline", "muted", "loop").Matching(reMediaFlagAttr).OnElements("video")
	p.AllowAttrs("preload").Matching(reMediaPreload).OnElements("video")
	p.AllowAttrs("loading").Matching(reMediaLazyLoad).OnElements("video")
	p.AllowAttrs("width", "height").Matching(reDigits).OnElements("video")

	p.AllowAttrs("src").Matching(reSafeMediaURL).OnElements("audio")
	p.AllowAttrs("title").OnElements("audio")
	p.AllowAttrs("controls", "muted", "loop").Matching(reMediaFlagAttr).OnElements("audio")
	p.AllowAttrs("preload").Matching(reMediaPreload).OnElements("audio")
	p.AllowAttrs("loading").Matching(reMediaLazyLoad).OnElements("audio")

	p.AllowAttrs("src").Matching(reSafeMediaURL).OnElements("source")
	p.AllowAttrs("type").Matching(reSourceType).OnElements("source")

	// 图片：保留尺寸防 CLS、表情类名与懒加载属性。
	p.AllowAttrs("src", "alt", "title").OnElements("img")
	p.AllowAttrs("class").Matching(reImgClass).OnElements("img")
	p.AllowAttrs("width", "height").Matching(reDigits).OnElements("img")
	p.AllowAttrs("loading").Matching(reImgLoading).OnElements("img")
	p.AllowAttrs("decoding").Matching(reImgDecoding).OnElements("img")

	// 代码块、macOS 窗口头、Chroma 语法高亮 class 与脚注容器。
	p.AllowElements("div", "section", "span", "pre", "code", "button")
	p.AllowAttrs("class").Matching(reDivClass).OnElements("div", "section")
	p.AllowAttrs("role").Matching(reEndnotesRole).OnElements("div", "section")
	p.AllowAttrs("class").Matching(reSpanClass).OnElements("span")
	p.AllowAttrs("aria-hidden").Matching(reAriaHidden).OnElements("span")
	p.AllowAttrs("class").Matching(rePreClass).OnElements("pre")
	p.AllowAttrs("tabindex").Matching(reZeroTabIndex).OnElements("pre")
	p.AllowAttrs("class").Matching(reSafeLangClass).OnElements("code")
	p.AllowAttrs("type").Matching(reButtonType).OnElements("button")
	p.AllowAttrs("class").Matching(reButtonClass).OnElements("button")
	p.AllowAttrs("aria-label").Matching(reCopyAriaLabel).OnElements("button")
	p.AllowAttrs("data-copy-label").Matching(reCopyDataLabel).OnElements("button")

	// GFM 任务列表只读复选框（严格限定无障碍标签值，防止任意注入）。
	p.AllowAttrs("type").Matching(reCheckboxType).OnElements("input")
	p.AllowAttrs("disabled", "checked").Matching(reBoolAttr).OnElements("input")
	p.AllowAttrs("aria-label").Matching(reTaskAriaLabel).OnElements("input")

	return p
}

// accessibleTaskCheckBoxRenderer 覆写 Goldmark 默认任务列表复选框渲染，为只读 checkbox 补齐 aria-label 无障碍名称。
type accessibleTaskCheckBoxRenderer struct{}

func (r *accessibleTaskCheckBoxRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(extast.KindTaskCheckBox, r.renderTaskCheckBox)
}

func (r *accessibleTaskCheckBoxRenderer) renderTaskCheckBox(
	w util.BufWriter, _ []byte, node ast.Node, entering bool,
) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	n := node.(*extast.TaskCheckBox)
	if n.IsChecked {
		_, _ = w.WriteString(`<input checked="" disabled="" type="checkbox" aria-label="已完成"> `)
	} else {
		_, _ = w.WriteString(`<input disabled="" type="checkbox" aria-label="未完成"> `)
	}
	return ast.WalkContinue, nil
}

// isExternalURL 判断目标地址是否为站外 HTTP(S) 链接。
func (r *Renderer) isExternalURL(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "?") {
		return false
	}
	// 单斜杠相对路径为站内链接，双斜杠协议相对路径按外链逻辑检查主机名。
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "" && scheme != "http" && scheme != "https" {
		return false
	}
	if u.Host == "" {
		return false
	}
	if r.siteHost != "" && strings.EqualFold(u.Host, r.siteHost) {
		return false
	}
	return true
}

// extractLocalUploadPath 提取指向本站 /uploads/ 的相对 storage_path（如 2026/11/abc.webp）。
func (r *Renderer) extractLocalUploadPath(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", false
	}
	if u.Host != "" {
		if r.siteHost == "" || !strings.EqualFold(u.Host, r.siteHost) {
			return "", false
		}
	}
	p := u.Path
	if !strings.HasPrefix(p, "/uploads/") {
		return "", false
	}
	rel := strings.TrimPrefix(p, "/uploads/")
	rel = strings.TrimLeft(rel, "/")
	if rel == "" || strings.Contains(rel, "..") {
		return "", false
	}
	return rel, true
}

func extractNodeText(n ast.Node, source []byte) string {
	var b strings.Builder
	codeSpanDepth := 0
	_ = ast.Walk(n, func(curr ast.Node, entering bool) (ast.WalkStatus, error) {
		switch curr.(type) {
		case *ast.CodeSpan:
			if entering {
				codeSpanDepth++
			} else if codeSpanDepth > 0 {
				codeSpanDepth--
			}
			return ast.WalkContinue, nil
		}
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := curr.(type) {
		case *ast.Text:
			seg := string(v.Segment.Value(source))
			if codeSpanDepth == 0 {
				seg = stdhtml.UnescapeString(seg)
			}
			b.WriteString(seg)
			if v.SoftLineBreak() || v.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(v.Value)
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

// generateUniqueHeadingID 为中英文标题生成语义化去重锚点 ID，空标题回退为 h-{seq}。
func generateUniqueHeadingID(headingText string, seq int, used map[string]struct{}) string {
	base := slugifyHeading(headingText)
	if base == "" {
		base = fmt.Sprintf("h-%d", seq)
	}
	candidate := base
	for suffix := 2; ; suffix++ {
		if _, exists := used[candidate]; !exists {
			used[candidate] = struct{}{}
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", base, suffix)
	}
}

func slugifyHeading(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.TrimSpace(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if r <= unicode.MaxASCII {
				r = unicode.ToLower(r)
			}
			b.WriteRune(r)
			lastDash = false
		case unicode.IsSpace(r) || r == '-' || r == '_' || r == '/' || r == '.':
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	runes := []rune(out)
	if len(runes) > 80 {
		out = strings.TrimRight(string(runes[:80]), "-")
	}
	return out
}

func sanitizeLangLabel(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '+' || r == '-' || r == '_' || r == '#' || r == '.' {
			b.WriteRune(r)
		}
		if b.Len() >= 24 {
			break
		}
	}
	return b.String()
}

// extractPlainTexts 从 AST 分离提取正文纯文本与代码块纯文本，天然排除代码块 UI 装饰与 HTML 标签。
func extractPlainTexts(doc ast.Node, source []byte) (prose string, code string) {
	var proseBuf, codeBuf strings.Builder
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		switch n := node.(type) {
		case *ast.FencedCodeBlock:
			if entering {
				for i := 0; i < n.Lines().Len(); i++ {
					line := n.Lines().At(i)
					codeBuf.Write(line.Value(source))
				}
				codeBuf.WriteByte('\n')
			}
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock:
			if entering {
				for i := 0; i < n.Lines().Len(); i++ {
					line := n.Lines().At(i)
					codeBuf.Write(line.Value(source))
				}
				codeBuf.WriteByte('\n')
			}
			return ast.WalkSkipChildren, nil
		case *ast.HTMLBlock, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		case *ast.Image:
			// 摘要与字数统计不把图片 alt 当正文段落拼入，跳过子节点。
			return ast.WalkSkipChildren, nil
		case *ast.AutoLink:
			// 自动链接 URL 不计入自然语言摘要。
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			if entering {
				proseBuf.Write(n.Segment.Value(source))
				if n.SoftLineBreak() || n.HardLineBreak() {
					proseBuf.WriteByte(' ')
				}
			}
		case *ast.String:
			if entering {
				proseBuf.Write(n.Value)
			}
		default:
			if !entering && node.Type() == ast.TypeBlock {
				proseBuf.WriteByte(' ')
			}
		}
		return ast.WalkContinue, nil
	})
	return proseBuf.String(), codeBuf.String()
}

// countWords 统计中英混排字数：每个 CJK 表意字符记 1 字，每段连续拉丁字母/数字记 1 词。
func countWords(s string) int {
	count := 0
	inLatinWord := false
	for _, r := range s {
		switch {
		case isCJK(r):
			if inLatinWord {
				count++
				inLatinWord = false
			}
			count++
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			inLatinWord = true
		default:
			if inLatinWord {
				count++
				inLatinWord = false
			}
		}
	}
	if inLatinWord {
		count++
	}
	return count
}

func isCJK(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r)
}

func calcReadingTime(wordCount int) int {
	if wordCount <= 0 {
		return 1
	}
	minutes := (wordCount + wordsPerMinute - 1) / wordsPerMinute
	if minutes < 1 {
		return 1
	}
	return minutes
}

func buildAutoSummary(proseText string, maxRunes int) string {
	cleaned := urlStripRegexp.ReplaceAllString(proseText, " ")
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	return domain.TruncateRunesSmart(cleaned, maxRunes)
}

func ensureTargetBlankRel(htmlStr string) string {
	if !strings.Contains(htmlStr, "<a") && !strings.Contains(htmlStr, "<A") {
		return htmlStr
	}
	return reAnchorTag.ReplaceAllStringFunc(htmlStr, func(tag string) string {
		if !reAttrTargetBlank.MatchString(tag) {
			return tag
		}
		if m := reAttrRelExact.FindStringSubmatchIndex(tag); len(m) >= 4 {
			relVal := tag[m[2]:m[3]]
			var hasNoopener, hasNoreferrer bool
			for _, tok := range strings.Fields(strings.ToLower(relVal)) {
				switch tok {
				case "noopener":
					hasNoopener = true
				case "noreferrer":
					hasNoreferrer = true
				}
			}
			if hasNoopener && hasNoreferrer {
				return tag
			}
			merged := strings.TrimSpace(relVal)
			if !hasNoopener {
				if merged != "" {
					merged += " "
				}
				merged += "noopener"
			}
			if !hasNoreferrer {
				if merged != "" {
					merged += " "
				}
				merged += "noreferrer"
			}
			return tag[:m[2]] + merged + tag[m[3]:]
		}
		return strings.TrimSuffix(tag, ">") + ` rel="noopener noreferrer">`
	})
}
