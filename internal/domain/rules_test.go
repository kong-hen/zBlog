package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestValidateSlug(t *testing.T) {
	valid := []string{"hello", "go-1-25-blog", "a", "post-2026-11-23", "123"}
	for _, s := range valid {
		if err := ValidateSlug(s); err != nil {
			t.Errorf("期望合法 Slug %q 通过，但返回错误: %v", s, err)
		}
	}

	invalid := []string{"", "-abc", "abc-", "a--b", "Hello", "中文", "a_b", "a/b", "a.html"}
	for _, s := range invalid {
		err := ValidateSlug(s)
		if !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法 Slug %q 返回 ErrValidation，实际: %v", s, err)
		}
	}
}

func TestIsReservedPageSlug(t *testing.T) {
	reserved := []string{
		"posts", "categories", "tags", "page", "archives", "search",
		"assets", "uploads", "api", "healthz", "robots.txt", "sitemap.xml",
		"rss.xml", "atom.xml", "404.html", "index.html", "favicon.ico",
		"studio-x9k", "mykey1234567890123456789012345678", "mykey1234567890123456789012345678.txt",
	}
	for _, slug := range reserved {
		if !IsReservedPageSlug(slug, "/studio-x9k/console", "mykey1234567890123456789012345678") {
			t.Errorf("期望 %q 被判定为系统保留字", slug)
		}
	}

	allowed := []string{"about", "links", "privacy-policy", "console"}
	for _, slug := range allowed {
		if IsReservedPageSlug(slug, "/studio-x9k/console", "mykey1234567890123456789012345678") {
			t.Errorf("期望普通独立页 Slug %q 不被拦截", slug)
		}
	}

	if err := ValidatePageSlug("posts", "/admin", ""); !errors.Is(err, ErrReservedSlug) {
		t.Errorf("期望 ValidatePageSlug(\"posts\") 返回 ErrReservedSlug，实际: %v", err)
	}
}

func TestResolveCardMode(t *testing.T) {
	c1 := []CoverImage{{URL: "/uploads/2026/11/a.webp"}}
	c2 := []CoverImage{{URL: "/uploads/2026/11/a.webp"}, {URL: "/uploads/2026/11/b.webp"}}
	c3 := []CoverImage{{URL: "/uploads/2026/11/a.webp"}, {URL: "/uploads/2026/11/b.webp"}, {URL: "/uploads/2026/11/c.webp"}}
	emptyURL := []CoverImage{{URL: "   "}}

	cases := []struct {
		name   string
		mode   CardMode
		covers []CoverImage
		want   CardMode
	}{
		{"无封面强制降级none", CardModeDefault, nil, CardModeNone},
		{"空白URL封面强制降级none", CardModeSingle, emptyURL, CardModeNone},
		{"显式none即使有图也保持none", CardModeNone, c3, CardModeNone},
		{"三图模式仅1图降级default", CardModeMultiple, c1, CardModeDefault},
		{"三图模式仅2图降级default", CardModeMultiple, c2, CardModeDefault},
		{"三图模式满3图保持multiple", CardModeMultiple, c3, CardModeMultiple},
		{"单大图模式1图保持single", CardModeSingle, c1, CardModeSingle},
		{"默认模式1图保持default", CardModeDefault, c1, CardModeDefault},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveCardMode(tc.mode, tc.covers); got != tc.want {
				t.Errorf("ResolveCardMode(%q, %d covers) = %q, want %q", tc.mode, len(tc.covers), got, tc.want)
			}
		})
	}
}

func TestNormalizeSiteURLAndAdminPath(t *testing.T) {
	got, err := NormalizeSiteURL("HTTPS://Blog.Example.COM///")
	if err != nil || got != "https://blog.example.com" {
		t.Fatalf("NormalizeSiteURL 异常: got=%q, err=%v", got, err)
	}
	if _, err := NormalizeSiteURL("ftp://example.com"); !errors.Is(err, ErrValidation) {
		t.Errorf("期望拒绝 ftp 协议，实际: %v", err)
	}

	admin, err := NormalizeAdminPath("/Studio-X9K/")
	if err != nil || admin != "/studio-x9k" {
		t.Fatalf("NormalizeAdminPath 异常: got=%q, err=%v", admin, err)
	}
	for _, bad := range []string{"/", "/api", "/uploads/foo", "/admin/../etc", "/.hidden"} {
		if _, err := NormalizeAdminPath(bad); !errors.Is(err, ErrValidation) {
			t.Errorf("期望拒绝非法后台路径 %q，实际: %v", bad, err)
		}
	}
}

func TestValidateVerificationTokenAndSecrets(t *testing.T) {
	if err := ValidateVerificationToken(""); err != nil {
		t.Errorf("空 Token 应允许: %v", err)
	}
	if err := ValidateVerificationToken("abcXYZ_0123-456"); err != nil {
		t.Errorf("合法 Token 应通过: %v", err)
	}
	for _, bad := range []string{`<meta name="x">`, `"quote"`, "has space", "a/b"} {
		if err := ValidateVerificationToken(bad); !errors.Is(err, ErrValidation) {
			t.Errorf("期望拒绝非法站长验证 Token %q，实际: %v", bad, err)
		}
	}

	if got := MaskSecret(""); got != "" {
		t.Errorf("空密钥掩码应为空，实际 %q", got)
	}
	if got := MaskSecret("12345678"); got != "****" {
		t.Errorf("短密钥应返回 ****，实际 %q", got)
	}
	if got := MaskSecret("sk-test-123456abcd"); got != "****abcd" {
		t.Errorf("长密钥应返回末 4 位掩码，实际 %q", got)
	}
}

func TestEffectiveSummaryAndSiteConfig(t *testing.T) {
	htmlBody := `<p>第一段完整介绍。</p><pre><code>fmt.Println("ignored")</code></pre><p>第二段补充内容。</p>`
	got := EffectiveSummary("", htmlBody, 50)
	if got != "第一段完整介绍。 第二段补充内容。" {
		t.Errorf("自动摘要提取结果不符合预期: %q", got)
	}
	if got := EffectiveSummary("手动摘要", htmlBody, 50); got != "手动摘要" {
		t.Errorf("手动摘要应优先，实际: %q", got)
	}

	cfg := ParseSiteConfig(map[string]string{
		SettingSiteTitle:        "测试博客",
		SettingPostsPerPage:     "12",
		SettingFeedFullContent:  "true",
		SettingAuthorSameAs:     `["https://github.com/test"]`,
		SettingThemeDefaultMode: "invalid",
	}, "https://blog.example.com/")
	if cfg.SiteURL != "https://blog.example.com" || cfg.SiteTitle != "测试博客" || cfg.PostsPerPage != 12 || !cfg.FeedFullContent {
		t.Errorf("ParseSiteConfig 解析结果异常: %+v", cfg)
	}
	if cfg.ThemeDefaultMode != "auto" {
		t.Errorf("非法主题模式应回退 auto，实际: %q", cfg.ThemeDefaultMode)
	}
	if len(cfg.AuthorSameAs) != 1 || cfg.AuthorSameAs[0] != "https://github.com/test" {
		t.Errorf("AuthorSameAs 解析异常: %+v", cfg.AuthorSameAs)
	}

	// Pagination.PageURL 归一化测试（防尾斜杠拼出双斜杠 //）。
	pHome := Pagination{BasePath: "/"}
	if pHome.PageURL(1) != "/" || pHome.PageURL(2) != "/page/2/" {
		t.Errorf("首页分页 URL 归一化异常: p1=%q p2=%q", pHome.PageURL(1), pHome.PageURL(2))
	}
	pCat := Pagination{BasePath: "/categories/go/"}
	if pCat.PageURL(1) != "/categories/go/" || pCat.PageURL(3) != "/categories/go/page/3/" {
		t.Errorf("分类分页 URL 归一化异常: p1=%q p3=%q", pCat.PageURL(1), pCat.PageURL(3))
	}
}

