package markdown

import (
	"context"
	"strings"
	"sync"
	"testing"

	"zblog/internal/domain"
)

type stubMediaLookup struct {
	mu    sync.Mutex
	calls [][]string
	items map[string]domain.Media
	err   error
}

func (s *stubMediaLookup) GetMediaByStoragePaths(_ context.Context, paths []string) (map[string]domain.Media, error) {
	s.mu.Lock()
	cp := append([]string(nil), paths...)
	s.calls = append(s.calls, cp)
	s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	out := make(map[string]domain.Media, len(paths))
	for _, p := range paths {
		if m, ok := s.items[p]; ok {
			out[p] = m
		}
	}
	return out, nil
}

func TestRender_GFMAndChromaCodeBlock(t *testing.T) {
	r := New(Options{SiteURL: "https://blog.example.com"})
	src := strings.Join([]string{
		"| 特性 | 状态 |",
		"| :--- | :---: |",
		"| 静态化 | ~~待定~~ 完成 |",
		"",
		"- [x] 已完成任务",
		"- [ ] 待办任务",
		"",
		"```go",
		`package main`,
		`func main() { println("hi") }`,
		"```",
		"",
		"```",
		"plain <script>block</script>",
		"```",
	}, "\n")

	res, err := r.Render(context.Background(), src)
	if err != nil {
		t.Fatalf("Render 失败: %v", err)
	}

	checks := []string{
		"<table>",
		`style="text-align: center"`,
		"<del>待定</del>",
		`type="checkbox"`,
		`aria-label="已完成"`,
		`aria-label="未完成"`,
		`<div class="code-block">`,
		`<div class="code-header">`,
		`code-dot-red`,
		`<span class="code-lang">go</span>`,
		`<button type="button" class="code-copy" aria-label="复制代码" data-copy-label="复制">复制</button>`,
		`class="chroma"`,
		`<span class="kn">package</span>`,
		`<span class="code-lang">text</span>`,
		"&lt;script&gt;block&lt;/script&gt;",
	}
	for _, want := range checks {
		if !strings.Contains(res.HTML, want) {
			t.Errorf("渲染 HTML 缺少预期片段 %q\n完整输出:\n%s", want, res.HTML)
		}
	}
	// Chroma 启用 class 模式后不应输出内联颜色 style。
	if strings.Contains(res.HTML, "color:#") {
		t.Errorf("Chroma 不应输出内联颜色样式:\n%s", res.HTML)
	}
}

func TestRender_H1DowngradeAndTOCDedup(t *testing.T) {
	r := New(Options{SiteURL: "https://blog.example.com"})
	src := strings.Join([]string{
		"# 误写的一级标题",
		"",
		"## 安装部署",
		"",
		"### 安装部署",
		"",
		"#### Go 1.25 配置",
		"",
		"##### 五级标题不入 TOC",
		"",
		"## 安装部署",
	}, "\n")

	res, err := r.Render(context.Background(), src)
	if err != nil {
		t.Fatalf("Render 失败: %v", err)
	}

	if strings.Contains(res.HTML, "<h1") {
		t.Fatalf("正文不应存在 <h1> 标签:\n%s", res.HTML)
	}
	if len(res.TOC) != 5 {
		t.Fatalf("期望 TOC 含 5 项（H2-H4），实际 %d: %+v", len(res.TOC), res.TOC)
	}

	wantLevels := []int{2, 2, 3, 4, 2}
	seenIDs := make(map[string]struct{})
	for i, item := range res.TOC {
		if item.Level != wantLevels[i] {
			t.Errorf("TOC[%d] 期望 level=%d，实际 %d", i, wantLevels[i], item.Level)
		}
		if item.ID == "" {
			t.Errorf("TOC[%d] ID 不应为空", i)
		}
		if _, dup := seenIDs[item.ID]; dup {
			t.Errorf("TOC 出现重复 ID: %q", item.ID)
		}
		seenIDs[item.ID] = struct{}{}
		if !strings.Contains(res.HTML, `id="`+item.ID+`"`) {
			t.Errorf("HTML 未包含对应标题锚点 id=%q", item.ID)
		}
	}
}

