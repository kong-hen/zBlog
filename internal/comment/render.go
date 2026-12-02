package comment

import (
	"bytes"
	"regexp"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"

	"zblog/internal/owo"
)

const commentLinkRel = "nofollow ugc noopener noreferrer"

var (
	reCommentTargetBlank = regexp.MustCompile(`^_blank$`)
	reCommentLinkRel     = regexp.MustCompile(`^nofollow ugc noopener noreferrer$`)
	reOwoClass           = regexp.MustCompile(`^owo-emoji$`)
	reOwoDim             = regexp.MustCompile(`^24$`)
	reOwoLoading         = regexp.MustCompile(`^lazy$`)
	reOwoDecoding        = regexp.MustCompile(`^async$`)

	defaultContentRenderer = newContentRenderer()
)

// RenderContent 使用默认评论安全渲染器将评论原始 Markdown 渲染为消毒后的 HTML（含泡泡/阿鲁表情）。
func RenderContent(raw string) string {
	return defaultContentRenderer.Render(raw)
}

// contentRenderer 负责将访客/博主评论安全渲染为精简 HTML（支持换行、基础行内语法、表情图片、强制 UGC 外链属性与严格 XSS 消毒）。
type contentRenderer struct {
	md        goldmark.Markdown
	sanitizer *bluemonday.Policy
}

func newContentRenderer() *contentRenderer {
	// 不启用 html.WithUnsafe()：访客输入的任何原始 HTML 标签在解析阶段即被忽略，再叠 bluemonday.UGCPolicy() 双重消毒。
	md := goldmark.New(
		goldmark.WithExtensions(
			extension.Strikethrough,
			extension.Linkify,
		),
		goldmark.WithRendererOptions(
			html.WithHardWraps(),
		),
	)

	// 以 bluemonday.UGCPolicy() 为基准，精准放行 UGC 外链属性与内置泡泡/阿鲁表情图片。
	p := bluemonday.UGCPolicy()
	p.RequireNoFollowOnLinks(false)
	p.RequireNoFollowOnFullyQualifiedLinks(false)
	p.RequireNoReferrerOnLinks(false)
	p.RequireNoReferrerOnFullyQualifiedLinks(false)
	p.AddTargetBlankToFullyQualifiedLinks(false)
	p.AllowAttrs("target").Matching(reCommentTargetBlank).OnElements("a")
	p.AllowAttrs("rel").Matching(reCommentLinkRel).OnElements("a")

	p.AllowElements("img")
	p.AllowAttrs("class").Matching(reOwoClass).OnElements("img")
	p.AllowAttrs("src").Matching(owo.AllowedSrcRegexp()).OnElements("img")
	p.AllowAttrs("alt", "title").OnElements("img")
	p.AllowAttrs("width", "height").Matching(reOwoDim).OnElements("img")
	p.AllowAttrs("loading").Matching(reOwoLoading).OnElements("img")
	p.AllowAttrs("decoding").Matching(reOwoDecoding).OnElements("img")

	return &contentRenderer{
		md:        md,
		sanitizer: p,
	}
}

func (r *contentRenderer) Render(raw string) string {
	source := []byte(strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n"))
	if len(source) == 0 {
		return ""
	}

	doc := r.md.Parser().Parse(text.NewReader(source))

	// 遍历 AST：将标题节点降级为普通段落防破坏文章单 H1/目录层级，剥离访客 Markdown 外链图片，并给所有链接统一附加 UGC 外链属性。
	var headings []*ast.Heading
	var images []*ast.Image
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.Heading:
			headings = append(headings, n)
		case *ast.Image:
			images = append(images, n)
		case *ast.Link:
			n.SetAttributeString("target", []byte("_blank"))
			n.SetAttributeString("rel", []byte(commentLinkRel))
		case *ast.AutoLink:
			if n.AutoLinkType == ast.AutoLinkURL {
				n.SetAttributeString("target", []byte("_blank"))
				n.SetAttributeString("rel", []byte(commentLinkRel))
			}
		}
		return ast.WalkContinue, nil
	})

	for _, img := range images {
		parent := img.Parent()
		if parent == nil {
			continue
		}
		alt := strings.TrimSpace(string(img.Text(source)))
		if alt != "" {
			parent.ReplaceChild(parent, img, ast.NewString([]byte(alt)))
		} else {
			parent.RemoveChild(parent, img)
		}
	}

	for _, h := range headings {
		parent := h.Parent()
		if parent == nil {
			continue
		}
		para := ast.NewParagraph()
		strong := ast.NewEmphasis(2)
		for child := h.FirstChild(); child != nil; {
			next := child.NextSibling()
			h.RemoveChild(h, child)
			strong.AppendChild(strong, child)
			child = next
		}
		para.AppendChild(para, strong)
		parent.ReplaceChild(parent, h, para)
	}

	var buf bytes.Buffer
	if err := r.md.Renderer().Render(&buf, source, doc); err != nil {
		return ""
	}
	withOwo := owo.ReplaceHTML(buf.String())
	return strings.TrimSpace(r.sanitizer.Sanitize(withOwo))
}