func TestValidateFoundedAtAndHeroSettings(t *testing.T) {
	// 合法建站日期测试。
	for _, okDate := range []string{"", "2020-01-01", "2024-02-29", "2026-11-24"} {
		if err := ValidateFoundedAt(okDate); err != nil {
			t.Errorf("期望建站日期 %q 合法，实际报错: %v", okDate, err)
		}
	}
	// 非法建站日期拦截测试。
	for _, badDate := range []string{"2026/11/24", "2026-1-1", "2026-02-30", "2026-13-01", "abc"} {
		if err := ValidateFoundedAt(badDate); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法建站日期 %q 返回 ErrValidation，实际: %v", badDate, err)
		}
	}

	// 合法 Hero 图片地址。
	for _, okURL := range []string{"", "/uploads/2026/11/hero.webp", "https://cdn.example.com/hero.webp", "http://127.0.0.1:28080/uploads/a.webp"} {
		if err := ValidateMediaOrHTTPURL(SettingHeroImage, okURL); err != nil {
			t.Errorf("期望 Hero 图片地址 %q 合法，实际报错: %v", okURL, err)
		}
	}
	// 非法 Hero 图片地址拦截。
	for _, badURL := range []string{"javascript:alert(1)", "data:image/svg+xml,<svg>", "//evil.com/x.png", "ftp://example.com/a.jpg", "/uploads/a\"b.webp"} {
		if err := ValidateMediaOrHTTPURL(SettingHeroImage, badURL); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法 Hero 图片地址 %q 返回 ErrValidation，实际: %v", badURL, err)
		}
	}

	// ParseSiteConfig 默认与自定义行为验证。
	defCfg := ParseSiteConfig(nil, "https://blog.example.com")
	if !defCfg.ShowHero || defCfg.HeroImage != "" || defCfg.SiteFoundedAt != "" {
		t.Errorf("默认 Hero/建站配置异常: %+v", defCfg)
	}
	customCfg := ParseSiteConfig(map[string]string{
		SettingShowHero:      "false",
		SettingHeroImage:     "/uploads/2026/11/banner.webp",
		SettingSiteFoundedAt: "2022-05-01",
	}, "https://blog.example.com")
	if customCfg.ShowHero || customCfg.HeroImage != "/uploads/2026/11/banner.webp" || customCfg.SiteFoundedAt != "2022-05-01" {
		t.Errorf("自定义 Hero/建站配置解析异常: %+v", customCfg)
	}
}

