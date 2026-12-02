package domain

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"mime"
	"net/mail"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	slugRegexp              = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	usernameRegexp          = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9_-]{1,22}[a-zA-Z0-9])$`)
	verificationTokenRegexp = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	indexNowKeyRegexp       = regexp.MustCompile(`^[A-Za-z0-9-]{32,128}$`)
	foundedAtRegexp         = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	navIconRegexp           = regexp.MustCompile(`^[a-z0-9-]{0,40}$`)
	hexColorRegexp          = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	authorQQRegexp          = regexp.MustCompile(`^[0-9]{5,15}$`)
	authorWechatRegexp      = regexp.MustCompile(`^[a-zA-Z0-9_-]{2,40}$`)
	realIPHeaderRegexp      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
	htmlTagRegexp           = regexp.MustCompile(`<[^>]+>`)
	preBlockRegexp          = regexp.MustCompile(`(?is)<pre\b[^>]*>.*?</pre>`)
	codeHeaderRegexp        = regexp.MustCompile(`(?is)<div\b[^>]*class="[^"]*\bcode-header\b[^"]*"[^>]*>.*?</div>`)
)

// reservedUsernames 定义前台注册禁止使用的系统保留用户名。
var reservedUsernames = map[string]struct{}{
	"admin":         {},
	"administrator": {},
	"system":        {},
	"root":          {},
	"superuser":     {},
}

// staticReservedPageSlugs 定义独立页根路径 /{slug}/ 绝对禁止占用的静态系统保留字。
var staticReservedPageSlugs = map[string]struct{}{
	"posts":         {},
	"categories":    {},
	"tags":          {},
	"page":          {},
	"archives":      {},
	"search":        {},
	"account":       {},
	"assets":        {},
	"uploads":       {},
	"api":           {},
	"healthz":       {},
	"robots.txt":    {},
	"sitemap.xml":   {},
	"rss.xml":       {},
	"atom.xml":      {},
	"404.html":      {},
	"index.html":    {},
	"favicon.ico":   {},
	"llms.txt":      {},
	"llms-full.txt": {},
}

// adminForbiddenFirstSegments 定义 ZBLOG_ADMIN_PATH 首段不可冲突的系统核心前缀。
var adminForbiddenFirstSegments = map[string]struct{}{
	"api":           {},
	"assets":        {},
	"uploads":       {},
	"healthz":       {},
	"posts":         {},
	"categories":    {},
	"tags":          {},
	"page":          {},
	"archives":      {},
	"search":        {},
	"account":       {},
	"robots.txt":    {},
	"sitemap.xml":   {},
	"rss.xml":       {},
	"atom.xml":      {},
	"404.html":      {},
	"index.html":    {},
	"favicon.ico":   {},
	"llms.txt":      {},
	"llms-full.txt": {},
}

// staticReservedPostSlugs 禁止文章使用与 /posts/ 目录路由及静态入口冲突的保留 Slug。
var staticReservedPostSlugs = map[string]struct{}{
	"index": {},
}

// ValidateSlug 校验文章、分类、标签与独立页的 Slug 格式（小写 ASCII/数字/单连字符，长度 1..120）。
func ValidateSlug(slug string) error {
	if slug == "" {
		return NewValidationError("slug", "Slug 不能为空")
	}
	if len(slug) > 120 {
		return NewValidationError("slug", "Slug 长度不能超过 120 个字符")
	}
	if !slugRegexp.MatchString(slug) {
		return NewValidationError("slug", "Slug 仅允许小写字母、数字和单个连字符，且不能以连字符开头或结尾")
	}
	return nil
}

// ValidatePostSlug 组合校验文章 Slug 格式合法性与文章保留字冲突（如 index）。
func ValidatePostSlug(slug string) error {
	if err := ValidateSlug(slug); err != nil {
		return err
	}
	if _, reserved := staticReservedPostSlugs[strings.ToLower(strings.TrimSpace(slug))]; reserved {
		return fmt.Errorf("%w: %s", ErrReservedSlug, slug)
	}
	return nil
}

// IsReservedPageSlug 检查独立页 Slug 是否与系统保留字、后台路径首段或 IndexNow 密钥文件名冲突。
func IsReservedPageSlug(slug, adminPath, indexNowKey string) bool {
	s := strings.ToLower(strings.TrimSpace(slug))
	if s == "" {
		return true
	}
	if _, ok := staticReservedPageSlugs[s]; ok {
		return true
	}
	if adminSeg := firstPathSegment(adminPath); adminSeg != "" && s == strings.ToLower(adminSeg) {
		return true
	}
	if key := strings.ToLower(strings.TrimSpace(indexNowKey)); key != "" {
		if s == key || s == key+".txt" {
			return true
		}
	}
	return false
}

// ValidatePageSlug 组合校验独立页 Slug 合法性与系统保留字拦截。
func ValidatePageSlug(slug, adminPath, indexNowKey string) error {
	if err := ValidateSlug(slug); err != nil {
		return err
	}
	if IsReservedPageSlug(slug, adminPath, indexNowKey) {
		return fmt.Errorf("%w: %s", ErrReservedSlug, slug)
	}
	return nil
}

// ResolveCardMode 根据用户设定模式与有效封面数量执行自动降级（绝不填充随机风景占位图）。
func ResolveCardMode(mode CardMode, covers []CoverImage) CardMode {
	validCount := 0
	for _, c := range covers {
		if strings.TrimSpace(c.URL) != "" {
			validCount++
		}
	}
	if mode == CardModeNone || validCount == 0 {
		return CardModeNone
	}
	if mode == CardModeMultiple {
		if validCount < 3 {
			return CardModeDefault
		}
		return CardModeMultiple
	}
	if mode == CardModeSingle {
		return CardModeSingle
	}
	return CardModeDefault
}

// NormalizeSiteURL 校验并规范化 ZBLOG_SITE_URL（仅允许 http/https，小写协议与主机，去除尾部斜杠）。
func NormalizeSiteURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", NewValidationError("ZBLOG_SITE_URL", "站点地址不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", NewValidationError("ZBLOG_SITE_URL", "站点地址格式非法")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", NewValidationError("ZBLOG_SITE_URL", "站点地址仅支持 http 或 https 协议")
	}
	if u.Host == "" {
		return "", NewValidationError("ZBLOG_SITE_URL", "站点地址缺少主机名")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", NewValidationError("ZBLOG_SITE_URL", "站点地址不能包含查询参数或锚点")
	}
	u.Scheme = scheme
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// NormalizeAdminPath 校验并规范化 ZBLOG_ADMIN_PATH（以 / 开头、无尾斜杠、不与核心路由冲突）。
func NormalizeAdminPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "/admin", nil
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = strings.TrimRight(p, "/")
	if p == "" || p == "/" {
		return "", NewValidationError("ZBLOG_ADMIN_PATH", "后台路径不能为根路径 /")
	}
	if strings.Contains(p, "//") || strings.Contains(p, "\\") || strings.Contains(p, "..") {
		return "", NewValidationError("ZBLOG_ADMIN_PATH", "后台路径包含非法字符")
	}
	segments := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for _, seg := range segments {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return "", NewValidationError("ZBLOG_ADMIN_PATH", "后台路径段不合法")
		}
		if !slugRegexp.MatchString(strings.ToLower(seg)) {
			return "", NewValidationError("ZBLOG_ADMIN_PATH", "后台路径段仅允许字母、数字与连字符")
		}
	}
	first := strings.ToLower(segments[0])
	if _, forbidden := adminForbiddenFirstSegments[first]; forbidden {
		return "", NewValidationError("ZBLOG_ADMIN_PATH", fmt.Sprintf("后台路径首段 %q 与系统保留路由冲突", first))
	}
	return strings.ToLower(p), nil
}

// ValidateVerificationToken 校验 Google/Bing 站长纯验证 Token（允许空值，非空仅限 1..128 位字母/数字/下划线/连字符）。
func ValidateVerificationToken(token string) error {
	t := strings.TrimSpace(token)
	if t == "" {
		return nil
	}
	if !verificationTokenRegexp.MatchString(t) {
		return NewValidationError("verification_token", "站长验证 Token 仅允许 1-128 位字母、数字、下划线或连字符，禁止输入 HTML 标签")
	}
	return nil
}

// ValidateIndexNowKey 校验 IndexNow 密钥（允许空值，非空要求 32-128 位字母、数字或连字符）。
func ValidateIndexNowKey(key string) error {
	k := strings.TrimSpace(key)
	if k == "" {
		return nil
	}
	if !indexNowKeyRegexp.MatchString(k) {
		return NewValidationError("ZBLOG_INDEXNOW_KEY", "IndexNow 密钥须为 32-128 位字母、数字或连字符")
	}
	return nil
}

// IsUnsafeMetadataHost 判断目标主机名或 IP 是否指向云元数据服务、链路本地或未指定地址（防 SSRF）。
func IsUnsafeMetadataHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.Trim(h, "[]")
	if h == "" {
		return true
	}
	if idx := strings.LastIndex(h, "%"); idx >= 0 {
		h = h[:idx]
	}
	switch h {
	case "metadata.google.internal", "metadata.goog", "instance-data":
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		u := addr.Unmap()
		if u.IsLinkLocalUnicast() || u.IsLinkLocalMulticast() || u.IsUnspecified() || u.IsMulticast() {
			return true
		}
	}
	return false
}

// ValidateAIBaseURL 校验可选 OpenAI 兼容端点 Base URL（允许空值，非空仅允许 http:// 或 https://）。
func ValidateAIBaseURL(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return NewValidationError("ai_base_url", "AI Base URL 格式非法")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return NewValidationError("ai_base_url", "AI Base URL 仅允许 http:// 或 https:// 协议")
	}
	if u.Host == "" {
		return NewValidationError("ai_base_url", "AI Base URL 缺少主机名")
	}
	if IsUnsafeMetadataHost(u.Hostname()) {
		return NewValidationError("ai_base_url", "AI Base URL 禁止指向链路本地或云元数据地址")
	}
	return nil
}

// ValidateCommentProvider 校验评论提供方枚举（builtin 内置评论为默认，仍兼容 none、giscus、twikoo、artalk）。
func ValidateCommentProvider(provider string) error {
	switch strings.TrimSpace(provider) {
	case "", "builtin", "none", "giscus", "twikoo", "artalk":
		return nil
	default:
		return NewValidationError("comment_provider", "仅支持 builtin、none、giscus、twikoo 或 artalk")
	}
}

// ValidateAuthorGitHub 校验博主 GitHub 地址（允许空值，非空仅允许 http:// 或 https:// 完整 URL）。
func ValidateAuthorGitHub(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	if strings.ContainsAny(v, "\r\n\t \"'<>\\") {
		return NewValidationError(SettingAuthorGitHub, "GitHub 链接包含非法字符")
	}
	u, err := url.Parse(v)
	if err != nil {
		return NewValidationError(SettingAuthorGitHub, "GitHub 链接格式非法")
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return NewValidationError(SettingAuthorGitHub, "GitHub 链接仅允许 http:// 或 https:// 协议")
	}
	return nil
}

// ValidateAuthorQQ 校验博主 QQ 号（允许空值，非空须为 5–15 位纯数字）。
func ValidateAuthorQQ(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	if !authorQQRegexp.MatchString(v) {
		return NewValidationError(SettingAuthorQQ, "QQ 号须为 5–15 位纯数字")
	}
	return nil
}

// ValidateAuthorWechat 校验博主微信号（允许空值，非空须为 2–40 位字母、数字、下划线或连字符）。
func ValidateAuthorWechat(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	if !authorWechatRegexp.MatchString(v) {
		return NewValidationError(SettingAuthorWechat, "微信号仅允许 2–40 位字母、数字、下划线或连字符")
	}
	return nil
}

// ValidateCommentStatus 校验评论审核状态枚举。
func ValidateCommentStatus(s CommentStatus) error {
	if !s.IsValid() {
		return NewValidationError("status", "评论状态仅支持 approved、pending 或 spam")
	}
	return nil
}

// ValidateCommentTargetType 校验评论挂载目标类型枚举。
func ValidateCommentTargetType(t CommentTargetType) error {
	if !t.IsValid() {
		return NewValidationError("target_type", "评论目标类型仅支持 post 或 page")
	}
	return nil
}

// ValidateUserStatus 校验注册用户状态枚举。
func ValidateUserStatus(s UserStatus) error {
	if !s.IsValid() {
		return NewValidationError("status", "用户状态仅支持 active 或 disabled")
	}
	return nil
}

// ValidateUsername 校验注册用户名（3-24 位字母、数字、下划线或连字符，首尾必须为字母或数字，拦截系统保留字）。
func ValidateUsername(username string) error {
	if username == "" {
		return NewValidationError("username", "用户名不能为空")
	}
	if len(username) < 3 || len(username) > 24 {
		return NewValidationError("username", "用户名长度须为 3–24 个字符")
	}
	if !usernameRegexp.MatchString(username) {
		return NewValidationError("username", "用户名仅允许字母、数字、下划线或连字符，且首尾须为字母或数字")
	}
	if _, reserved := reservedUsernames[strings.ToLower(username)]; reserved {
		return NewValidationError("username", "该用户名为系统保留字，不可使用")
	}
	return nil
}

// ValidateAuthorUsername 校验博主前台账号用户名（3-32 位不含空白、控制字符或 @ 的字符，放行 admin/root 等管理员用户名）。
func ValidateAuthorUsername(username string) error {
	if username == "" {
		return NewValidationError("username", "用户名不能为空")
	}
	n := utf8.RuneCountInString(username)
	if n < 3 || n > 32 {
		return NewValidationError("username", "用户名长度须为 3–32 个字符")
	}
	if strings.ContainsAny(username, " \t\r\n@") {
		return NewValidationError("username", "用户名不能包含空白字符或 @")
	}
	for _, r := range username {
		if unicode.IsControl(r) {
			return NewValidationError("username", "用户名包含非法控制字符")
		}
	}
	return nil
}

// MaxEmailVerificationAttempts 限制单枚邮箱注册验证码的最大允许试错次数。
const MaxEmailVerificationAttempts = 5

// TruncateUTF8 按 UTF-8 字符边界安全截断字符串，保证结果字节长度不超过 maxBytes 且不劈断多字节字符。
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := 0
	for i, r := range s {
		w := utf8.RuneLen(r)
		if w < 0 {
			w = 1
		}
		if i+w > maxBytes {
			break
		}
		cut = i + w
	}
	return s[:cut]
}

// ValidateUserEmail 校验用户邮箱（必填、长度 <= 120 字节且格式合法）。
func ValidateUserEmail(raw string) error {
	email := strings.TrimSpace(raw)
	if email == "" {
		return NewValidationError("email", "邮箱不能为空")
	}
	if len(email) > 120 {
		return NewValidationError("email", "邮箱长度不能超过 120 个字符")
	}
	if strings.ContainsAny(email, " \t\r\n") {
		return NewValidationError("email", "邮箱格式不合法")
	}
	for _, r := range email {
		if unicode.IsControl(r) {
			return NewValidationError("email", "邮箱格式不合法")
		}
	}
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email {
		return NewValidationError("email", "邮箱格式不合法")
	}
	at := strings.LastIndexByte(email, '@')
	if at <= 0 {
		return NewValidationError("email", "邮箱格式不合法")
	}
	host := email[at+1:]
	if host == "" || !strings.Contains(host, ".") || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return NewValidationError("email", "邮箱格式不合法")
	}
	return nil
}

// ValidateUserPassword 校验用户密码长度（8–128 字节且不含 NUL 控制字符）。
func ValidateUserPassword(password string) error {
	if len(password) < 8 {
		return NewValidationError("password", "密码长度不能少于 8 个字符")
	}
	if len(password) > 128 {
		return NewValidationError("password", "密码长度不能超过 128 字节")
	}
	if strings.ContainsRune(password, 0) {
		return NewValidationError("password", "密码包含非法控制字符")
	}
	return nil
}

// ValidateUserNickname 校验用户展示昵称（1–32 个字符，不含换行或制表符）。
func ValidateUserNickname(raw string) error {
	nickname := strings.TrimSpace(raw)
	if nickname == "" {
		return NewValidationError("nickname", "昵称不能为空")
	}
	if strings.ContainsAny(nickname, "\r\n\t") {
		return NewValidationError("nickname", "昵称不能包含换行或制表符")
	}
	for _, r := range nickname {
		if unicode.IsControl(r) {
			return NewValidationError("nickname", "昵称包含非法控制字符")
		}
	}
	if utf8.RuneCountInString(nickname) > 32 {
		return NewValidationError("nickname", "昵称长度不能超过 32 个字符")
	}
	return nil
}

// ValidateUserBio 校验用户个人简介（允许空值，非空不超过 200 个字符）。
func ValidateUserBio(raw string) error {
	bio := strings.TrimSpace(raw)
	if bio == "" {
		return nil
	}
	for _, r := range bio {
		if r == '\n' || r == '\r' {
			continue
		}
		if unicode.IsControl(r) {
			return NewValidationError("bio", "个人简介包含非法控制字符")
		}
	}
	if utf8.RuneCountInString(bio) > 200 {
		return NewValidationError("bio", "个人简介不能超过 200 个字符")
	}
	return nil
}

// ValidateHTTPURL 校验可选的 http(s) 绝对 URL（允许空值，非空仅允许 http:// 或 https:// 且长度不超过 256 字符）。
func ValidateHTTPURL(field, raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	if len(v) > 256 || strings.ContainsAny(v, "\r\n\t \"'<>\\") {
		return NewValidationError(field, "网址格式不合法或长度超出限制")
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return NewValidationError(field, "网址包含非法控制字符")
		}
	}
	u, err := url.Parse(v)
	if err != nil {
		return NewValidationError(field, "网址格式非法")
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return NewValidationError(field, "网址仅允许 http:// 或 https:// 协议")
	}
	return nil
}

// ValidateNotifyChannelType 校验通知渠道类型枚举。
func ValidateNotifyChannelType(t NotifyChannelType) error {
	if !t.IsValid() {
		return NewValidationError("type", "通知渠道类型仅支持 telegram、wecom 或 smtp")
	}
	return nil
}

// ValidateNotifyEvents 校验通知渠道订阅事件列表（每个元素须在允许白名单内，禁止重复或非法值）。
func ValidateNotifyEvents(events []NotifyEventType) error {
	if len(events) > 10 {
		return NewValidationError("events", "订阅事件数量超出上限")
	}
	seen := make(map[NotifyEventType]struct{}, len(events))
	for _, ev := range events {
		if !ev.IsValid() {
			return NewValidationError("events", fmt.Sprintf("不支持的通知事件类型 %q", ev))
		}
		if _, dup := seen[ev]; dup {
			return NewValidationError("events", fmt.Sprintf("重复的通知事件类型 %q", ev))
		}
		seen[ev] = struct{}{}
	}
	return nil
}

// ValidateHexColor 校验主题主色（允许空值，非空须严格匹配 6 位十六进制 #RRGGBB）。
func ValidateHexColor(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	if !hexColorRegexp.MatchString(v) {
		return NewValidationError(SettingThemeColor, "主题主色格式须为 6 位十六进制颜色，例如 #409eff")
	}
	return nil
}

// NormalizeHexColor 规范化 6 位十六进制颜色为小写 #rrggbb；非法或空值时安全回退到 fallback（若亦非法则兜底 #409eff）。
func NormalizeHexColor(raw, fallback string) string {
	v := strings.TrimSpace(raw)
	if hexColorRegexp.MatchString(v) {
		return strings.ToLower(v)
	}
	fb := strings.TrimSpace(fallback)
	if hexColorRegexp.MatchString(fb) {
		return strings.ToLower(fb)
	}
	return "#409eff"
}

// ValidateNavMaxVisible 校验桌面端顶部导航最大直接展示数（允许空值，非空须为 2–12 的整数）。
func ValidateNavMaxVisible(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 2 || n > 12 {
		return NewValidationError(SettingNavMaxVisible, "桌面端顶部导航最大显示数量须为 2–12 之间的整数")
	}
	return nil
}

// ValidateLoadingAnimation 校验页面加载动画样式白名单（允许空值、none、concise、lollipop、taiji 或 device）。
func ValidateLoadingAnimation(raw string) error {
	switch strings.TrimSpace(raw) {
	case "", "none", "concise", "lollipop", "taiji", "device":
		return nil
	default:
		return NewValidationError(SettingLoadingAnimation, "页面加载动画样式仅支持 none、concise、lollipop、taiji 或 device")
	}
}

type rgbColor struct {
	r, g, b uint8
}

// DeriveThemePalette 基于标准 WCAG 2.1 相对亮度与对比度公式，从任意主色派生亮/暗双色完整色板。
// 派生结果严格保证：
//   - BrandText 对亮色白卡 #ffffff、浅灰底 #f4f5f7 及 BrandSoft 叠白底均满足 >= 4.6:1；
//   - BrandSolid / DarkBrandSolid 对纯白按钮前景 #ffffff 均满足 >= 4.6:1；
//   - DarkBrandText 对暗色卡片 #2b2c2f、次级暗底 #35373b 及 DarkBrandSoft 叠暗卡均满足 >= 4.6:1；
//   - DarkBrand 对暗色卡片 #2b2c2f 满足 >= 3.2:1，保障暗色下装饰图标/边框清晰可见。
func DeriveThemePalette(hex string) ThemePalette {
	brandHex := NormalizeHexColor(hex, "#409eff")
	base := parseRGBHex(brandHex)
	h, s, l := rgbToHSL(base)

	white := rgbColor{255, 255, 255}
	lightPage := rgbColor{244, 245, 247} // #f4f5f7
	darkCard := rgbColor{43, 44, 47}     // #2b2c2f
	darkSubtle := rgbColor{53, 55, 59}   // #35373b

	const targetTextContrast = 4.65
	const targetDarkDecorContrast = 3.25

	// 1. 亮色 hover 装饰色：正常色相略压深，极暗色则略提亮以保证可见反馈。
	hoverL := clampFloat(l-0.08, 0.06, 0.92)
	if l < 0.16 {
		hoverL = clampFloat(l+0.10, 0.06, 0.92)
	}
	brandHover := hslToRGB(h, s, hoverL)

	// 2. 亮色柔底（10% 透明度）及其叠在白卡上的实际混合背景色。
	brandSoft := fmt.Sprintf("rgba(%d, %d, %d, 0.10)", base.r, base.g, base.b)
	lightSoftBlend := blendOver(base, white, 0.10)

	// 3. 亮色文本色：在不低于目标对比度的前提下尽量保留原色明度，避免过暗。
	lightTextBGs := []rgbColor{white, lightPage, lightSoftBlend}
	brandText := darkenToMeetContrast(base, h, s, l, lightTextBGs, targetTextContrast)

	// 4. 亮色实心按钮底色（白字前景 #ffffff >= 4.6:1）。
	brandSolid := darkenToMeetContrast(base, h, s, l, []rgbColor{white}, targetTextContrast)

	// 5. 暗色装饰色：保留原色，若在暗色卡片上过暗（如极暗黑 #111827）则自动提亮至清晰可见。
	darkBrand := lightenToMeetContrast(base, h, s, l, []rgbColor{darkCard}, targetDarkDecorContrast)

	// 6. 暗色柔底（16% 透明度）及其叠在暗卡上的实际混合背景色。
	darkBrandSoft := fmt.Sprintf("rgba(%d, %d, %d, 0.16)", darkBrand.r, darkBrand.g, darkBrand.b)
	darkSoftBlend := blendOver(darkBrand, darkCard, 0.16)

	// 7. 暗色文本色：在暗卡、次级暗底及暗柔底上均 >= 4.6:1。
	darkTextBGs := []rgbColor{darkCard, darkSubtle, darkSoftBlend}
	darkBrandText := lightenToMeetContrast(base, h, s, l, darkTextBGs, targetTextContrast)

	// 8. 暗色实心按钮底色（白字前景 #ffffff >= 4.6:1，同时避免极暗主色融入暗色卡片）。
	darkBrandSolid := brandSolid
	if l < 0.22 {
		cand := hslToRGB(h, s, 0.30)
		if wcagContrastRatio(cand, white) >= targetTextContrast {
			darkBrandSolid = cand
		} else {
			darkBrandSolid = darkenToMeetContrast(cand, h, s, 0.30, []rgbColor{white}, targetTextContrast)
		}
	}

	return ThemePalette{
		Brand:          formatRGBHex(base),
		BrandHover:     formatRGBHex(brandHover),
		BrandText:      formatRGBHex(brandText),
		BrandSolid:     formatRGBHex(brandSolid),
		BrandSoft:      brandSoft,
		DarkBrand:      formatRGBHex(darkBrand),
		DarkBrandText:  formatRGBHex(darkBrandText),
		DarkBrandSolid: formatRGBHex(darkBrandSolid),
		DarkBrandSoft:  darkBrandSoft,
	}
}

func parseRGBHex(hex string) rgbColor {
	v, err := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 32)
	if err != nil {
		return rgbColor{0x40, 0x9e, 0xff}
	}
	return rgbColor{
		r: uint8((v >> 16) & 0xff),
		g: uint8((v >> 8) & 0xff),
		b: uint8(v & 0xff),
	}
}

func formatRGBHex(c rgbColor) string {
	return fmt.Sprintf("#%02x%02x%02x", c.r, c.g, c.b)
}

func srgbChannelLinear(c uint8) float64 {
	v := float64(c) / 255.0
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

func relativeLuminance(c rgbColor) float64 {
	return 0.2126*srgbChannelLinear(c.r) + 0.7152*srgbChannelLinear(c.g) + 0.0722*srgbChannelLinear(c.b)
}

func wcagContrastRatio(a, b rgbColor) float64 {
	la := relativeLuminance(a)
	lb := relativeLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func meetsAllContrasts(c rgbColor, bgs []rgbColor, target float64) bool {
	for _, bg := range bgs {
		if wcagContrastRatio(c, bg) < target {
			return false
		}
	}
	return true
}

func blendOver(fg, bg rgbColor, alpha float64) rgbColor {
	mix := func(f, b uint8) uint8 {
		v := float64(f)*alpha + float64(b)*(1.0-alpha)
		return uint8(math.Round(clampFloat(v, 0, 255)))
	}
	return rgbColor{
		r: mix(fg.r, bg.r),
		g: mix(fg.g, bg.g),
		b: mix(fg.b, bg.b),
	}
}

func darkenToMeetContrast(base rgbColor, h, s, startL float64, bgs []rgbColor, target float64) rgbColor {
	if meetsAllContrasts(base, bgs, target) {
		return base
	}
	lo, hi := 0.0, startL
	best := hslToRGB(h, s, 0.0)
	for i := 0; i < 24; i++ {
		mid := (lo + hi) / 2.0
		cand := hslToRGB(h, s, mid)
		if meetsAllContrasts(cand, bgs, target) {
			best = cand
			lo = mid
		} else {
			hi = mid
		}
	}
	if !meetsAllContrasts(best, bgs, target) {
		return rgbColor{0, 0, 0}
	}
	return best
}

func lightenToMeetContrast(base rgbColor, h, s, startL float64, bgs []rgbColor, target float64) rgbColor {
	if meetsAllContrasts(base, bgs, target) {
		return base
	}
	lo, hi := startL, 1.0
	best := hslToRGB(h, s, 1.0)
	for i := 0; i < 24; i++ {
		mid := (lo + hi) / 2.0
		cand := hslToRGB(h, s, mid)
		if meetsAllContrasts(cand, bgs, target) {
			best = cand
			hi = mid
		} else {
			lo = mid
		}
	}
	if !meetsAllContrasts(best, bgs, target) {
		return rgbColor{255, 255, 255}
	}
	return best
}

func rgbToHSL(c rgbColor) (h, s, l float64) {
	rf := float64(c.r) / 255.0
	gf := float64(c.g) / 255.0
	bf := float64(c.b) / 255.0
	maxC := math.Max(rf, math.Max(gf, bf))
	minC := math.Min(rf, math.Min(gf, bf))
	l = (maxC + minC) / 2.0
	d := maxC - minC
	if d == 0 {
		return 0, 0, l
	}
	if l > 0.5 {
		s = d / (2.0 - maxC - minC)
	} else {
		s = d / (maxC + minC)
	}
	switch maxC {
	case rf:
		h = (gf - bf) / d
		if gf < bf {
			h += 6.0
		}
	case gf:
		h = (bf-rf)/d + 2.0
	case bf:
		h = (rf-gf)/d + 4.0
	}
	h *= 60.0
	return h, s, l
}

func hslToRGB(h, s, l float64) rgbColor {
	h = math.Mod(h, 360.0)
	if h < 0 {
		h += 360.0
	}
	s = clampFloat(s, 0, 1)
	l = clampFloat(l, 0, 1)
	if s == 0 {
		v := uint8(math.Round(l * 255.0))
		return rgbColor{v, v, v}
	}
	var q float64
	if l < 0.5 {
		q = l * (1.0 + s)
	} else {
		q = l + s - l*s
	}
	p := 2.0*l - q
	hk := h / 360.0
	hue2rgb := func(t float64) uint8 {
		if t < 0 {
			t += 1.0
		}
		if t > 1 {
			t -= 1.0
		}
		var out float64
		switch {
		case t < 1.0/6.0:
			out = p + (q-p)*6.0*t
		case t < 1.0/2.0:
			out = q
		case t < 2.0/3.0:
			out = p + (q-p)*(2.0/3.0-t)*6.0
		default:
			out = p
		}
		return uint8(math.Round(clampFloat(out*255.0, 0, 255)))
	}
	return rgbColor{
		r: hue2rgb(hk + 1.0/3.0),
		g: hue2rgb(hk),
		b: hue2rgb(hk - 1.0/3.0),
	}
}

func clampFloat(v, minV, maxV float64) float64 {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

// ValidateFoundedAt 校验可选建站日期（允许空值，非空须为合法 YYYY-MM-DD 公历日期）。
func ValidateFoundedAt(s string) error {
	v := strings.TrimSpace(s)
	if v == "" {
		return nil
	}
	if !foundedAtRegexp.MatchString(v) {
		return NewValidationError("site_founded_at", "建站日期格式须为 YYYY-MM-DD")
	}
	if _, err := time.Parse("2006-01-02", v); err != nil {
		return NewValidationError("site_founded_at", "建站日期不是合法的公历日期")
	}
	return nil
}

// ValidateMediaOrHTTPURL 校验图片或静态资源地址（仅允许空值、单斜杠开头的站内相对路径或 http/https URL）。
func ValidateMediaOrHTTPURL(field, raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	if strings.ContainsAny(v, "\r\n\t \"'<>\\") {
		return NewValidationError(field, "资源地址包含非法字符")
	}
	if strings.HasPrefix(v, "/") {
		if strings.HasPrefix(v, "//") {
			return NewValidationError(field, "禁止使用协议相对地址 //")
		}
		return nil
	}
	u, err := url.Parse(v)
	if err != nil {
		return NewValidationError(field, "资源地址格式非法")
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return NewValidationError(field, "资源地址仅允许站内相对路径（以 / 开头）或 http://、https:// 链接")
	}
	return nil
}

// ValidateUserNotificationType 校验用户站内消息类型枚举是否合法。
func ValidateUserNotificationType(t UserNotificationType) error {
	if !t.IsValid() {
		return NewValidationError("type", "站内消息类型不合法")
	}
	return nil
}

// ValidateNotificationLinkURL 校验站内消息附带跳转链接的安全性与长度上限。
func ValidateNotificationLinkURL(field, raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	if utf8.RuneCountInString(v) > 500 {
		return NewValidationError(field, "跳转链接长度不能超过 500 个字符")
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return NewValidationError(field, "跳转链接不能包含控制字符")
		}
	}
	return ValidateMediaOrHTTPURL(field, v)
}

const (
	maxNavTopItems   = 20
	maxNavChildItems = 20
	maxNavLabelRunes = 32
	maxNavJSONBytes  = 256 * 1024
)

// ValidateNavURL 校验顶部导航条目链接（仅允许 / 开头非 // 的站内路径、http://、https:// 或单独 # 占位）。
func ValidateNavURL(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return NewValidationError("nav_items.url", "导航链接不能为空")
	}
	if strings.ContainsAny(v, "\r\n\t \"'<>\\") {
		return NewValidationError("nav_items.url", "导航链接包含非法字符")
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return NewValidationError("nav_items.url", "导航链接包含非法控制字符")
		}
	}
	if v == "#" {
		return nil
	}
	if strings.HasPrefix(v, "/") {
		if strings.HasPrefix(v, "//") {
			return NewValidationError("nav_items.url", "导航链接禁止使用协议相对地址 //")
		}
		return nil
	}
	u, err := url.Parse(v)
	if err != nil {
		return NewValidationError("nav_items.url", "导航链接格式非法")
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return NewValidationError("nav_items.url", "导航链接仅允许以 / 开头的站内路径、http://、https:// 或 #")
	}
	return nil
}

// ValidateNavItems 校验自定义顶部导航结构（允许空切片表示使用默认导航；最多两级，每级上限 20 项）。
func ValidateNavItems(items []NavItem) error {
	if len(items) == 0 {
		return nil
	}
	if len(items) > maxNavTopItems {
		return NewValidationError(SettingNavItemsJSON, fmt.Sprintf("一级导航最多配置 %d 项", maxNavTopItems))
	}
	for i, item := range items {
		if err := validateNavItemNode(item, fmt.Sprintf("第 %d 项", i+1), false); err != nil {
			return err
		}
		if len(item.Children) > maxNavChildItems {
			return NewValidationError(SettingNavItemsJSON, fmt.Sprintf("第 %d 项的子菜单最多配置 %d 项", i+1, maxNavChildItems))
		}
		for j, child := range item.Children {
			if err := validateNavItemNode(child, fmt.Sprintf("第 %d 项第 %d 个子菜单", i+1, j+1), true); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateNavItemNode(item NavItem, pos string, isChild bool) error {
	if isChild && len(item.Children) > 0 {
		return NewValidationError(SettingNavItemsJSON, fmt.Sprintf("%s不支持三级嵌套菜单", pos))
	}
	label := strings.TrimSpace(item.Label)
	n := utf8.RuneCountInString(label)
	if n < 1 || n > maxNavLabelRunes {
		return NewValidationError(SettingNavItemsJSON, fmt.Sprintf("%s名称长度须为 1-%d 个字符", pos, maxNavLabelRunes))
	}
	if err := ValidateNavURL(item.URL); err != nil {
		return NewValidationError(SettingNavItemsJSON, fmt.Sprintf("%s链接不合法：%s", pos, strings.TrimPrefix(err.Error(), "nav_items.url: ")))
	}
	icon := strings.TrimSpace(item.Icon)
	if !navIconRegexp.MatchString(icon) {
		return NewValidationError(SettingNavItemsJSON, fmt.Sprintf("%s图标 ID 仅允许小写字母、数字与连字符且不超过 40 位", pos))
	}
	return nil
}

// ValidateNavItemsJSON 校验 settings.nav_items_json 字符串（允许空串或合法 JSON 数组）。
func ValidateNavItemsJSON(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if len(s) > maxNavJSONBytes {
		return NewValidationError(SettingNavItemsJSON, "导航配置 JSON 体积超过上限")
	}
	if !strings.HasPrefix(s, "[") {
		return NewValidationError(SettingNavItemsJSON, "导航配置须为 JSON 数组")
	}
	var items []NavItem
	if err := json.Unmarshal([]byte(s), &items); err != nil {
		return NewValidationError(SettingNavItemsJSON, "导航配置 JSON 解析失败")
	}
	return ValidateNavItems(items)
}

func parseNavItemsSafe(raw string) []NavItem {
	s := strings.TrimSpace(raw)
	if s == "" || !strings.HasPrefix(s, "[") || len(s) > maxNavJSONBytes {
		return []NavItem{}
	}
	var items []NavItem
	if err := json.Unmarshal([]byte(s), &items); err != nil {
		return []NavItem{}
	}
	if err := ValidateNavItems(items); err != nil || len(items) == 0 {
		return []NavItem{}
	}
	out := make([]NavItem, len(items))
	for i, item := range items {
		clean := NavItem{
			ID:      strings.TrimSpace(item.ID),
			Label:   strings.TrimSpace(item.Label),
			URL:     strings.TrimSpace(item.URL),
			Icon:    strings.TrimSpace(item.Icon),
			OpenNew: item.OpenNew,
		}
		if len(item.Children) > 0 {
			clean.Children = make([]NavItem, len(item.Children))
			for j, c := range item.Children {
				clean.Children[j] = NavItem{
					ID:      strings.TrimSpace(c.ID),
					Label:   strings.TrimSpace(c.Label),
					URL:     strings.TrimSpace(c.URL),
					Icon:    strings.TrimSpace(c.Icon),
					OpenNew: c.OpenNew,
				}
			}
		}
		out[i] = clean
	}
	return out
}

// EffectiveSummary 计算文章最终生效摘要：优先使用自定义 summary，否则从正文 HTML 去标签后按 UTF-8 rune 截断。
func EffectiveSummary(customSummary, contentHTML string, maxRunes int) string {
	if s := strings.TrimSpace(customSummary); s != "" {
		return s
	}
	if maxRunes <= 0 {
		maxRunes = 140
	}
	// 先剥离代码块头部语言标签与复制按钮，再移除 <pre> 代码块内容，避免代码或 UI 文案污染摘要。
	cleaned := codeHeaderRegexp.ReplaceAllString(contentHTML, " ")
	cleaned = preBlockRegexp.ReplaceAllString(cleaned, " ")
	cleaned = htmlTagRegexp.ReplaceAllString(cleaned, " ")
	cleaned = html.UnescapeString(cleaned)
	cleaned = collapseWhitespace(cleaned)
	return TruncateRunesSmart(cleaned, maxRunes)
}

// TruncateRunesSmart 按 UTF-8 rune 上限截断文本，尽量在末尾标点处收尾。
func TruncateRunesSmart(text string, maxRunes int) string {
	text = strings.TrimSpace(text)
	if maxRunes <= 0 || text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	cut := runes[:maxRunes]
	// 在后 30% 区间内尝试回退到自然句读标点，避免半截句子。
	minIdx := int(float64(maxRunes) * 0.7)
	for i := len(cut) - 1; i >= minIdx; i-- {
		if isSentencePunct(cut[i]) {
			return strings.TrimSpace(string(cut[:i+1]))
		}
	}
	return strings.TrimSpace(string(cut)) + "..."
}

// MaskSecret 对敏感密钥做不可逆掩码展示（长度 <= 8 仅返回 "****"，更长时返回末 4 位掩码）。
func MaskSecret(secret string) string {
	s := strings.TrimSpace(secret)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= 8 {
		return "****"
	}
	return "****" + string(runes[len(runes)-4:])
}

func firstPathSegment(path string) string {
	trimmed := strings.Trim(strings.TrimSpace(path), "/")
	if trimmed == "" {
		return ""
	}
	if idx := strings.IndexByte(trimmed, '/'); idx >= 0 {
		return trimmed[:idx]
	}
	return trimmed
}

func collapseWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inSpace && b.Len() > 0 {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		b.WriteRune(r)
		inSpace = false
	}
	return strings.TrimSpace(b.String())
}

func isSentencePunct(r rune) bool {
	switch r {
	case '。', '！', '？', '；', '.', '!', '?', ';':
		return true
	default:
		return false
	}
}

// DecodeMailDisplayName 将可能被 RFC 2047 编码或因双引号包裹而未解码的邮件发件人名称还原为明文。
func DecodeMailDisplayName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !strings.Contains(s, "=?") || !strings.Contains(s, "?=") {
		return s
	}
	dec := new(mime.WordDecoder)
	for range 2 {
		if !strings.Contains(s, "=?") || !strings.Contains(s, "?=") {
			break
		}
		decoded, err := dec.DecodeHeader(s)
		if err != nil {
			break
		}
		trimmed := strings.TrimSpace(decoded)
		if trimmed == s {
			break
		}
		s = trimmed
	}
	return strings.TrimSpace(s)
}

var forbiddenRealIPHeaders = map[string]struct{}{
	"host":           {},
	"cookie":         {},
	"authorization":  {},
	"content-type":   {},
	"content-length": {},
	"user-agent":     {},
	"referer":        {},
	"origin":         {},
}

func unwrapIPv6Brackets(s string) string {
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") && len(s) >= 2 {
		return s[1 : len(s)-1]
	}
	return s
}

// ValidateDockerListenHost 校验 Docker 宿主机监听地址（留空回退默认 127.0.0.1，仅允许合法 IPv4/IPv6 地址，不含端口或域名）。
func ValidateDockerListenHost(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	s = unwrapIPv6Brackets(s)
	addr, err := netip.ParseAddr(s)
	if err != nil || !addr.IsValid() || addr.Zone() != "" {
		return NewValidationError(SettingDockerListenHost, "Docker 监听地址须为合法的 IPv4 或 IPv6 地址（如 127.0.0.1、0.0.0.0）")
	}
	return nil
}

// NormalizeDockerListenHost 规范化 Docker 监听地址，留空或非法时回退默认 127.0.0.1。
func NormalizeDockerListenHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || ValidateDockerListenHost(s) != nil {
		return DefaultDockerListenHost
	}
	addr, err := netip.ParseAddr(unwrapIPv6Brackets(s))
	if err != nil || !addr.IsValid() {
		return DefaultDockerListenHost
	}
	return addr.Unmap().String()
}

// FilterSpecificPrefixes 过滤掉 0.0.0.0/0 与 ::/0 等全网段通配规则，仅保留具体反代 IP/CIDR。
// 用于扫描 X-Forwarded-For 等多跳请求头，避免通配白名单导致遍历穿透到客户端最左伪造值。
func FilterSpecificPrefixes(prefixes []netip.Prefix) []netip.Prefix {
	if len(prefixes) == 0 {
		return nil
	}
	out := make([]netip.Prefix, 0, len(prefixes))
	for _, p := range prefixes {
		if p.IsValid() && p.Bits() > 0 {
			out = append(out, p)
		}
	}
	return out
}

// ValidateRealIPHeader 校验用户真实 IP 请求头名称（留空回退默认 X-Forwarded-For）。
func ValidateRealIPHeader(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if !realIPHeaderRegexp.MatchString(s) {
		return NewValidationError(SettingRealIPHeader, "真实 IP 请求头名称须以字母开头，仅允许字母、数字与连字符（1–64 位）")
	}
	if _, forbidden := forbiddenRealIPHeaders[strings.ToLower(s)]; forbidden {
		return NewValidationError(SettingRealIPHeader, "不允许使用通用协议或鉴权请求头作为真实 IP 来源")
	}
	return nil
}

// NormalizeRealIPHeader 规范化真实 IP 请求头名称（保留原始大小写），留空或非法时回退默认 X-Forwarded-For。
func NormalizeRealIPHeader(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || ValidateRealIPHeader(s) != nil {
		return DefaultRealIPHeader
	}
	return s
}

const (
	// MaxCustomHeadHTMLBytes 限制自定义 <head> 扩展代码最大字节数（16 KB），防超大静态页与配置滥用。
	MaxCustomHeadHTMLBytes = 16 * 1024
	// MaxRobotsTxtBytes 限制自定义 robots.txt 最大字节数（16 KB）。
	MaxRobotsTxtBytes = 16 * 1024
	// MaxTrustedProxyEntries 限制信任反代 CIDR 白名单最大条目数。
	MaxTrustedProxyEntries = 128
	// MaxTrustedProxiesBytes 限制信任反代 CIDR 原始配置字符串最大字节数（4 KB）。
	MaxTrustedProxiesBytes = 4096
)

// ParseTrustedProxies 解析逗号、分号或换行分隔的信任反代 IP/CIDR 列表并执行去重与网络掩码规范化。
func ParseTrustedProxies(raw string) ([]netip.Prefix, error) {
	if strings.ContainsRune(raw, '\x00') {
		return nil, NewValidationError(SettingTrustedProxies, "信任反代 CIDR 禁止包含 NUL 空字节")
	}
	if len(raw) > MaxTrustedProxiesBytes {
		return nil, NewValidationError(SettingTrustedProxies, fmt.Sprintf("信任反代 CIDR 配置体积不得超过 %d 字节", MaxTrustedProxiesBytes))
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}

	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})

	out := make([]netip.Prefix, 0, len(parts))
	seen := make(map[netip.Prefix]struct{}, len(parts))
	entryCount := 0
	for _, part := range parts {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		entryCount++
		if entryCount > MaxTrustedProxyEntries {
			return nil, NewValidationError(SettingTrustedProxies, fmt.Sprintf("信任反代 CIDR 条目数量不能超过 %d 条", MaxTrustedProxyEntries))
		}

		var prefix netip.Prefix
		if strings.Contains(item, "/") {
			if strings.Contains(item, "%") {
				return nil, NewValidationError(SettingTrustedProxies, fmt.Sprintf("非法 CIDR %q: 不支持带网卡区域标识的地址", item))
			}
			parsed, err := netip.ParsePrefix(item)
			if err != nil || !parsed.IsValid() || parsed.Addr().Zone() != "" {
				return nil, NewValidationError(SettingTrustedProxies, fmt.Sprintf("非法 CIDR %q", item))
			}
			prefix = parsed.Masked()
		} else {
			if strings.Contains(item, "%") {
				return nil, NewValidationError(SettingTrustedProxies, fmt.Sprintf("非法 IP %q: 不支持带网卡区域标识的地址", item))
			}
			addr, err := netip.ParseAddr(unwrapIPv6Brackets(item))
			if err != nil || !addr.IsValid() || addr.Zone() != "" {
				return nil, NewValidationError(SettingTrustedProxies, fmt.Sprintf("非法 IP %q", item))
			}
			addr = addr.Unmap()
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}

		if _, dup := seen[prefix]; dup {
			continue
		}
		seen[prefix] = struct{}{}
		out = append(out, prefix)
	}
	return out, nil
}

// ValidateTrustedProxies 校验信任反代 CIDR 列表格式（允许留空以回退环境变量/系统默认）。
func ValidateTrustedProxies(raw string) error {
	_, err := ParseTrustedProxies(raw)
	return err
}

// FormatTrustedProxies 将解析后的信任反代前缀切片格式化为标准逗号分隔字符串。
func FormatTrustedProxies(prefixes []netip.Prefix) string {
	if len(prefixes) == 0 {
		return ""
	}
	parts := make([]string, len(prefixes))
	for i, p := range prefixes {
		parts[i] = p.String()
	}
	return strings.Join(parts, ", ")
}

// NormalizeTrustedProxies 规范化信任反代 CIDR 字符串；留空或非法时返回空串。
func NormalizeTrustedProxies(raw string) string {
	prefixes, err := ParseTrustedProxies(raw)
	if err != nil || len(prefixes) == 0 {
		return ""
	}
	return FormatTrustedProxies(prefixes)
}

// IsIPInPrefixes 判断目标 IP（自动解包 IPv4-mapped IPv6）是否命中给定前缀列表。
func IsIPInPrefixes(addr netip.Addr, prefixes []netip.Prefix) bool {
	if !addr.IsValid() || len(prefixes) == 0 {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// ValidateCustomHeadHTML 校验站点自定义 <head> HTML 长度上限与非法 NUL 字节。
func ValidateCustomHeadHTML(raw string) error {
	if strings.ContainsRune(raw, '\x00') {
		return NewValidationError(SettingCustomHeadHTML, "自定义 <head> 代码禁止包含 NUL 空字节")
	}
	if len(raw) > MaxCustomHeadHTMLBytes {
		return NewValidationError(SettingCustomHeadHTML, fmt.Sprintf("自定义 <head> 代码体积不得超过 %d KB", MaxCustomHeadHTMLBytes/1024))
	}
	return nil
}

// ValidateRobotsTxt 校验自定义 robots.txt 长度上限与非法 NUL 字节。
func ValidateRobotsTxt(raw string) error {
	if strings.ContainsRune(raw, '\x00') {
		return NewValidationError(SettingRobotsTxt, "robots.txt 禁止包含 NUL 空字节")
	}
	if len(raw) > MaxRobotsTxtBytes {
		return NewValidationError(SettingRobotsTxt, fmt.Sprintf("robots.txt 体积不得超过 %d KB", MaxRobotsTxtBytes/1024))
	}
	return nil
}

const (
	// maxAuthorJobTitleRunes 限制博主职业头衔的最大字符数（按 rune 计）。
	maxAuthorJobTitleRunes = 80
	// maxAuthorKnowsAboutItems 限制博主擅长领域标签的最大数量。
	maxAuthorKnowsAboutItems = 20
	// maxAuthorKnowsAboutItemRunes 限制单个擅长领域标签的最大字符数（按 rune 计）。
	maxAuthorKnowsAboutItemRunes = 40
)

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// ValidateAuthorJobTitle 校验博主职业头衔（允许空值，非空须不超过 80 rune 且不得包含换行或控制字符）。
func ValidateAuthorJobTitle(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	if hasControlChar(v) {
		return NewValidationError(SettingAuthorJobTitle, "作者头衔不能包含换行或控制字符")
	}
	if utf8.RuneCountInString(v) > maxAuthorJobTitleRunes {
		return NewValidationError(SettingAuthorJobTitle, fmt.Sprintf("作者头衔长度不能超过 %d 个字符", maxAuthorJobTitleRunes))
	}
	return nil
}

// NormalizeKnowsAbout 清洗并去重博主擅长领域标签（去除首尾空白、过滤控制字符与空项、超长截断至 40 rune、大小写不敏感去重、最多保留 20 项）。
func NormalizeKnowsAbout(items []string) []string {
	out := make([]string, 0, min(len(items), maxAuthorKnowsAboutItems))
	seen := make(map[string]struct{}, min(len(items), maxAuthorKnowsAboutItems))
	for _, item := range items {
		v := strings.TrimSpace(item)
		if v == "" || hasControlChar(v) {
			continue
		}
		if utf8.RuneCountInString(v) > maxAuthorKnowsAboutItemRunes {
			v = strings.TrimSpace(string([]rune(v)[:maxAuthorKnowsAboutItemRunes]))
			if v == "" {
				continue
			}
		}
		key := strings.ToLower(v)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, v)
		if len(out) >= maxAuthorKnowsAboutItems {
			break
		}
	}
	return out
}

// ValidateAuthorSameAsJSON 校验 author_same_as JSON 数组格式与每项 HTTP(S) URL 安全性。
func ValidateAuthorSameAsJSON(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	var items []string
	if err := json.Unmarshal([]byte(v), &items); err != nil {
		return NewValidationError(SettingAuthorSameAs, "同一人关联链接（author_same_as）须为合法 JSON 字符串数组")
	}
	if len(items) > 20 {
		return NewValidationError(SettingAuthorSameAs, "同一人关联链接最多配置 20 项")
	}
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			return NewValidationError(SettingAuthorSameAs, "同一人关联链接不能为空字符串")
		}
		if err := ValidateHTTPURL(SettingAuthorSameAs, trimmed); err != nil {
			return err
		}
	}
	return nil
}

// ValidateAnalyticsRetentionDays 校验爬虫明细与小时聚合数据保留天数（允许 7-365 天，留空使用默认 30 天）。
func ValidateAnalyticsRetentionDays(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 7 || n > 365 {
		return NewValidationError(SettingAnalyticsRetentionDays, "爬虫明细日志保留天数须为 7–365 之间的整数")
	}
	return nil
}