func TestRender_InternalAndExternalLinks(t *testing.T) {
	r := New(Options{SiteURL: "https://blog.example.com"})
	src := strings.Join([]string{
		"[相对内链](/posts/hello/)",
		"[同源绝对内链](https://blog.example.com/about/)",
		"[页内锚点](#section)",
		"[外部文档](https://golang.org/doc/)",
		"自动外链 https://github.com/yuin/goldmark",
	}, "\n\n")

	res, err := r.Render(context.Background(), src)
	if err != nil {
		t.Fatalf("Render 失败: %v", err)
	}

	// 站内链接保持 dofollow，且不加 target="_blank" 或 nofollow。
	if !strings.Contains(res.HTML, `<a href="/posts/hello/">相对内链</a>`) {
		t.Errorf("相对内链属性被意外修改:\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<a href="https://blog.example.com/about/">同源绝对内链</a>`) {
		t.Errorf("同源内链属性被意外修改:\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<a href="#section">页内锚点</a>`) {
		t.Errorf("锚点链接属性被意外修改:\n%s", res.HTML)
	}
	if strings.Contains(res.HTML, "nofollow") {
		t.Errorf("不应为站内或外链添加 nofollow:\n%s", res.HTML)
	}

	// 外链（含自动链接）须带 target="_blank" rel="noopener noreferrer"。
	if !strings.Contains(res.HTML, `<a href="https://golang.org/doc/" target="_blank" rel="noopener noreferrer">外部文档</a>`) {
		t.Errorf("外部链接缺少 target/rel:\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<a href="https://github.com/yuin/goldmark" target="_blank" rel="noopener noreferrer">https://github.com/yuin/goldmark</a>`) {
		t.Errorf("外部自动链接缺少 target/rel:\n%s", res.HTML)
	}
}

func TestRender_LocalImageDimensionsAndLazyAttrs(t *testing.T) {
	lookup := &stubMediaLookup{
		items: map[string]domain.Media{
			"2026/11/a1b2c3d4e5f67890.webp": {
				StoragePath: "2026/11/a1b2c3d4e5f67890.webp",
				Width:       1280,
				Height:      720,
			},
		},
	}
	r := New(Options{
		SiteURL:     "https://blog.example.com",
		MediaLookup: lookup,
	})
	src := strings.Join([]string{
		"![架构图](/uploads/2026/11/a1b2c3d4e5f67890.webp)",
		"![同源全路径图](https://blog.example.com/uploads/2026/11/a1b2c3d4e5f67890.webp)",
		"![外链图](https://cdn.other.com/pic.png)",
	}, "\n\n")

	res, err := r.Render(context.Background(), src)
	if err != nil {
		t.Fatalf("Render 失败: %v", err)
	}

	if len(lookup.calls) != 1 || len(lookup.calls[0]) != 1 {
		t.Fatalf("本地图片应批量去重查询 1 次，实际调用记录: %+v", lookup.calls)
	}
	if !strings.Contains(res.HTML, `width="1280"`) || !strings.Contains(res.HTML, `height="720"`) {
		t.Errorf("本地图片未补全 width/height:\n%s", res.HTML)
	}
	if strings.Count(res.HTML, `loading="lazy"`) != 3 || strings.Count(res.HTML, `decoding="async"`) != 3 {
		t.Errorf("所有正文图片都应包含 loading=lazy 与 decoding=async:\n%s", res.HTML)
	}
}

func TestRender_XSSSanitization(t *testing.T) {
	r := New(Options{SiteURL: "https://blog.example.com"})
	src := strings.Join([]string{
		`正常段落`,
		`<script>alert('xss')</script>`,
		`<img src="/uploads/x.webp" onerror="alert(1)">`,
		`<svg onload="alert(2)"><circle r="10"/></svg>`,
		`<iframe src="https://evil.example/frame"></iframe>`,
		`[恶意链接](javascript:alert(3))`,
		`<a href="javascript:alert(4)" onclick="steal()">点我</a>`,
		`<input type="checkbox" aria-label="spoofed">`,
		`<h1>原始HTML一级标题</h1>`,
	}, "\n\n")

	res, err := r.Render(context.Background(), src)
	if err != nil {
		t.Fatalf("Render 失败: %v", err)
	}

	forbidden := []string{"<script", "onerror", "onload", "onclick", "<svg", "<iframe", "javascript:", "<h1", "spoofed"}
	for _, bad := range forbidden {
		if strings.Contains(strings.ToLower(res.HTML), bad) {
			t.Errorf("消毒后 HTML 仍残留危险内容 %q:\n%s", bad, res.HTML)
		}
	}
	if !strings.Contains(res.HTML, "正常段落") {
		t.Errorf("正常正文不应被误删:\n%s", res.HTML)
	}
}

func TestRender_WordCountReadingTimeAndAutoSummary(t *testing.T) {
	r := New(Options{SiteURL: "https://blog.example.com"})
	body := strings.Repeat("深入理解 Go 语言静态化架构设计与性能优化实践。", 12)
	src := "## 前言\n\n" + body + " 参考 https://example.com/very-long-url\n\n```go\nfunc secretCodeNotInSummary() {}\n```\n"

	res, err := r.Render(context.Background(), src)
	if err != nil {
		t.Fatalf("Render 失败: %v", err)
	}

	if res.WordCount < 200 {
		t.Errorf("字数统计偏低，实际 %d", res.WordCount)
	}
	if res.ReadingTime < 1 {
		t.Errorf("阅读时长应 >= 1，实际 %d", res.ReadingTime)
	}
	if strings.Contains(res.AutoSummary, "secretCodeNotInSummary") {
		t.Errorf("自动摘要不应包含代码块内容: %q", res.AutoSummary)
	}
	if strings.Contains(res.AutoSummary, "https://example.com") {
		t.Errorf("自动摘要不应包含裸露 URL: %q", res.AutoSummary)
	}
	if strings.Contains(res.AutoSummary, "复制") {
		t.Errorf("自动摘要不应混入复制按钮文案: %q", res.AutoSummary)
	}
	if len([]rune(res.AutoSummary)) > 143 {
		t.Errorf("自动摘要超长: %d runes (%q)", len([]rune(res.AutoSummary)), res.AutoSummary)
	}
}

func TestRender_ConcurrentSafe(t *testing.T) {
	r := New(Options{SiteURL: "https://blog.example.com"})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := r.Render(context.Background(), "# 标题\n\n正文内容与 [外链](https://example.org)\n\n```go\nvar x = 1\n```")
			if err != nil {
				t.Errorf("并发 Render 出错: %v", err)
				return
			}
			if len(res.TOC) != 1 || res.TOC[0].Level != 2 {
				t.Errorf("并发 TOC 异常: %+v", res.TOC)
			}
		}()
	}
	wg.Wait()
}

func TestRender_VideoAudioAndAttachmentLinks(t *testing.T) {
	r := New(Options{SiteURL: "https://blog.example.com"})
	src := strings.Join([]string{
		"## 演示资源",
		"",
		`<video controls loading="lazy" preload="metadata" playsinline width="800" height="450" src="/uploads/2026/11/demo.mp4" poster="/uploads/2026/11/cover.webp"><source src="https://cdn.example.com/demo.mp4" type="video/mp4"><a href="/uploads/2026/11/demo.mp4?download=1">下载视频</a></video>`,
		"",
		`<audio controls loading="lazy" preload="metadata" src="/uploads/2026/11/bgm.mp3"></audio>`,
		"",
		`[我的应用 v1.0.apk (12.40 MB)](/uploads/2026/11/app.apk)`,
		"",
		`<video controls autoplay onerror="alert(1)" poster="javascript:alert(2)" src="javascript:alert(1)"><source src="javascript:alert(3)" type="video/mp4"><source src="data:image/svg+xml,evil" type="video/mp4"><source src="//evil.example.com/v.mp4" type="video/mp4"></video>`,
	}, "\n")

	res, err := r.Render(context.Background(), src)
	if err != nil {
		t.Fatalf("Render 失败: %v", err)
	}

	wants := []string{
		`<video controls="" loading="lazy" preload="metadata" playsinline="" width="800" height="450" src="/uploads/2026/11/demo.mp4" poster="/uploads/2026/11/cover.webp"`,
		`<source src="https://cdn.example.com/demo.mp4" type="video/mp4"`,
		`href="/uploads/2026/11/demo.mp4?download=1"`,
		`<audio controls="" loading="lazy" preload="metadata" src="/uploads/2026/11/bgm.mp3"`,
		`href="/uploads/2026/11/app.apk"`,
	}
	for _, want := range wants {
		if !strings.Contains(res.HTML, want) {
			t.Errorf("渲染结果缺少预期媒体片段 %q\n完整输出:\n%s", want, res.HTML)
		}
	}

	for _, bad := range []string{"onerror", "autoplay", "javascript:", "data:image/svg+xml", "//evil.example.com"} {
		if strings.Contains(strings.ToLower(res.HTML), bad) {
			t.Errorf("渲染结果残留禁止属性或协议 %q:\n%s", bad, res.HTML)
		}
	}
}

func TestRender_OwoEmojiShortcodesAndSummary(t *testing.T) {
	r := New(Options{SiteURL: "https://blog.example.com"})
	src := "今天测试 $[阿鲁表情]::(哭泣) 和 $[泡泡表情]::(呵呵) 还有旧版 :@(献花)。\n\n`内联代码 $[泡泡表情]::(呵呵)`\n\n```text\n$[阿鲁表情]::(哭泣)\n```"

	res, err := r.Render(context.Background(), src)
	if err != nil {
		t.Fatalf("Render 失败: %v", err)
	}

	wants := []string{
		`<img class="owo-emoji" src="/assets/owo/aru/E593ADE6B3A3_2x.png" alt="哭泣" title="哭泣" width="24" height="24" loading="lazy" decoding="async"`,
		`<img class="owo-emoji" src="/assets/owo/paopao/E591B5E591B5_2x.png" alt="呵呵" title="呵呵" width="24" height="24" loading="lazy" decoding="async"`,
		`<img class="owo-emoji" src="/assets/owo/aru/E78CAEE88AB1_2x.png" alt="献花" title="献花" width="24" height="24" loading="lazy" decoding="async"`,
		`<code>内联代码 $[泡泡表情]::(呵呵)</code>`,
		`<span class="cl">$[阿鲁表情]::(哭泣)`,
	}
	for _, want := range wants {
		if !strings.Contains(res.HTML, want) {
			t.Errorf("渲染结果缺少预期表情或代码块 %q\n实际输出:\n%s", want, res.HTML)
		}
	}
	if strings.Contains(res.AutoSummary, "::(") || strings.Contains(res.AutoSummary, ":@(") {
		t.Errorf("自动摘要应将表情短码清洗为文本标签，实际: %q", res.AutoSummary)
	}
	if !strings.Contains(res.AutoSummary, "[哭泣]") || !strings.Contains(res.AutoSummary, "[呵呵]") {
		t.Errorf("自动摘要应包含清洗后的表情标签，实际: %q", res.AutoSummary)
	}
}

func TestMarkdown_FootnoteIDStrictAndTargetBlankRel(t *testing.T) {
	r := New(Options{SiteURL: "https://example.com"})
	res, err := r.Render(context.Background(), strings.Join([]string{
		`<a id="location" href="/local">clobber</a>`,
		`<sup id="fnref:1"><a href="#fn:1" class="footnote-ref" role="doc-noteref">1</a></sup>`,
		`<a href="https://other.example/path" target="_blank">ext</a>`,
	}, "\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.HTML, `id="location"`) {
		t.Fatalf("非脚注 id 不应出现在渲染输出中，实际 HTML=%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `id="fnref:1"`) {
		t.Fatalf("合法脚注 id 应保留，实际 HTML=%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `target="_blank" rel="noopener noreferrer"`) {
		t.Fatalf("target=_blank 链接必须自动补齐 rel=noopener noreferrer，实际 HTML=%s", res.HTML)
	}
}

func TestExtractNodeText_UnescapesOutsideCodeSpan(t *testing.T) {
	r := New(Options{SiteURL: "https://example.com"})
	res, err := r.Render(context.Background(), "## Go &amp; Rust\n\n## `a &amp; b` &amp; c\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.TOC) != 2 {
		t.Fatalf("期望生成 2 条 TOC，实际 %d: %+v", len(res.TOC), res.TOC)
	}
	if res.TOC[0].Text != "Go & Rust" {
		t.Fatalf("普通文本标题中的实体应反转义，实际 %q", res.TOC[0].Text)
	}
	if res.TOC[1].Text != "a &amp; b & c" {
		t.Fatalf("行内代码内部实体应保留字面量，仅外部实体反转义，实际 %q", res.TOC[1].Text)
	}
}