func TestValidateNavURL(t *testing.T) {
	valid := []string{
		"/",
		"/archives/",
		"/categories/go/?sort=new",
		"#",
		"https://example.com",
		"http://127.0.0.1:28080/about/",
	}
	for _, u := range valid {
		if err := ValidateNavURL(u); err != nil {
			t.Errorf("期望合法导航 URL %q 通过，实际报错: %v", u, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		"//evil.com/path",
		"javascript:alert(1)",
		"JAVASCRIPT:void(0)",
		"data:text/html,<script>alert(1)</script>",
		"ftp://example.com/file",
		"mailto:test@example.com",
		"#anchor",
		"relative/path",
		"https://",
		"/bad\r\nheader",
		"/bad\x00null",
		`/bad"quote`,
		"/bad'quote",
		"/bad<tag>",
		`/bad\slash`,
	}
	for _, u := range invalid {
		if err := ValidateNavURL(u); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法导航 URL %q 返回 ErrValidation，实际: %v", u, err)
		}
	}
}

func TestValidateNavItemsAndJSON(t *testing.T) {
	// 空切片 / 空串 / 空数组表示使用默认导航。
	if err := ValidateNavItems(nil); err != nil {
		t.Errorf("nil 切片应通过: %v", err)
	}
	if err := ValidateNavItems([]NavItem{}); err != nil {
		t.Errorf("空切片应通过: %v", err)
	}
	for _, okJSON := range []string{"", "   ", "[]"} {
		if err := ValidateNavItemsJSON(okJSON); err != nil {
			t.Errorf("期望空导航配置 %q 通过，实际: %v", okJSON, err)
		}
	}

	// 合法两级导航 + 边界值（32 汉字名称、40 位图标、20 项一级、20 项子菜单）。
	label32 := strings.Repeat("测", 32)
	icon40 := strings.Repeat("a", 40)
	maxChildren := make([]NavItem, 20)
	for i := range maxChildren {
		maxChildren[i] = NavItem{ID: "c", Label: "子菜单", URL: "/categories/go/", Icon: "color-tag"}
	}
	maxTop := make([]NavItem, 20)
	for i := range maxTop {
		maxTop[i] = NavItem{ID: "t", Label: label32, URL: "/archives/", Icon: icon40}
	}
	maxTop[0].URL = "#"
	maxTop[0].Children = maxChildren
	if err := ValidateNavItems(maxTop); err != nil {
		t.Fatalf("合法边界导航应通过，实际报错: %v", err)
	}

	// 一级超 20 项拒绝。
	overTop := append(append([]NavItem(nil), maxTop...), NavItem{Label: "第21项", URL: "/"})
	if err := ValidateNavItems(overTop); !errors.Is(err, ErrValidation) {
		t.Errorf("一级超 20 项应拒绝，实际: %v", err)
	}

	// 二级超 20 项拒绝。
	overChild := append(append([]NavItem(nil), maxChildren...), NavItem{Label: "第21子项", URL: "/"})
	if err := ValidateNavItems([]NavItem{{Label: "分类", URL: "#", Children: overChild}}); !errors.Is(err, ErrValidation) {
		t.Errorf("二级超 20 项应拒绝，实际: %v", err)
	}

	// 三级嵌套拒绝。
	nested3 := []NavItem{{
		Label: "一级",
		URL:   "#",
		Children: []NavItem{{
			Label:    "二级",
			URL:      "#",
			Children: []NavItem{{Label: "三级", URL: "/"}},
		}},
	}}
	if err := ValidateNavItems(nested3); !errors.Is(err, ErrValidation) {
		t.Errorf("三级嵌套应拒绝，实际: %v", err)
	}

	// 各类非法单字段测试。
	badCases := []struct {
		name  string
		items []NavItem
	}{
		{"空名称", []NavItem{{Label: "   ", URL: "/"}}},
		{"名称超32字符", []NavItem{{Label: strings.Repeat("字", 33), URL: "/"}}},
		{"非法URL", []NavItem{{Label: "恶意", URL: "javascript:alert(1)"}}},
		{"图标含大写", []NavItem{{Label: "首页", URL: "/", Icon: "Color-Home"}}},
		{"图标含下划线", []NavItem{{Label: "首页", URL: "/", Icon: "color_home"}}},
		{"图标超40位", []NavItem{{Label: "首页", URL: "/", Icon: strings.Repeat("a", 41)}}},
		{"子项空名称", []NavItem{{Label: "分类", URL: "#", Children: []NavItem{{Label: "", URL: "/a/"}}}}},
		{"子项非法URL", []NavItem{{Label: "分类", URL: "#", Children: []NavItem{{Label: "坏链", URL: "//evil.com"}}}}},
		{"子项非法图标", []NavItem{{Label: "分类", URL: "#", Children: []NavItem{{Label: "子项", URL: "/a/", Icon: "bad icon"}}}}},
	}
	for _, tc := range badCases {
		if err := ValidateNavItems(tc.items); !errors.Is(err, ErrValidation) {
			t.Errorf("%s 应返回 ErrValidation，实际: %v", tc.name, err)
		}
	}

	// JSON 字符串非法格式测试。
	for _, badJSON := range []string{`{invalid`, `{"label":"x"}`, `null`, `123`, `[{"label":"恶","url":"javascript:alert(1)"}]`} {
		if err := ValidateNavItemsJSON(badJSON); !errors.Is(err, ErrValidation) {
			t.Errorf("非法导航 JSON %q 应返回 ErrValidation，实际: %v", badJSON, err)
		}
	}

	// ParseSiteConfig 正常解析与非法安全回退测试。
	defCfg := ParseSiteConfig(nil, "https://blog.example.com")
	if defCfg.NavItems == nil || len(defCfg.NavItems) != 0 {
		t.Errorf("默认 NavItems 应为空切片，实际: %#v", defCfg.NavItems)
	}

	validJSON := `[{"id":"n1","label":" 首页 ","url":" / ","icon":" color-home "},{"id":"n2","label":"分类","url":"#","icon":"color-folder","children":[{"id":"n2-1","label":"Go","url":"/categories/go/","open_new":true}]}]`
	if err := ValidateNavItemsJSON(validJSON); err != nil {
		t.Fatalf("合法导航 JSON 应通过校验: %v", err)
	}
	parsed := ParseSiteConfig(map[string]string{SettingNavItemsJSON: validJSON}, "https://blog.example.com")
	if len(parsed.NavItems) != 2 || parsed.NavItems[0].Label != "首页" || parsed.NavItems[0].Icon != "color-home" || len(parsed.NavItems[1].Children) != 1 || !parsed.NavItems[1].Children[0].OpenNew {
		t.Errorf("ParseSiteConfig 解析 NavItems 结果异常: %+v", parsed.NavItems)
	}

	// 非法 JSON / 含危险链接的脏数据应安全回退空切片。
	for _, dirty := range []string{`{broken`, `[{"label":"XSS","url":"javascript:alert(1)"}]`, `[{"label":"A","url":"#","children":[{"label":"B","url":"#","children":[{"label":"C","url":"/"}]}]}]`} {
		fallback := ParseSiteConfig(map[string]string{SettingNavItemsJSON: dirty}, "https://blog.example.com")
		if fallback.NavItems == nil || len(fallback.NavItems) != 0 {
			t.Errorf("脏数据 %q 应安全回退空切片，实际: %#v", dirty, fallback.NavItems)
		}
	}
}

func TestValidateThemeNavAndLoadingSettings(t *testing.T) {
	// 1. ValidateHexColor & NormalizeHexColor
	for _, okHex := range []string{"", "  ", "#409eff", "#FF5500", "#000000", "#FFFFFF", "#10b981"} {
		if err := ValidateHexColor(okHex); err != nil {
			t.Errorf("期望合法主色 %q 通过，实际报错: %v", okHex, err)
		}
	}
	for _, badHex := range []string{"#fff", "409eff", "#409efg", "#409eff00", "rgb(64,158,255)", "#409eff;color:red"} {
		if err := ValidateHexColor(badHex); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法主色 %q 返回 ErrValidation，实际: %v", badHex, err)
		}
	}
	if got := NormalizeHexColor(" #FF5500 ", "#409eff"); got != "#ff5500" {
		t.Errorf("NormalizeHexColor 规范化小写异常: %q", got)
	}
	if got := NormalizeHexColor("invalid", "#FF5500"); got != "#ff5500" {
		t.Errorf("NormalizeHexColor 回退 fallback 异常: %q", got)
	}
	if got := NormalizeHexColor("", "also-bad"); got != "#409eff" {
		t.Errorf("NormalizeHexColor 终极兜底应为 #409eff，实际: %q", got)
	}

	// 2. ValidateNavMaxVisible
	for _, okN := range []string{"", "2", "4", "8", "12"} {
		if err := ValidateNavMaxVisible(okN); err != nil {
			t.Errorf("期望 nav_max_visible=%q 通过，实际报错: %v", okN, err)
		}
	}
	for _, badN := range []string{"0", "1", "13", "-4", "abc", "4.5"} {
		if err := ValidateNavMaxVisible(badN); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法 nav_max_visible=%q 返回 ErrValidation，实际: %v", badN, err)
		}
	}

	// 3. ValidateLoadingAnimation
	for _, okAnim := range []string{"", "none", "concise", "lollipop", "taiji", "device"} {
		if err := ValidateLoadingAnimation(okAnim); err != nil {
			t.Errorf("期望 loading_animation=%q 通过，实际报错: %v", okAnim, err)
		}
	}
	for _, badAnim := range []string{"Concise", "spinner", "bounce", "<script>"} {
		if err := ValidateLoadingAnimation(badAnim); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法 loading_animation=%q 返回 ErrValidation，实际: %v", badAnim, err)
		}
	}

	// 4. ParseSiteConfig 默认、合法自定义与非法安全回退。
	defCfg := ParseSiteConfig(nil, "https://blog.example.com")
	if defCfg.ThemeColor != "#409eff" || defCfg.NavMaxVisible != 4 || defCfg.LoadingAnimation != "concise" {
		t.Errorf("默认值解析异常: color=%q maxVis=%d anim=%q", defCfg.ThemeColor, defCfg.NavMaxVisible, defCfg.LoadingAnimation)
	}
	customCfg := ParseSiteConfig(map[string]string{
		SettingThemeColor:       "#FF5500",
		SettingNavMaxVisible:    "6",
		SettingLoadingAnimation: "lollipop",
	}, "https://blog.example.com")
	if customCfg.ThemeColor != "#ff5500" || customCfg.NavMaxVisible != 6 || customCfg.LoadingAnimation != "lollipop" {
		t.Errorf("自定义值解析异常: color=%q maxVis=%d anim=%q", customCfg.ThemeColor, customCfg.NavMaxVisible, customCfg.LoadingAnimation)
	}
	dirtyCfg := ParseSiteConfig(map[string]string{
		SettingThemeColor:       "not-a-color",
		SettingNavMaxVisible:    "99",
		SettingLoadingAnimation: "unknown-anim",
	}, "https://blog.example.com")
	if dirtyCfg.ThemeColor != "#409eff" || dirtyCfg.NavMaxVisible != 4 || dirtyCfg.LoadingAnimation != "concise" {
		t.Errorf("非法配置应安全回退默认值: color=%q maxVis=%d anim=%q", dirtyCfg.ThemeColor, dirtyCfg.NavMaxVisible, dirtyCfg.LoadingAnimation)
	}
}

