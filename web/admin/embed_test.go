package adminassets

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

func TestEmbeddedAssetsCompleteAndZeroEmoji(t *testing.T) {
	required := []string{
		"index.html",
		"assets/admin.css",
		"assets/editor.css",
		"assets/icons.js",
		"assets/api.js",
		"assets/md-editor.js",
		"assets/editor.js",
		"assets/nav.js",
		"assets/comments.js",
		"assets/users.js",
		"assets/notifications.js",
		"assets/analytics.js",
		"assets/app.js",
	}

	inlineEventRe := regexp.MustCompile(`(?i)\son(?:click|change|input|submit|load|error)\s*=`)

	for _, name := range required {
		data, err := fs.ReadFile(FS, name)
		if err != nil {
			t.Fatalf("缺少嵌入式静态资源 %s: %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("静态资源 %s 内容为空", name)
		}
		text := string(data)

		// 铁律校验：严禁包含任何 Emoji 充当功能图标。
		for _, r := range text {
			if isEmojiRune(r) {
				t.Errorf("静态资源 %s 检测到禁止使用的 Emoji 字符 U+%04X", name, r)
			}
		}

		// CSP 严格策略校验：禁止内联事件处理器（如 onclick=）。
		if loc := inlineEventRe.FindString(text); loc != "" {
			t.Errorf("静态资源 %s 检测到内联事件处理器 %q，违反严格 CSP", name, loc)
		}
	}

	indexHTML, _ := fs.ReadFile(FS, "index.html")
	idx := string(indexHTML)
	for _, marker := range []string{
		"window.__ZBLOG_ADMIN_BASE__",
		"__ADMIN_BASE_JSON__",
		"__ADMIN_BASE_ATTR__",
		"__CSP_NONCE__",
		`rel="icon"`,
		"%23409eff",
		"assets/editor.css",
		"assets/md-editor.js",
		"assets/nav.js",
		"assets/comments.js",
		"assets/users.js",
		"assets/notifications.js",
		"assets/analytics.js",
	} {
		if !strings.Contains(idx, marker) {
			t.Errorf("index.html 缺少预期标记 %s", marker)
		}
	}

	cssRaw, _ := fs.ReadFile(FS, "assets/admin.css")
	css := string(cssRaw)
	for _, token := range []string{
		".btn.mobile-menu-btn",
		"--tp-brand: #409eff",
		"--tp-brand-text: #006bd8",
		"--tp-brand-solid: #0071e7",
		"--tp-dark-brand-text: #5faeff",
		".icon-color",
		".color-icon-grid",
		".color-picker-row",
		".color-swatch-list",
		".nav-max-card",
		".sidebar.collapsed",
		"width: 64px;",
		".btn.sidebar-collapse-btn",
		".comment-card",
		".user-card",
		".user-avatar",
		".notify-card",
		"progress.z-progress",
		".media-file-preview",
		".nav-divider",
		".panel-loading-overlay",
		".view-enter",
		".an-kpi-grid",
		".an-chart-svg",
		".an-table-wrap",
	} {
		if !strings.Contains(css, token) {
			t.Errorf("admin.css 缺少预期规则或样式 Token %q", token)
		}
	}

	iconsRaw, _ := fs.ReadFile(FS, "assets/icons.js")
	iconsJS := string(iconsRaw)
	for _, iconName := range []string{
		"'panel-left-close'", "'panel-left-open'", "'message-square'", "'bell'", "'send'", "'reply'", "'users'", "'user-check'", "'user-x'", "'mail'",
		"'undo-2'", "'redo-2'", "'strikethrough'", "'list-ordered'", "'check-square'", "'minus'", "'table'", "'file-code'", "'maximize-2'", "'minimize-2'",
		"'panel-right-close'", "'panel-right-open'", "'paperclip'", "'list-tree'", "'more-horizontal'", "'chevron-down'", "'case-sensitive'", "'replace'",
		"'arrow-up-down'", "'calendar'", "'folder-plus'", "'bookmark'", "'type'", "'hash'", "'highlighter'", "'command'",
		"'file'", "'file-archive'", "'package'", "'video'", "'music'", "'file-spreadsheet'",
		"'activity'", "'bot'", "'radar'", "'trending-up'",
	} {
		if !strings.Contains(iconsJS, iconName) {
			t.Errorf("icons.js 缺少预期线性 SVG 图标 %s", iconName)
		}
	}

	editorCSSRaw, _ := fs.ReadFile(FS, "assets/editor.css")
	editorCSS := string(editorCSSRaw)
	for _, token := range []string{
		".te-studio",
		".te-resizer",
		".te-editor.is-fullscreen",
		"scrollbar-color",
		"@supports (position-area: block-end)",
	} {
		if !strings.Contains(editorCSS, token) {
			t.Errorf("editor.css 缺少预期创作台样式或现代 CSS 特性 %q", token)
		}
	}

	mdEditorRaw, _ := fs.ReadFile(FS, "assets/md-editor.js")
	mdEditorJS := string(mdEditorRaw)
	for _, marker := range []string{"ZBlogMdEditor", "focusgroup", "isComposing", "keyCode === 229", "openAttachmentModal", "openVideoModal", `data-te-cmd="video"`, "insertMedia", "insertVideo"} {
		if !strings.Contains(mdEditorJS, marker) {
			t.Errorf("md-editor.js 缺少预期编辑器核心标记 %s", marker)
		}
	}
	if idx := strings.Index(mdEditorJS, "function openVideoModal()"); idx < 0 || !strings.Contains(mdEditorJS[idx:min(len(mdEditorJS), idx+400)], "var loadSeq = 0;") {
		t.Errorf("md-editor.js 的 openVideoModal 顶部缺少 var loadSeq = 0; 声明")
	}

	apiRaw, _ := fs.ReadFile(FS, "assets/api.js")
	apiJS := string(apiRaw)
	for _, marker := range []string{"buildMediaInsertMarkdown", "buildVideoInsertMarkdown", "setContainerLoading", "animateEnter", "getMaxUploadMB", "renderMediaThumbHTML"} {
		if !strings.Contains(apiJS, marker) {
			t.Errorf("api.js 缺少预期媒体上传辅助标记 %s", marker)
		}
	}
	if strings.Contains(apiJS, "getMediaCategoryLabel") {
		t.Errorf("api.js 不应保留未引用的死代码 getMediaCategoryLabel")
	}

	editorRaw, _ := fs.ReadFile(FS, "assets/editor.js")
	editorJS := string(editorRaw)
	for _, marker := range []string{"renderPageEditor", "te-side-tab", "ed-published-at", "zblog-editor-draft:", "confirmLeaveIfDirty", "unmount", "/flags"} {
		if !strings.Contains(editorJS, marker) {
			t.Errorf("editor.js 缺少预期创作台集成标记 %s", marker)
		}
	}

	appRaw, _ := fs.ReadFile(FS, "assets/app.js")
	appJS := string(appRaw)
	for _, marker := range []string{
		"applyAdminThemePalette",
		"zblog-admin-sidebar-collapsed",
		`id="btn-sidebar-collapse"`,
		`data-tax-tab="categories"`,
		`data-tax-tab="tags"`,
		"分类管理",
		"标签管理",
		`id="s-show-hero"`,
		`id="s-hero-img"`,
		`id="s-founded"`,
		`id="btn-pick-hero-img"`,
		`id="s-theme-color-picker"`,
		`id="s-theme-color"`,
		`id="btn-reset-theme-color"`,
		`id="s-loading-anim"`,
		`id="a-github"`,
		`id="a-qq"`,
		`id="a-wechat"`,
		`value="builtin"`,
		`id="c-moderation"`,
		`name="comment_moderation"`,
		`id="u-reg-enabled"`,
		`name="user_registration_enabled"`,
		`data-stab="system"`,
		`id="sys-trusted-proxies"`,
		`id="btn-add-any-ipv4"`,
		`0.0.0.0/0`,
		`id="sys-real-ip-header"`,
		`EO-Connecting-IP`,
		"smtp_configured",
		`id="stat-card-users"`,
		`id="stat-card-analytics"`,
		"ZBlogUsers.renderUsersView",
		"ZBlogAnalytics.renderAnalyticsView",
		`value="concise"`,
		`value="lollipop"`,
		`value="taiji"`,
		`value="device"`,
		`value="none"`,
		"/flags",
	} {
		if !strings.Contains(appJS, marker) {
			t.Errorf("app.js 缺少预期站点设置、侧栏或 Tabs 标记 %s", marker)
		}
	}

	// 严格断言左侧边栏 12 项全 4 字工整标题及精确顺序（概览与流量 → 内容创作与素材 → 读者互动 → 站点与系统配置）。
	orderedNavItems := []string{
		`{ key: 'dashboard', label: '数据概览'`,
		`{ key: 'analytics', label: '流量分析'`,
		`{ key: 'posts', label: '文章管理'`,
		`{ key: 'taxonomies', label: '分类标签'`,
		`{ key: 'pages', label: '页面管理'`,
		`{ key: 'media', label: '媒体资源'`,
		`{ key: 'comments', label: '评论管理'`,
		`{ key: 'users', label: '用户管理'`,
		`{ key: 'nav', label: '顶部导航'`,
		`{ key: 'links', label: '友情链接'`,
		`{ key: 'notifications', label: '通知管理'`,
		`{ key: 'settings', label: '站点设置'`,
	}
	prevPos := -1
	for _, entry := range orderedNavItems {
		pos := strings.Index(appJS, entry)
		if pos < 0 {
			t.Fatalf("app.js 侧边导航缺少预期项 %s", entry)
		}
		if pos <= prevPos {
			t.Errorf("app.js 侧边导航顺序错误：%s 出现在前一项之前", entry)
		}
		prevPos = pos
	}

	navRaw, _ := fs.ReadFile(FS, "assets/nav.js")
	navJS := string(navRaw)
	for _, marker := range []string{"/assets/theme-sprite.svg#", `id="nav-max-visible"`, `name="nav_max_visible"`, "max_visible"} {
		if !strings.Contains(navJS, marker) {
			t.Errorf("nav.js 缺少预期导航图标或桌面端最大显示数配置 %s", marker)
		}
	}

	commentsRaw, _ := fs.ReadFile(FS, "assets/comments.js")
	commentsJS := string(commentsRaw)
	for _, marker := range []string{"ZBlogComments", "/api/comments", `id="comments-search"`, `id="reply-content"`, "博主回复", "待审核", "注册用户", "user_id"} {
		if !strings.Contains(commentsJS, marker) {
			t.Errorf("comments.js 缺少预期评论管理逻辑 %s", marker)
		}
	}

	usersRaw, _ := fs.ReadFile(FS, "assets/users.js")
	usersJS := string(usersRaw)
	for _, marker := range []string{"ZBlogUsers", "/api/users", `id="users-search"`, "已禁用", "confirmDialog"} {
		if !strings.Contains(usersJS, marker) {
			t.Errorf("users.js 缺少预期用户管理逻辑 %s", marker)
		}
	}

	notifyRaw, _ := fs.ReadFile(FS, "assets/notifications.js")
	notifyJS := string(notifyRaw)
	for _, marker := range []string{"ZBlogNotifications", "/api/notifications", "Telegram Bot", "企业微信", "SMTP 邮箱", "发送测试", `id="nf-tg-token"`, `id="nf-wc-url"`, `id="nf-smtp-host"`} {
		if !strings.Contains(notifyJS, marker) {
			t.Errorf("notifications.js 缺少预期通知管理逻辑 %s", marker)
		}
	}

	if strings.Contains(appJS, "realIPInput.value.trim() || 'EO-Connecting-IP'") {
		t.Errorf("app.js 清空真实 IP 请求头时不应回退至 EO-Connecting-IP")
	}
	if !strings.Contains(appJS, "realIPInput.value.trim() || 'X-Forwarded-For'") {
		t.Errorf("app.js 清空真实 IP 请求头时应回退至 X-Forwarded-For")
	}

	analyticsRaw, _ := fs.ReadFile(FS, "assets/analytics.js")
	analyticsJS := string(analyticsRaw)
	for _, marker := range []string{
		"ZBlogAnalytics", "/api/analytics/overview", "/api/analytics/events", "/api/analytics/cleanup",
		"EO-Connecting-IP", `id="an-range-tabs"`, `id="an-chart-host"`, `id="an-f-type"`, "AI 爬虫", "搜索引擎",
		"search_bot_3xx_hits", "setSVGHidden", "removeAttribute('hidden')", "setAttribute('hidden', '')",
	} {
		if !strings.Contains(analyticsJS, marker) {
			t.Errorf("analytics.js 缺少预期流量看板逻辑 %s", marker)
		}
	}
}

func isEmojiRune(r rune) bool {
	return (r >= 0x1F300 && r <= 0x1FAFF) ||
		(r >= 0x2600 && r <= 0x27BF) ||
		r == 0xFE0F
}
