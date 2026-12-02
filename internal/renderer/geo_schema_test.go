package renderer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"zblog/internal/domain"
)

func TestExtractFAQsFromMarkdown_HeadingsAndFormatting(t *testing.T) {
	cases := []struct {
		name string
		md   string
		want []domain.FAQItem
	}{
		{
			name: "中文常见问题与多种前缀及格式清洗",
			md: `## 前言

这里不是 FAQ。

### 不是问题

正文。

## 常见问题 ###

### Q1: 什么是 GEO（生成式引擎优化）？

**GEO** 是面向 _AI 搜索引擎_ 的内容结构化优化，详见 [官方指南](https://example.com/docs/Go_(lang)) 与 ` + "`zblog refresh-seo`" + `。
![架构图](https://example.com/arch.png)

### 问：支持哪些内容格式？

> 提示：支持多形式输出。
- 支持 [Markdown](https://example.com/md) 原始导出
- 支持 ` + "`llms.txt`" + ` 站点导航与 ~~旧版格式~~
1. 自动提取 ` + "`snake_case_name`" + ` 与 ` + "`a * b`" + `

### Quick Start 如何部署？

直接运行单个二进制文件即可启动服务。

## 总结

### 这不是 FAQ 问题

后续正文不应被纳入 FAQ。
`,
			want: []domain.FAQItem{
				{
					Question: "什么是 GEO（生成式引擎优化）？",
					Answer:   "GEO 是面向 AI 搜索引擎 的内容结构化优化，详见 官方指南 与 zblog refresh-seo。",
				},
				{
					Question: "支持哪些内容格式？",
					Answer:   "提示：支持多形式输出。 支持 Markdown 原始导出 支持 llms.txt 站点导航与 旧版格式 自动提取 snake_case_name 与 a * b",
				},
				{
					Question: "Quick Start 如何部署？",
					Answer:   "直接运行单个二进制文件即可启动服务。",
				},
			},
		},
		{
			name: "降级 H1 与多种英文标题变体",
			md: `# FAQ

### Q：为什么选择 SQLite？

单文件零外部依赖且 WAL 模式并发读取优秀。

## Frequently Asked Questions

### Q1. How to upgrade?

Replace the binary and restart the service.
`,
			want: []domain.FAQItem{
				{
					Question: "为什么选择 SQLite？",
					Answer:   "单文件零外部依赖且 WAL 模式并发读取优秀。",
				},
				{
					Question: "How to upgrade?",
					Answer:   "Replace the binary and restart the service.",
				},
			},
		},
		{
			name: "常见问答与 Q&A 及包含 FAQ 的标题",
			md: `## 常见问答

### 问题1：支持暗色模式吗？

支持根据系统自动切换与手动切换。

## 部署与使用 Q&A

这里的 Q&A 不完全匹配，跳过或看下面：

## 部署与使用 FAQ

### 问: 如何备份数据？

定期复制 SQLite 数据库文件即可。
`,
			want: []domain.FAQItem{
				{
					Question: "支持暗色模式吗？",
					Answer:   "支持根据系统自动切换与手动切换。",
				},
				{
					Question: "如何备份数据？",
					Answer:   "定期复制 SQLite 数据库文件即可。",
				},
			},
		},
		{
			name: "精确 Q&A 标题",
			md: `## Q&A

### 问答系统如何工作？

直接基于结构化数据与纯文本提取回答。
`,
			want: []domain.FAQItem{
				{
					Question: "问答系统如何工作？",
					Answer:   "直接基于结构化数据与纯文本提取回答。",
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractFAQsFromMarkdown(tc.md)
			if len(got) != len(tc.want) {
				t.Fatalf("数量不符: got=%d (%#v), want=%d (%#v)", len(got), got, len(tc.want), tc.want)
			}
			for i := range tc.want {
				if got[i].Question != tc.want[i].Question || got[i].Answer != tc.want[i].Answer {
					t.Errorf("第 %d 条不符:\n got: %#v\nwant: %#v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestExtractFAQsFromMarkdown_CodeFencesFiltersDedupeAndLimits(t *testing.T) {
	var b strings.Builder
	b.WriteString("```markdown\n## 常见问题\n\n### 假问题一\n\n代码块内的标题必须被完全忽略。\n```\n\n")
	b.WriteString("~~~md\n## FAQ\n\n### 假问题二\n\n波浪线围栏内部也必须跳过。\n~~~\n\n")
	b.WriteString("## 常见问题\n\n")
	b.WriteString("### Q1: 答案过短会被过滤吗？\n\n是的\n\n")
	b.WriteString("###   \n\n空问题应被过滤，哪怕答案足够长。\n\n")
	b.WriteString("~~~bash\n### 代码块内的伪问题\necho hello world\n~~~\n\n")
	b.WriteString("### Q2: What is Go?\n\nGo is an open source programming language.\n\n")
	b.WriteString("### what is go?\n\n大小写不敏感去重应过滤重复问题。\n\n")

	longQ := strings.Repeat("问", 215)
	longA := strings.Repeat("答", 530)
	b.WriteString("### " + longQ + "\n\n" + longA + "\n\n")

	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&b, "### 第 %d 个补充问题？\n\n这是第 %d 个有效回答内容，长度超过四个字符。\n\n", i, i)
	}

	got := extractFAQsFromMarkdown(b.String())
	if len(got) != 10 {
		t.Fatalf("FAQ 提取上限应为 10 条，实际 %d 条: %#v", len(got), got)
	}
	if got[0].Question != "What is Go?" {
		t.Errorf("首条有效问题应为 What is Go?，实际 %q", got[0].Question)
	}
	if utf8.RuneCountInString(got[1].Question) != 200 {
		t.Errorf("超长问题应截断至 200 rune，实际 %d", utf8.RuneCountInString(got[1].Question))
	}
	if utf8.RuneCountInString(got[1].Answer) != 500 {
		t.Errorf("超长答案应截断至 500 rune，实际 %d", utf8.RuneCountInString(got[1].Answer))
	}
}

func TestBuildPostJSONLD_GEOSchemaUpgradeAndXSS(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("初始化 Renderer 失败: %v", err)
	}

	base := sampleBaseData()
	base.Site.AuthorJobTitle = "独立开发者 & Go 架构师"
	base.Site.AuthorKnowsAbout = []string{"Go", "SQLite", "GEO"}
	base.Meta = domain.PageMeta{
		Title:       "Go 静态博客 GEO 实战",
		Description: "用于 meta description 的描述文本",
		Canonical:   "https://blog.example.com/posts/go-geo.html",
	}
	base.Breadcrumbs = []domain.BreadcrumbItem{
		{Name: "首页", URL: "/"},
		{Name: "Go 语言", URL: "/categories/go/"},
		{Name: "Go 静态博客 GEO 实战"},
	}

	parentCat := &domain.Category{ID: 10, Name: "后端开发", Slug: "backend"}
	childCat := &domain.Category{ID: 11, Name: "Go 语言", Slug: "go", Parent: parentCat}
	post := samplePost(42, "go-geo", "Go 静态博客 GEO 实战", domain.CardModeDefault, nil)
	post.Category = childCat
	post.Summary = "  本文给出 Go 静态博客接入 GEO 结构化数据的完整实践方案。  "
	post.SEODescription = "独立 SEO 描述"
	post.Tags = []domain.Tag{
		{ID: 1, Name: "Go 语言", Slug: "go-lang"}, // 与子分类同名，应去重
		{ID: 2, Name: "JSON-LD", Slug: "json-ld"},
		{ID: 3, Name: "json-ld", Slug: "json-ld-2"}, // 大小写去重
	}
	post.ContentMD = `## 简介

正文内容。

## 常见问题

### Q1: 包含 </script><script>alert("xss")</script> 的问题安全吗？

答案同样包含 <script>alert(1)</script> 与 [Schema.org](https://schema.org) 说明。
`

	var buf bytes.Buffer
	if err := r.RenderPost(&buf, domain.PostPageData{
		BasePageData: base,
		Post:         post,
	}); err != nil {
		t.Fatalf("渲染文章页失败: %v", err)
	}

	out := buf.String()
	if strings.Contains(out, `<script>alert("xss")</script>`) || strings.Contains(out, `<script>alert(1)</script>`) {
		t.Fatalf("FAQ JSON-LD 中出现未转义的 <script> 注入！")
	}

	// 严格验证整页仍仅有 1 块 JSON-LD 且包含完整升级字段。
	ld := assertCommonPageInvariants(t, "post-geo-schema", out)
	graph := ld["@graph"].([]any)

	var personNode, websiteNode, articleNode, faqNode map[string]any
	for _, rawNode := range graph {
		node := rawNode.(map[string]any)
		switch node["@type"] {
		case "Person":
			personNode = node
		case "WebSite":
			websiteNode = node
		case "BlogPosting":
			articleNode = node
		case "FAQPage":
			faqNode = node
		}
	}

	if personNode == nil || websiteNode == nil || articleNode == nil || faqNode == nil {
		t.Fatalf("JSON-LD @graph 缺少节点: Person=%v WebSite=%v BlogPosting=%v FAQPage=%v",
			personNode != nil, websiteNode != nil, articleNode != nil, faqNode != nil)
	}

	if personNode["jobTitle"] != "独立开发者 & Go 架构师" {
		t.Errorf("Person.jobTitle 不符预期: %v", personNode["jobTitle"])
	}
	rawKnows, ok := personNode["knowsAbout"].([]any)
	if !ok || len(rawKnows) != 3 {
		t.Fatalf("Person.knowsAbout 不符预期: %#v", personNode["knowsAbout"])
	}

	if articleNode["abstract"] != "本文给出 Go 静态博客接入 GEO 结构化数据的完整实践方案。" {
		t.Errorf("BlogPosting.abstract 不符预期: %v", articleNode["abstract"])
	}
	if articleNode["license"] != "https://creativecommons.org/licenses/by-nc-sa/4.0/" {
		t.Errorf("BlogPosting.license 不符预期: %v", articleNode["license"])
	}
	isPartOf, ok := articleNode["isPartOf"].(map[string]any)
	if !ok || isPartOf["@id"] != websiteNode["@id"] {
		t.Errorf("BlogPosting.isPartOf 应指向 WebSite @id(%v)，实际 %#v", websiteNode["@id"], articleNode["isPartOf"])
	}

	aboutRaw, ok := articleNode["about"].([]any)
	if !ok {
		t.Fatalf("BlogPosting.about 应为数组，实际 %#v", articleNode["about"])
	}
	var aboutNames []string
	for _, item := range aboutRaw {
		m := item.(map[string]any)
		if m["@type"] != "Thing" {
			t.Errorf("BlogPosting.about 节点 @type 应为 Thing，实际 %v", m["@type"])
		}
		aboutNames = append(aboutNames, m["name"].(string))
	}
	wantAbout := []string{"后端开发", "Go 语言", "JSON-LD"}
	if !slices.Equal(aboutNames, wantAbout) {
		t.Errorf("BlogPosting.about 去重顺序不符预期: got=%v want=%v", aboutNames, wantAbout)
	}

	if faqNode["@id"] != "https://blog.example.com/posts/go-geo.html#faq" {
		t.Errorf("FAQPage.@id 不符预期: %v", faqNode["@id"])
	}
	mainEntity, ok := faqNode["mainEntity"].([]any)
	if !ok || len(mainEntity) != 1 {
		t.Fatalf("FAQPage.mainEntity 数量不符: %#v", faqNode["mainEntity"])
	}
	q0 := mainEntity[0].(map[string]any)
	if q0["@type"] != "Question" || !strings.Contains(q0["name"].(string), `</script>`) {
		t.Errorf("Question 节点异常: %#v", q0)
	}
	ans0 := q0["acceptedAnswer"].(map[string]any)
	if ans0["@type"] != "Answer" || !strings.Contains(ans0["text"].(string), "Schema.org") {
		t.Errorf("Answer 节点异常: %#v", ans0)
	}
}

func TestBuildPostJSONLD_OmitsEmptyAbstractAndEmptyFAQ(t *testing.T) {
	base := sampleBaseData()
	base.Site.AuthorJobTitle = ""
	base.Site.AuthorKnowsAbout = nil
	post := samplePost(43, "no-faq", "无 FAQ 测试", domain.CardModeNone, nil)
	post.Summary = "   "
	post.SEODescription = "独立 SEO 描述"
	post.ContentMD = "## 正文\n\n没有常见问题章节。"
	post.Category = nil
	post.Tags = nil

	js, err := buildPostJSONLD(domain.PostPageData{
		BasePageData: base,
		Post:         post,
	})
	if err != nil {
		t.Fatalf("buildPostJSONLD 失败: %v", err)
	}

	var ld map[string]any
	if err := json.Unmarshal([]byte(js), &ld); err != nil {
		t.Fatalf("解析 JSON-LD 失败: %v", err)
	}
	for _, rawNode := range ld["@graph"].([]any) {
		node := rawNode.(map[string]any)
		switch node["@type"] {
		case "Person":
			if _, exists := node["jobTitle"]; exists {
				t.Errorf("空 AuthorJobTitle 时不应输出 jobTitle")
			}
			if _, exists := node["knowsAbout"]; exists {
				t.Errorf("空 AuthorKnowsAbout 时不应输出 knowsAbout")
			}
		case "BlogPosting":
			if _, exists := node["abstract"]; exists {
				t.Errorf("空 Summary 时不应回退或输出 abstract: %v", node["abstract"])
			}
			if _, exists := node["about"]; exists {
				t.Errorf("无分类和标签时不应输出 about: %v", node["about"])
			}
		case "FAQPage":
			t.Errorf("无 FAQ 时不应生成 FAQPage 节点")
		}
	}
}

func TestBuildBreadcrumbNode_SequentialPositionsWhenSkippingEmpty(t *testing.T) {
	node := buildBreadcrumbNode("https://blog.example.com", "https://blog.example.com/posts/demo.html", []domain.BreadcrumbItem{
		{Name: "首页", URL: "/"},
		{Name: "   ", URL: "/categories/empty/"},
		{Name: "文章正文", URL: "/posts/demo.html"},
	})
	if node == nil || len(node.ItemListElement) != 2 {
		t.Fatalf("应跳过空名称项并保留 2 项: %+v", node)
	}
	if node.ItemListElement[0].Position != 1 || node.ItemListElement[1].Position != 2 {
		t.Fatalf("跳过空项后 Position 必须从 1 连续递增，实际 %d, %d", node.ItemListElement[0].Position, node.ItemListElement[1].Position)
	}
}

func TestHasFAQSection(t *testing.T) {
	cases := []struct {
		name string
		md   string
		want bool
	}{
		{
			name: "空正文",
			md:   "   \n\t ",
			want: false,
		},
		{
			name: "普通正文无 FAQ",
			md:   "## 部署指南\n\n### 如何配置\n\n正常正文内容。",
			want: false,
		},
		{
			name: "4 个反引号围栏内的伪标题与内部 3 反引号不误闭合",
			md:   "````markdown\n```text\n```\n## 常见问题\n\n### 假问题\n````\n\n## 总结\n正文",
			want: false,
		},
		{
			name: "缩进代码块（4 空格与 Tab）内的伪标题",
			md:   "正文：\n\n    ## 常见问题\n\n\t## FAQ\n\n## 总结\n无 FAQ。",
			want: false,
		},
		{
			name: "4 个反引号围栏闭合后的真实内联粗体常见问题标题",
			md:   "````md\n## 占位\n````\n\n## **常见问题**\n\n### Q1\n答案",
			want: true,
		},
		{
			name: "包含常见问答子串的标题",
			md:   "## 部署与运维常见问答（2026）\n\n### 如何升级？\n直接替换二进制。",
			want: true,
		},
		{
			name: "闭合井号与 H1 FAQ 标题",
			md:   "# **FAQ** ###\n\n### 问：支持静态化吗？\n支持。",
			want: true,
		},
		{
			name: "H3 常见问题不属于章节级标题",
			md:   "## 正文\n\n### 常见问题\n\n内容。",
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasFAQSection(tc.md); got != tc.want {
				t.Fatalf("HasFAQSection(%q) = %v，期望 %v", tc.name, got, tc.want)
			}
		})
	}
}