func TestDeriveThemePaletteWCAG(t *testing.T) {
	white := rgbColor{255, 255, 255}
	lightPage := rgbColor{244, 245, 247} // #f4f5f7
	darkCard := rgbColor{43, 44, 47}     // #2b2c2f
	darkSubtle := rgbColor{53, 55, 59}   // #35373b

	cases := []struct {
		name      string
		input     string
		wantBrand string
	}{
		{"经典蓝", "#409eff", "#409eff"},
		{"暖橙", "#ff5500", "#ff5500"},
		{"翠绿", "#10b981", "#10b981"},
		{"极亮黄", "#facc15", "#facc15"},
		{"极暗黑", "#111827", "#111827"},
		{"玫红", "#ec4899", "#ec4899"},
		{"纯白边界", "#ffffff", "#ffffff"},
		{"纯黑边界", "#000000", "#000000"},
		{"非法回退经典蓝", "invalid", "#409eff"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := DeriveThemePalette(tc.input)
			if p.Brand != tc.wantBrand {
				t.Fatalf("Brand = %q, want %q", p.Brand, tc.wantBrand)
			}
			for field, val := range map[string]string{
				"Brand":          p.Brand,
				"BrandHover":     p.BrandHover,
				"BrandText":      p.BrandText,
				"BrandSolid":     p.BrandSolid,
				"DarkBrand":      p.DarkBrand,
				"DarkBrandText":  p.DarkBrandText,
				"DarkBrandSolid": p.DarkBrandSolid,
			} {
				if val == "" || ValidateHexColor(val) != nil {
					t.Fatalf("%s 不是合法 6 位 Hex: %q", field, val)
				}
			}
			if !strings.HasPrefix(p.BrandSoft, "rgba(") || !strings.HasPrefix(p.DarkBrandSoft, "rgba(") {
				t.Fatalf("Soft 颜色格式异常: light=%q dark=%q", p.BrandSoft, p.DarkBrandSoft)
			}

			baseRGB := parseRGBHex(p.Brand)
			darkBrandRGB := parseRGBHex(p.DarkBrand)
			brandTextRGB := parseRGBHex(p.BrandText)
			brandSolidRGB := parseRGBHex(p.BrandSolid)
			darkTextRGB := parseRGBHex(p.DarkBrandText)
			darkSolidRGB := parseRGBHex(p.DarkBrandSolid)

			lightSoftBG := blendOver(baseRGB, white, 0.10)
			darkSoftBG := blendOver(darkBrandRGB, darkCard, 0.16)

			cTextWhite := wcagContrastRatio(brandTextRGB, white)
			cTextPage := wcagContrastRatio(brandTextRGB, lightPage)
			cTextSoft := wcagContrastRatio(brandTextRGB, lightSoftBG)
			cSolidWhite := wcagContrastRatio(brandSolidRGB, white)
			cDarkTextCard := wcagContrastRatio(darkTextRGB, darkCard)
			cDarkTextSubtle := wcagContrastRatio(darkTextRGB, darkSubtle)
			cDarkTextSoft := wcagContrastRatio(darkTextRGB, darkSoftBG)
			cDarkSolidWhite := wcagContrastRatio(darkSolidRGB, white)
			cDarkDecor := wcagContrastRatio(darkBrandRGB, darkCard)

			t.Logf("%s (%s): text=%s(w:%.2f,p:%.2f,s:%.2f) solid=%s(%.2f) | darkBrand=%s(%.2f) darkText=%s(c:%.2f,sub:%.2f,s:%.2f) darkSolid=%s(%.2f)",
				tc.name, p.Brand,
				p.BrandText, cTextWhite, cTextPage, cTextSoft,
				p.BrandSolid, cSolidWhite,
				p.DarkBrand, cDarkDecor,
				p.DarkBrandText, cDarkTextCard, cDarkTextSubtle, cDarkTextSoft,
				p.DarkBrandSolid, cDarkSolidWhite,
			)

			const minAA = 4.6
			if cTextWhite < minAA || cTextPage < minAA || cTextSoft < minAA {
				t.Errorf("BrandText=%s 亮色对比度不足 (white=%.2f page=%.2f soft=%.2f < %.2f)", p.BrandText, cTextWhite, cTextPage, cTextSoft, minAA)
			}
			if cSolidWhite < minAA {
				t.Errorf("BrandSolid=%s 白字对比度不足 (%.2f < %.2f)", p.BrandSolid, cSolidWhite, minAA)
			}
			if cDarkTextCard < minAA || cDarkTextSubtle < minAA || cDarkTextSoft < minAA {
				t.Errorf("DarkBrandText=%s 暗色对比度不足 (card=%.2f subtle=%.2f soft=%.2f < %.2f)", p.DarkBrandText, cDarkTextCard, cDarkTextSubtle, cDarkTextSoft, minAA)
			}
			if cDarkSolidWhite < minAA {
				t.Errorf("DarkBrandSolid=%s 白字对比度不足 (%.2f < %.2f)", p.DarkBrandSolid, cDarkSolidWhite, minAA)
			}
			if cDarkDecor < 3.2 {
				t.Errorf("DarkBrand=%s 暗底装饰可见度不足 (%.2f < 3.20)", p.DarkBrand, cDarkDecor)
			}
		})
	}
}

