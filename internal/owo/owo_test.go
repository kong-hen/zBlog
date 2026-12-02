package owo

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRegistryLoadedAndAssetsExist(t *testing.T) {
	raw := ManifestJSON()
	if len(raw) == 0 {
		t.Fatal("ManifestJSON 不应为空")
	}
	var groups []Group
	if err := json.Unmarshal(raw, &groups); err != nil {
		t.Fatalf("解析 ManifestJSON 失败: %v", err)
	}
	if len(groups) != 2 {
		t.Fatalf("应包含 2 个表情分组，实际为 %d", len(groups))
	}
	total := 0
	for _, g := range groups {
		for _, it := range g.Items {
			total++
			if !allowedSrcRegexp.MatchString(it.Icon) {
				t.Errorf("表情图标路径不符合白名单正则: %s", it.Icon)
			}
			rel := strings.TrimPrefix(it.Icon, "/assets/")
			if !IsValidAssetPath(rel) {
				t.Errorf("IsValidAssetPath 应放行 %s", rel)
			}
			b, err := OpenAsset(rel)
			if err != nil || len(b) == 0 {
				t.Errorf("读取嵌入表情资源 %s 失败: %v", rel, err)
			}
		}
	}
	if total != 131 {
		t.Fatalf("总表情数量应为 131（泡泡 69 + 阿鲁 62），实际为 %d", total)
	}
	if IsValidAssetPath("owo/paopao/../../etc/passwd") || IsValidAssetPath("owo/QQ/0.gif") {
		t.Fatal("IsValidAssetPath 不得放行越权或未注册资源")
	}
}

func TestReplaceHTML(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		contains []string
		excludes []string
		exact    string
	}{
		{
			name:  "新版泡泡与阿鲁短码",
			input: `<p>测试 $[泡泡表情]::(呵呵) 和 $[阿鲁表情]::(献花)</p>`,
			contains: []string{
				`<img class="owo-emoji" src="/assets/owo/paopao/E591B5E591B5_2x.png" alt="呵呵" title="呵呵" width="24" height="24" loading="lazy" decoding="async">`,
				`<img class="owo-emoji" src="/assets/owo/aru/E78CAEE88AB1_2x.png" alt="献花" title="献花" width="24" height="24" loading="lazy" decoding="async">`,
			},
			excludes: []string{`$[泡泡表情]::(呵呵)`, `$[阿鲁表情]::(献花)`},
		},
		{
			name:  "兼容老评论裸短码",
			input: `<p>我又回来了:@(脸红) 呵呵::(呵呵)</p>`,
			contains: []string{
				`src="/assets/owo/aru/E884B8E7BAA2_2x.png" alt="脸红"`,
				`src="/assets/owo/paopao/E591B5E591B5_2x.png" alt="呵呵"`,
			},
			excludes: []string{`:@(脸红)`, `::(呵呵)`},
		},
		{
			name:  "不误匹配其他未迁移分组与未知短码",
			input: `<p>经典 $[经典表情]::(微笑) 未知 ::(不存在) :@(不存在)</p>`,
			exact: `<p>经典 $[经典表情]::(微笑) 未知 ::(不存在) :@(不存在)</p>`,
		},
		{
			name:  "跳过 code 和 pre 代码块及 HTML 属性",
			input: `<p title="::(呵呵)"><a href="/a?x=::(呵呵)">ok</a><code>$[泡泡表情]::(呵呵)</code></p><pre><code>:@(脸红)</code></pre><p>正文::(呵呵)</p>`,
			contains: []string{
				`title="::(呵呵)"`,
				`href="/a?x=::(呵呵)"`,
				`<code>$[泡泡表情]::(呵呵)</code>`,
				`<pre><code>:@(脸红)</code></pre>`,
				`正文<img class="owo-emoji" src="/assets/owo/paopao/E591B5E591B5_2x.png"`,
			},
		},
		{
			name:     "HTML注释中的单引号不吞并后续表情短码",
			input:    `<p><!-- don't break -->::(呵呵)</p>`,
			contains: []string{`<!-- don't break -->`, `<img class="owo-emoji"`, `alt="呵呵"`},
			excludes: []string{`-->::(呵呵)`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ReplaceHTML(tc.input)
			if tc.exact != "" && got != tc.exact {
				t.Fatalf("期望 %q，实际 %q", tc.exact, got)
			}
			for _, want := range tc.contains {
				if !strings.Contains(got, want) {
					t.Errorf("输出缺少 %q\n实际: %s", want, got)
				}
			}
			for _, forbid := range tc.excludes {
				if strings.Contains(got, forbid) {
					t.Errorf("输出不应再包含 %q\n实际: %s", forbid, got)
				}
			}
		})
	}
}

func TestStripShortcodes(t *testing.T) {
	in := "你好 $[阿鲁表情]::(哭泣) 老表情 :@(脸红) ::(呵呵) 经典 $[经典表情]::(流泪)"
	got := StripShortcodes(in)
	want := "你好 [哭泣] 老表情 [脸红] [呵呵] 经典 $[经典表情]::(流泪)"
	if got != want {
		t.Fatalf("StripShortcodes 期望 %q，实际 %q", want, got)
	}
}