func TestAuthorDefaultsCommentAndNotifyValidators(t *testing.T) {
	// 1. 验证默认博主信息与内置评论默认值。
	defCfg := ParseSiteConfig(nil, "https://blog.example.com")
	if defCfg.AuthorName != "博主" ||
		defCfg.AuthorAvatar != "" ||
		defCfg.AuthorBio != "记录技术思考与生活点滴" ||
		defCfg.AuthorGitHub != "" ||
		defCfg.AuthorQQ != "" ||
		defCfg.AuthorWechat != "" ||
		defCfg.CommentProvider != "builtin" ||
		defCfg.CommentModeration {
		t.Fatalf("默认博主/评论配置不符合预期: %+v", defCfg)
	}
	if len(defCfg.AuthorSameAs) != 0 {
		t.Fatalf("默认 AuthorSameAs 应为空，实际: %+v", defCfg.AuthorSameAs)
	}

	// 2. ValidateCommentProvider。
	for _, okP := range []string{"", "builtin", "none", "giscus", "twikoo", "artalk"} {
		if err := ValidateCommentProvider(okP); err != nil {
			t.Errorf("期望 comment_provider=%q 合法，实际: %v", okP, err)
		}
	}
	for _, badP := range []string{"disqus", "valine", "BUILTIN"} {
		if err := ValidateCommentProvider(badP); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法 comment_provider=%q 报错，实际: %v", badP, err)
		}
	}

	// 3. ValidateAuthorGitHub / QQ / Wechat。
	for _, okGH := range []string{"", "https://github.com/example-author", "http://git.example.com/u"} {
		if err := ValidateAuthorGitHub(okGH); err != nil {
			t.Errorf("期望 GitHub %q 合法，实际: %v", okGH, err)
		}
	}
	for _, badGH := range []string{"javascript:alert(1)", "/relative/path", "github.com/example-author", "https://github.com/a\"b"} {
		if err := ValidateAuthorGitHub(badGH); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法 GitHub %q 报错，实际: %v", badGH, err)
		}
	}
	for _, okQQ := range []string{"", "10000", "100000001", "123456789012345"} {
		if err := ValidateAuthorQQ(okQQ); err != nil {
			t.Errorf("期望 QQ %q 合法，实际: %v", okQQ, err)
		}
	}
	for _, badQQ := range []string{"1234", "1234567890123456", "10000000a", "100 000"} {
		if err := ValidateAuthorQQ(badQQ); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法 QQ %q 报错，实际: %v", badQQ, err)
		}
	}
	for _, okWX := range []string{"", "ab", "demo_wechat", "wx_id-2026"} {
		if err := ValidateAuthorWechat(okWX); err != nil {
			t.Errorf("期望微信 %q 合法，实际: %v", okWX, err)
		}
	}
	for _, badWX := range []string{"a", strings.Repeat("w", 41), "wx id", "微信名", "wx<script>"} {
		if err := ValidateAuthorWechat(badWX); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法微信 %q 报错，实际: %v", badWX, err)
		}
	}

	// 4. 评论与通知枚举校验。
	for _, s := range []CommentStatus{CommentStatusApproved, CommentStatusPending, CommentStatusSpam} {
		if err := ValidateCommentStatus(s); err != nil {
			t.Errorf("期望评论状态 %q 合法: %v", s, err)
		}
	}
	if err := ValidateCommentStatus("deleted"); !errors.Is(err, ErrValidation) {
		t.Errorf("期望非法评论状态报错")
	}
	for _, tt := range []CommentTargetType{CommentTargetPost, CommentTargetPage} {
		if err := ValidateCommentTargetType(tt); err != nil {
			t.Errorf("期望评论目标类型 %q 合法: %v", tt, err)
		}
	}
	if err := ValidateCommentTargetType("link"); !errors.Is(err, ErrValidation) {
		t.Errorf("期望非法目标类型报错")
	}
	for _, nt := range []NotifyChannelType{NotifyChannelTelegram, NotifyChannelWeCom, NotifyChannelSMTP} {
		if err := ValidateNotifyChannelType(nt); err != nil {
			t.Errorf("期望通知渠道类型 %q 合法: %v", nt, err)
		}
	}
	if err := ValidateNotifyChannelType("slack"); !errors.Is(err, ErrValidation) {
		t.Errorf("期望非法渠道类型报错")
	}
	if err := ValidateNotifyEvents([]NotifyEventType{NotifyEventCommentCreated, NotifyEventCommentReplied, NotifyEventPostPublished}); err != nil {
		t.Errorf("合法事件列表应通过: %v", err)
	}
	if err := ValidateNotifyEvents([]NotifyEventType{NotifyEventCommentCreated, NotifyEventCommentCreated}); !errors.Is(err, ErrValidation) {
		t.Errorf("重复事件应拦截")
	}
	if err := ValidateNotifyEvents([]NotifyEventType{"unknown.event"}); !errors.Is(err, ErrValidation) {
		t.Errorf("未知事件应拦截")
	}

	// 5. ParseSiteConfig 对非法新字段安全回退。
	dirty := ParseSiteConfig(map[string]string{
		SettingAuthorGitHub:      "javascript:alert(1)",
		SettingAuthorQQ:          "bad-qq",
		SettingAuthorWechat:      "bad space",
		SettingCommentProvider:   "invalid",
		SettingCommentModeration: "true",
	}, "https://blog.example.com")
	if dirty.AuthorGitHub != "" || dirty.AuthorQQ != "" || dirty.AuthorWechat != "" || dirty.CommentProvider != "builtin" || !dirty.CommentModeration {
		t.Fatalf("ParseSiteConfig 新字段安全回退异常: %+v", dirty)
	}
}

func TestUserValidatorsAndRegistrationSetting(t *testing.T) {
	// 1. 用户名校验。
	for _, okName := range []string{"abc", "alice_2026", "bob-01", "A1B2c3_d4-e5f6g7h8i9j0k1"} {
		if err := ValidateUsername(okName); err != nil {
			t.Errorf("期望合法用户名 %q 通过，实际: %v", okName, err)
		}
	}
	for _, badName := range []string{
		"", "ab", strings.Repeat("a", 25), "_alice", "alice_", "-bob", "bob-",
		"alice@bob", "中文名", "a b", "admin", "ADMIN", "system", "root",
	} {
		if err := ValidateUsername(badName); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法或保留用户名 %q 返回 ErrValidation，实际: %v", badName, err)
		}
	}

	// 1.5. 博主前台账号用户名校验（放行 admin/root 等保留字并支持 3-32 位不含空白或 @）。
	for _, okAuthor := range []string{"admin", "root", "system", "author_dev", strings.Repeat("a", 32)} {
		if err := ValidateAuthorUsername(okAuthor); err != nil {
			t.Errorf("期望合法博主用户名 %q 通过，实际: %v", okAuthor, err)
		}
	}
	for _, badAuthor := range []string{"", "ab", strings.Repeat("a", 33), "ad min", "admin\t1", "admin@site", "admin\x00"} {
		if err := ValidateAuthorUsername(badAuthor); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法博主用户名 %q 返回 ErrValidation，实际: %v", badAuthor, err)
		}
	}

	// 2. 邮箱校验。
	for _, okEmail := range []string{"user@example.com", "Alice.Bob+1@sub.domain.org", "  test@x.io "} {
		if err := ValidateUserEmail(okEmail); err != nil {
			t.Errorf("期望合法邮箱 %q 通过，实际: %v", okEmail, err)
		}
	}
	longEmail := strings.Repeat("a", 110) + "@example.com"
	for _, badEmail := range []string{
		"", "   ", "not-email", "user@localhost", "user@.com", "user@a..b.com",
		"Alice <a@example.com>", "a b@example.com", longEmail,
	} {
		if err := ValidateUserEmail(badEmail); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法邮箱 %q 返回 ErrValidation，实际: %v", badEmail, err)
		}
	}

	// 3. 密码校验（8-128 字节）。
	for _, okPwd := range []string{"12345678", "Pass@2026!", strings.Repeat("x", 128)} {
		if err := ValidateUserPassword(okPwd); err != nil {
			t.Errorf("期望合法密码长度 %d 通过，实际: %v", len(okPwd), err)
		}
	}
	for _, badPwd := range []string{"", "1234567", strings.Repeat("x", 129), "abc\x00def123"} {
		if err := ValidateUserPassword(badPwd); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法密码返回 ErrValidation，实际: %v", err)
		}
	}

	// 4. 昵称、简介、状态与 HTTP URL 校验。
	if err := ValidateUserNickname("测试昵称"); err != nil {
		t.Errorf("合法昵称校验失败: %v", err)
	}
	for _, badNick := range []string{"", "   ", "a\nb", "a\tb", strings.Repeat("字", 33)} {
		if err := ValidateUserNickname(badNick); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法昵称 %q 返回 ErrValidation，实际: %v", badNick, err)
		}
	}
	if err := ValidateUserBio(""); err != nil {
		t.Errorf("空简介应合法: %v", err)
	}
	if err := ValidateUserBio(strings.Repeat("简", 200)); err != nil {
		t.Errorf("200 字简介应合法: %v", err)
	}
	if err := ValidateUserBio(strings.Repeat("简", 201)); !errors.Is(err, ErrValidation) {
		t.Errorf("201 字简介应返回 ErrValidation")
	}
	if err := ValidateUserStatus(UserStatusActive); err != nil {
		t.Errorf("active 状态应合法: %v", err)
	}
	if err := ValidateUserStatus(UserStatusDisabled); err != nil {
		t.Errorf("disabled 状态应合法: %v", err)
	}
	if err := ValidateUserStatus("banned"); !errors.Is(err, ErrValidation) {
		t.Errorf("非法用户状态应返回 ErrValidation")
	}
	if err := ValidateHTTPURL("website", "https://example.com"); err != nil {
		t.Errorf("合法个人网站应通过: %v", err)
	}
	if err := ValidateHTTPURL("website", "javascript:alert(1)"); !errors.Is(err, ErrValidation) {
		t.Errorf("javascript: 链接应返回 ErrValidation")
	}

	// 5. 注册开关默认值与 ParseSiteConfig。
	defCfg := ParseSiteConfig(nil, "https://blog.example.com")
	if !defCfg.UserRegistrationEnabled {
		t.Fatalf("默认应开启新用户注册")
	}
	closedCfg := ParseSiteConfig(map[string]string{
		SettingUserRegistrationEnabled: "false",
	}, "https://blog.example.com")
	if closedCfg.UserRegistrationEnabled {
		t.Fatalf("user_registration_enabled=false 时应关闭注册")
	}

	// 6. 自动摘要剥离代码块头部语言标签与复制按钮文案。
	codeHTML := `<h2>示例</h2><div class="code-block"><div class="code-header"><span class="code-dots"></span><span class="code-lang">go</span><button type="button" class="code-copy">复制</button></div><pre><code>fmt.Println("hi")</code></pre></div><p>正文简介内容。</p>`
	sum := EffectiveSummary("", codeHTML, 140)
	if strings.Contains(sum, "复制") || strings.Contains(sum, "go") {
		t.Fatalf("自动摘要不应包含代码块头部 UI 文案，实际: %q", sum)
	}
	if !strings.Contains(sum, "正文简介内容") {
		t.Fatalf("自动摘要应保留正常段落内容，实际: %q", sum)
	}

	// 7. ParseSiteConfig 读取期应过滤危险站点媒体 URL 协议。
	badSiteCfg := ParseSiteConfig(map[string]string{
		SettingSiteLogo:       "javascript:alert(1)",
		SettingSiteFavicon:    "data:text/html,<script>",
		SettingOGDefaultImage: "//evil.example.com/a.png",
		SettingAuthorAvatar:   "vbscript:evil()",
		SettingAuthorCover:    "https://cdn.example.com/cover.webp",
	}, "https://blog.example.com")
	if badSiteCfg.SiteLogo != "" || badSiteCfg.SiteFavicon != "" || badSiteCfg.OGDefaultImage != "" || badSiteCfg.AuthorAvatar != "" {
		t.Fatalf("ParseSiteConfig 应清零危险媒体 URL: %+v", badSiteCfg)
	}
	if badSiteCfg.AuthorCover != "https://cdn.example.com/cover.webp" {
		t.Fatalf("合法 HTTPS 媒体 URL 不应被清零: %q", badSiteCfg.AuthorCover)
	}

	// 8. Docker 监听地址与用户真实 IP 请求头校验及默认值。
	if defCfg.DockerListenHost != DefaultDockerListenHost {
		t.Fatalf("默认 DockerListenHost 应为 %q，实际 %q", DefaultDockerListenHost, defCfg.DockerListenHost)
	}
	if defCfg.RealIPHeader != DefaultRealIPHeader {
		t.Fatalf("默认 RealIPHeader 应为 %q，实际 %q", DefaultRealIPHeader, defCfg.RealIPHeader)
	}
	for _, validHost := range []string{"", "127.0.0.1", "0.0.0.0", "::1", "[::1]", "192.168.1.10"} {
		if err := ValidateDockerListenHost(validHost); err != nil {
			t.Errorf("合法 Docker 监听地址 %q 不应报错: %v", validHost, err)
		}
	}
	for _, badHost := range []string{"localhost", "example.com", "127.0.0.1:8080", "0.0.0.0/0", "fe80::1%eth0"} {
		if err := ValidateDockerListenHost(badHost); !errors.Is(err, ErrValidation) {
			t.Errorf("非法 Docker 监听地址 %q 应返回 ErrValidation，实际 %v", badHost, err)
		}
	}
	if got := NormalizeDockerListenHost(" [::1] "); got != "::1" {
		t.Errorf("NormalizeDockerListenHost([::1]) 应去掉方括号，实际 %q", got)
	}
	if got := NormalizeDockerListenHost("invalid"); got != DefaultDockerListenHost {
		t.Errorf("非法监听地址应回退默认 %q，实际 %q", DefaultDockerListenHost, got)
	}

	for _, validHdr := range []string{"", "EO-Connecting-IP", "CF-Connecting-IP", "X-Real-IP", "X-Forwarded-For", "Ali-CDN-Real-IP"} {
		if err := ValidateRealIPHeader(validHdr); err != nil {
			t.Errorf("合法真实 IP 请求头 %q 不应报错: %v", validHdr, err)
		}
	}
	for _, badHdr := range []string{"123Header", "Bad Header", "X-IP:1", "Host", "authorization", "Cookie", "User-Agent"} {
		if err := ValidateRealIPHeader(badHdr); !errors.Is(err, ErrValidation) {
			t.Errorf("非法真实 IP 请求头 %q 应返回 ErrValidation，实际 %v", badHdr, err)
		}
	}
	if got := NormalizeRealIPHeader("  EO-Connecting-IP  "); got != "EO-Connecting-IP" {
		t.Errorf("NormalizeRealIPHeader 应保留大小写，实际 %q", got)
	}
	if got := NormalizeRealIPHeader(""); got != DefaultRealIPHeader {
		t.Errorf("空真实 IP 请求头应回退默认 %q，实际 %q", DefaultRealIPHeader, got)
	}

	// 9. custom_head_html 与 robots_txt 体积上限与 NUL 字节拦截。
	if err := ValidateCustomHeadHTML(`<meta name="verify" content="ok">`); err != nil {
		t.Errorf("合法 custom_head_html 不应报错: %v", err)
	}
	if err := ValidateCustomHeadHTML(strings.Repeat("a", MaxCustomHeadHTMLBytes+1)); !errors.Is(err, ErrValidation) {
		t.Errorf("超长 custom_head_html 应返回 ErrValidation，实际 %v", err)
	}
	if err := ValidateCustomHeadHTML("abc\x00def"); !errors.Is(err, ErrValidation) {
		t.Errorf("含 NUL 的 custom_head_html 应返回 ErrValidation，实际 %v", err)
	}
	if err := ValidateRobotsTxt("User-agent: *\nAllow: /"); err != nil {
		t.Errorf("合法 robots_txt 不应报错: %v", err)
	}
	if err := ValidateRobotsTxt(strings.Repeat("b", MaxRobotsTxtBytes+1)); !errors.Is(err, ErrValidation) {
		t.Errorf("超长 robots_txt 应返回 ErrValidation，实际 %v", err)
	}

	// 10. 信任反代 CIDR 解析、规范化、去重与边界校验。
	parsed, err := ParseTrustedProxies("127.0.0.1, ::1/128; 172.16.0.1/12\n0.0.0.0/0, 127.0.0.1/32, [::1]")
	if err != nil {
		t.Fatalf("合法信任反代 CIDR 解析失败: %v", err)
	}
	wantFormatted := "127.0.0.1/32, ::1/128, 172.16.0.0/12, 0.0.0.0/0"
	if got := FormatTrustedProxies(parsed); got != wantFormatted {
		t.Errorf("去重与掩码规范化结果不符: want=%q got=%q", wantFormatted, got)
	}
	if got := NormalizeTrustedProxies("0.0.0.0/0, ::/0"); got != "0.0.0.0/0, ::/0" {
		t.Errorf("NormalizeTrustedProxies 全网段保留异常: got=%q", got)
	}
	if !IsIPInPrefixes(netip.MustParseAddr("203.0.113.55"), parsed) {
		t.Errorf("包含 0.0.0.0/0 时应命中任意 IPv4 地址")
	}
	if !IsIPInPrefixes(netip.MustParseAddr("::ffff:172.17.0.1"), parsed) {
		t.Errorf("IPv4-mapped IPv6 地址应解包后命中 172.16.0.0/12")
	}
	if err := ValidateTrustedProxies(""); err != nil {
		t.Errorf("空信任反代配置应允许通过以回退默认: %v", err)
	}
	for _, badTP := range []string{
		"not-an-ip",
		"10.0.0.1/33",
		"::1/129",
		"fe80::1%eth0",
		"fe80::1%eth0/64",
		"127.0.0.1\x00",
	} {
		if err := ValidateTrustedProxies(badTP); !errors.Is(err, ErrValidation) {
			t.Errorf("非法信任反代 %q 应返回 ErrValidation，实际 %v", badTP, err)
		}
	}
	var many []string
	for i := 0; i <= MaxTrustedProxyEntries; i++ {
		many = append(many, fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}
	if err := ValidateTrustedProxies(strings.Join(many, ",")); !errors.Is(err, ErrValidation) {
		t.Errorf("超过 %d 条信任反代条目应返回 ErrValidation，实际 %v", MaxTrustedProxyEntries, err)
	}
}

func TestGEODomainContractsAndRules(t *testing.T) {
	// 1. Post.MarkdownURLPath() 路径拼接。
	post := Post{Slug: "go-geo-architecture"}
	if got := post.MarkdownURLPath(); got != "/posts/go-geo-architecture.md" {
		t.Errorf("MarkdownURLPath() = %q, want %q", got, "/posts/go-geo-architecture.md")
	}

	// 2. PageMeta.MarkdownURL 字段可用性。
	meta := PageMeta{
		Title:       "示例文章",
		Canonical:   "https://blog.example.com/posts/go-geo-architecture.html",
		MarkdownURL: "https://blog.example.com/posts/go-geo-architecture.md",
	}
	if meta.MarkdownURL != "https://blog.example.com/posts/go-geo-architecture.md" {
		t.Errorf("PageMeta.MarkdownURL 不符: %q", meta.MarkdownURL)
	}

	// 3. SEOSuggestion 向后兼容性（旧 4 字段 JSON 解析与新字段 omitempty）。
	legacyJSON := `{"slug":"legacy-post","seo_title":"旧标题","seo_description":"旧描述","tags":["Go","SQLite"]}`
	var legacySug SEOSuggestion
	if err := json.Unmarshal([]byte(legacyJSON), &legacySug); err != nil {
		t.Fatalf("旧版 SEOSuggestion 反序列化失败: %v", err)
	}
	if legacySug.Slug != "legacy-post" || legacySug.Summary != "" || len(legacySug.FAQs) != 0 {
		t.Fatalf("旧版 SEOSuggestion 字段异常: %+v", legacySug)
	}
	marshaledLegacy, err := json.Marshal(legacySug)
	if err != nil {
		t.Fatalf("旧版 SEOSuggestion 序列化失败: %v", err)
	}
	if strings.Contains(string(marshaledLegacy), `"summary"`) || strings.Contains(string(marshaledLegacy), `"faqs"`) {
		t.Errorf("空 summary/faqs 应通过 omitempty 省略，实际 JSON: %s", marshaledLegacy)
	}

	geoSug := SEOSuggestion{
		Slug:           "geo-post",
		SEOTitle:       "GEO 标题",
		SEODescription: "GEO 描述",
		Tags:           []string{"GEO"},
		Summary:        "核心摘要",
		FAQs:           []FAQItem{{Question: "什么是 GEO？", Answer: "生成式引擎优化。"}},
	}
	marshaledGEO, err := json.Marshal(geoSug)
	if err != nil {
		t.Fatalf("新版 SEOSuggestion 序列化失败: %v", err)
	}
	var roundTripGEO SEOSuggestion
	if err := json.Unmarshal(marshaledGEO, &roundTripGEO); err != nil {
		t.Fatalf("新版 SEOSuggestion 反序列化失败: %v", err)
	}
	if roundTripGEO.Summary != "核心摘要" || len(roundTripGEO.FAQs) != 1 || roundTripGEO.FAQs[0].Question != "什么是 GEO？" {
		t.Errorf("新版 SEOSuggestion 往返解析异常: %+v", roundTripGEO)
	}

	// 4. llms.txt 与 llms-full.txt 保留字及后台路径首段拦截。
	for _, reserved := range []string{"llms.txt", "LLMS.TXT", "llms-full.txt", "LLMS-FULL.TXT"} {
		if !IsReservedPageSlug(reserved, "/admin", "") {
			t.Errorf("期望 %q 被 IsReservedPageSlug 判定为保留字", reserved)
		}
		if _, ok := adminForbiddenFirstSegments[strings.ToLower(reserved)]; !ok {
			t.Errorf("期望 adminForbiddenFirstSegments 包含 %q", strings.ToLower(reserved))
		}
		if _, err := NormalizeAdminPath("/" + reserved); !errors.Is(err, ErrValidation) {
			t.Errorf("期望 NormalizeAdminPath(/%s) 被拦截，实际: %v", reserved, err)
		}
	}

	// 5. ValidateAuthorJobTitle 边界与控制字符测试。
	for _, okTitle := range []string{
		"",
		"   ",
		"Go 后端工程师",
		"Staff Software Engineer & Technical Writer",
		strings.Repeat("a", 80),
		strings.Repeat("岗", 80),
	} {
		if err := ValidateAuthorJobTitle(okTitle); err != nil {
			t.Errorf("期望合法头衔 %q 通过校验，实际: %v", okTitle, err)
		}
	}
	for _, badTitle := range []string{
		strings.Repeat("a", 81),
		strings.Repeat("岗", 81),
		"Go\nEngineer",
		"Go\rEngineer",
		"Go\tEngineer",
		"Go\x00Engineer",
		"Go\x1fEngineer",
		"Go\x7fEngineer",
	} {
		if err := ValidateAuthorJobTitle(badTitle); !errors.Is(err, ErrValidation) {
			t.Errorf("期望非法头衔 %q 返回 ErrValidation，实际: %v", badTitle, err)
		}
	}

	// 6. NormalizeKnowsAbout 去重、清洗、截断与数量上限测试。
	emptyOut := NormalizeKnowsAbout([]string{"", "   ", "\x00", "Go\nSQL", "bad\titem", "del\x7f"})
	if emptyOut == nil || len(emptyOut) != 0 {
		t.Errorf("无有效项时应返回非 nil 空切片 []string{}，实际: %#v", emptyOut)
	}
	longTopic45 := strings.Repeat("技", 45)
	longTopic40 := strings.Repeat("技", 40)
	normalized := NormalizeKnowsAbout([]string{
		"  Go  ",
		"SQLite",
		"go",
		"SQLITE",
		"bad\nline",
		"null\x00byte",
		longTopic45,
		longTopic40,
		"Cloud Native",
	})
	wantNormalized := []string{"Go", "SQLite", longTopic40, "Cloud Native"}
	if !slices.Equal(normalized, wantNormalized) {
		t.Errorf("NormalizeKnowsAbout 结果不符: got=%#v, want=%#v", normalized, wantNormalized)
	}
	for _, item := range normalized {
		if utf8.RuneCountInString(item) > 40 {
			t.Errorf("NormalizeKnowsAbout 输出项超出 40 rune: %q", item)
		}
	}

	var over20 []string
	for i := 1; i <= 25; i++ {
		over20 = append(over20, fmt.Sprintf("Topic-%02d", i))
	}
	capped := NormalizeKnowsAbout(over20)
	if len(capped) != 20 || capped[0] != "Topic-01" || capped[19] != "Topic-20" {
		t.Errorf("NormalizeKnowsAbout 数量上限截断异常: len=%d, got=%#v", len(capped), capped)
	}

	// 7. ParseSiteConfig 默认与自定义解析 author_job_title 与 author_knows_about。
	defCfg := ParseSiteConfig(nil, "https://blog.example.com")
	if defCfg.AuthorJobTitle != "" {
		t.Errorf("默认 AuthorJobTitle 应为空，实际: %q", defCfg.AuthorJobTitle)
	}
	if defCfg.AuthorKnowsAbout == nil || len(defCfg.AuthorKnowsAbout) != 0 {
		t.Errorf("默认 AuthorKnowsAbout 应为非 nil 空切片，实际: %#v", defCfg.AuthorKnowsAbout)
	}

	jsonCfg := ParseSiteConfig(map[string]string{
		SettingAuthorJobTitle:   "  独立开发者 & 架构师  ",
		SettingAuthorKnowsAbout: `["Go", "SQLite", "go", "bad\u0000item", "Distributed Systems"]`,
	}, "https://blog.example.com")
	if jsonCfg.AuthorJobTitle != "独立开发者 & 架构师" {
		t.Errorf("AuthorJobTitle 解析异常: %q", jsonCfg.AuthorJobTitle)
	}
	if !slices.Equal(jsonCfg.AuthorKnowsAbout, []string{"Go", "SQLite", "Distributed Systems"}) {
		t.Errorf("AuthorKnowsAbout JSON 数组解析异常: %#v", jsonCfg.AuthorKnowsAbout)
	}

	csvCfg := ParseSiteConfig(map[string]string{
		SettingAuthorJobTitle:   "Senior\nEngineer",
		SettingAuthorKnowsAbout: " Go, SQLite，Kubernetes , go， ",
	}, "https://blog.example.com")
	if csvCfg.AuthorJobTitle != "" {
		t.Errorf("包含控制字符的 AuthorJobTitle 应置空，实际: %q", csvCfg.AuthorJobTitle)
	}
	if !slices.Equal(csvCfg.AuthorKnowsAbout, []string{"Go", "SQLite", "Kubernetes"}) {
		t.Errorf("AuthorKnowsAbout 逗号分隔解析异常: %#v", csvCfg.AuthorKnowsAbout)
	}

	invalidCfg := ParseSiteConfig(map[string]string{
		SettingAuthorJobTitle:   strings.Repeat("长", 81),
		SettingAuthorKnowsAbout: `["Go",`,
	}, "https://blog.example.com")
	if invalidCfg.AuthorJobTitle != "" {
		t.Errorf("超长 AuthorJobTitle 应置空，实际: %q", invalidCfg.AuthorJobTitle)
	}
	if invalidCfg.AuthorKnowsAbout == nil || len(invalidCfg.AuthorKnowsAbout) != 0 {
		t.Errorf("损坏 JSON 的 AuthorKnowsAbout 应安全回退为空切片，实际: %#v", invalidCfg.AuthorKnowsAbout)
	}
}

func TestValidatePostSlugAndFilterSpecificPrefixes(t *testing.T) {
	if err := ValidatePostSlug("index"); !errors.Is(err, ErrReservedSlug) {
		t.Fatalf("文章 Slug 为 index 期望返回 ErrReservedSlug，实际: %v", err)
	}
	if err := ValidatePostSlug("hello-world"); err != nil {
		t.Fatalf("合法文章 Slug 不应报错: %v", err)
	}
	filtered := FilterSpecificPrefixes([]netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/0"),
		netip.MustParsePrefix("::/0"),
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("172.16.0.0/12"),
	})
	if len(filtered) != 2 {
		t.Fatalf("FilterSpecificPrefixes 应仅保留 2 个非通配前缀，实际: %v", filtered)
	}
}
