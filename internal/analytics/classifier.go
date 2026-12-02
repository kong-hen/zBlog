package analytics

import (
	"net/url"
	"path"
	"strings"

	"zblog/internal/domain"
)

// BotMatch 描述单个已识别搜索引擎蜘蛛或 AI 爬虫的分类结果。
type BotMatch struct {
	TrafficType domain.TrafficType
	BotName     string
	BotRole     domain.BotRole
}

type botRule struct {
	needle      string
	trafficType domain.TrafficType
	botName     string
	botRole     domain.BotRole
}

// botRules 按“更具体特征优先、AI 爬虫优先于通用搜索引擎”顺序排列，避免如 Applebot-Extended / Google-Extended 误归入普通蜘蛛。
var botRules = []botRule{
	// ---- AI 实时检索与用户即时触发引用（GEO 核心指标）----
	{needle: "oai-searchbot", trafficType: domain.TrafficTypeAIBot, botName: "OAI-SearchBot", botRole: domain.BotRoleAISearch},
	{needle: "chatgpt-user", trafficType: domain.TrafficTypeAIBot, botName: "ChatGPT-User", botRole: domain.BotRoleAIUser},
	{needle: "perplexity-user", trafficType: domain.TrafficTypeAIBot, botName: "Perplexity-User", botRole: domain.BotRoleAIUser},
	{needle: "perplexitybot", trafficType: domain.TrafficTypeAIBot, botName: "PerplexityBot", botRole: domain.BotRoleAISearch},
	{needle: "claude-searchbot", trafficType: domain.TrafficTypeAIBot, botName: "Claude-SearchBot", botRole: domain.BotRoleAISearch},
	{needle: "claude-user", trafficType: domain.TrafficTypeAIBot, botName: "Claude-User", botRole: domain.BotRoleAIUser},
	{needle: "mistralai-user", trafficType: domain.TrafficTypeAIBot, botName: "MistralAI-User", botRole: domain.BotRoleAIUser},
	{needle: "meta-externalfetcher", trafficType: domain.TrafficTypeAIBot, botName: "Meta-ExternalFetcher", botRole: domain.BotRoleAIUser},
	{needle: "duckassistbot", trafficType: domain.TrafficTypeAIBot, botName: "DuckAssistBot", botRole: domain.BotRoleAISearch},
	{needle: "deepseekbot", trafficType: domain.TrafficTypeAIBot, botName: "DeepSeekBot", botRole: domain.BotRoleAISearch},
	{needle: "youbot", trafficType: domain.TrafficTypeAIBot, botName: "YouBot", botRole: domain.BotRoleAISearch},
	{needle: "kimibot", trafficType: domain.TrafficTypeAIBot, botName: "KimiBot", botRole: domain.BotRoleAISearch},
	{needle: "moonshotbot", trafficType: domain.TrafficTypeAIBot, botName: "MoonshotBot", botRole: domain.BotRoleAISearch},
	{needle: "doubaobot", trafficType: domain.TrafficTypeAIBot, botName: "DoubaoBot", botRole: domain.BotRoleAISearch},
	{needle: "yuanbaobot", trafficType: domain.TrafficTypeAIBot, botName: "YuanbaoBot", botRole: domain.BotRoleAISearch},
	{needle: "tongyibot", trafficType: domain.TrafficTypeAIBot, botName: "TongyiBot", botRole: domain.BotRoleAISearch},

	// ---- AI 语料训练与离线采集 ----
	{needle: "gptbot", trafficType: domain.TrafficTypeAIBot, botName: "GPTBot", botRole: domain.BotRoleAITraining},
	{needle: "claudebot", trafficType: domain.TrafficTypeAIBot, botName: "ClaudeBot", botRole: domain.BotRoleAITraining},
	{needle: "claude-web", trafficType: domain.TrafficTypeAIBot, botName: "Claude-Web", botRole: domain.BotRoleAITraining},
	{needle: "anthropic-ai", trafficType: domain.TrafficTypeAIBot, botName: "Anthropic-AI", botRole: domain.BotRoleAITraining},
	{needle: "google-extended", trafficType: domain.TrafficTypeAIBot, botName: "Google-Extended", botRole: domain.BotRoleAITraining},
	{needle: "googleother", trafficType: domain.TrafficTypeAIBot, botName: "GoogleOther", botRole: domain.BotRoleAITraining},
	{needle: "applebot-extended", trafficType: domain.TrafficTypeAIBot, botName: "Applebot-Extended", botRole: domain.BotRoleAITraining},
	{needle: "bytespider", trafficType: domain.TrafficTypeAIBot, botName: "Bytespider", botRole: domain.BotRoleAITraining},
	{needle: "amazonbot", trafficType: domain.TrafficTypeAIBot, botName: "Amazonbot", botRole: domain.BotRoleAITraining},
	{needle: "meta-externalagent", trafficType: domain.TrafficTypeAIBot, botName: "Meta-ExternalAgent", botRole: domain.BotRoleAITraining},
	{needle: "ccbot", trafficType: domain.TrafficTypeAIBot, botName: "CCBot", botRole: domain.BotRoleAITraining},
	{needle: "cohere-ai", trafficType: domain.TrafficTypeAIBot, botName: "Cohere-AI", botRole: domain.BotRoleAITraining},
	{needle: "cohere-training-data-crawler", trafficType: domain.TrafficTypeAIBot, botName: "Cohere-AI", botRole: domain.BotRoleAITraining},
	{needle: "diffbot", trafficType: domain.TrafficTypeAIBot, botName: "Diffbot", botRole: domain.BotRoleAITraining},
	{needle: "ai2bot", trafficType: domain.TrafficTypeAIBot, botName: "AI2Bot", botRole: domain.BotRoleAITraining},
	{needle: "pangubot", trafficType: domain.TrafficTypeAIBot, botName: "PanguBot", botRole: domain.BotRoleAITraining},
	{needle: "timpibot", trafficType: domain.TrafficTypeAIBot, botName: "Timpibot", botRole: domain.BotRoleAITraining},
	{needle: "omgili", trafficType: domain.TrafficTypeAIBot, botName: "Omgili", botRole: domain.BotRoleAITraining},

	// ---- 传统搜索引擎蜘蛛 ----
	{needle: "googlebot", trafficType: domain.TrafficTypeSearchBot, botName: "Googlebot", botRole: domain.BotRoleSearch},
	{needle: "google-inspectiontool", trafficType: domain.TrafficTypeSearchBot, botName: "Googlebot", botRole: domain.BotRoleSearch},
	{needle: "adsbot-google", trafficType: domain.TrafficTypeSearchBot, botName: "Googlebot", botRole: domain.BotRoleSearch},
	{needle: "apis-google", trafficType: domain.TrafficTypeSearchBot, botName: "Googlebot", botRole: domain.BotRoleSearch},
	{needle: "mediapartners-google", trafficType: domain.TrafficTypeSearchBot, botName: "Googlebot", botRole: domain.BotRoleSearch},
	{needle: "bingbot", trafficType: domain.TrafficTypeSearchBot, botName: "Bingbot", botRole: domain.BotRoleSearch},
	{needle: "bingpreview", trafficType: domain.TrafficTypeSearchBot, botName: "Bingbot", botRole: domain.BotRoleSearch},
	{needle: "adidxbot", trafficType: domain.TrafficTypeSearchBot, botName: "Bingbot", botRole: domain.BotRoleSearch},
	{needle: "msnbot", trafficType: domain.TrafficTypeSearchBot, botName: "Bingbot", botRole: domain.BotRoleSearch},
	{needle: "baiduspider", trafficType: domain.TrafficTypeSearchBot, botName: "Baiduspider", botRole: domain.BotRoleSearch},
	{needle: "sogou web spider", trafficType: domain.TrafficTypeSearchBot, botName: "SogouSpider", botRole: domain.BotRoleSearch},
	{needle: "sogou inst spider", trafficType: domain.TrafficTypeSearchBot, botName: "SogouSpider", botRole: domain.BotRoleSearch},
	{needle: "sogou news spider", trafficType: domain.TrafficTypeSearchBot, botName: "SogouSpider", botRole: domain.BotRoleSearch},
	{needle: "sogou orion spider", trafficType: domain.TrafficTypeSearchBot, botName: "SogouSpider", botRole: domain.BotRoleSearch},
	{needle: "sogou spider", trafficType: domain.TrafficTypeSearchBot, botName: "SogouSpider", botRole: domain.BotRoleSearch},
	{needle: "360spider", trafficType: domain.TrafficTypeSearchBot, botName: "360Spider", botRole: domain.BotRoleSearch},
	{needle: "haosouspider", trafficType: domain.TrafficTypeSearchBot, botName: "360Spider", botRole: domain.BotRoleSearch},
	{needle: "yisouspider", trafficType: domain.TrafficTypeSearchBot, botName: "YisouSpider", botRole: domain.BotRoleSearch},
	{needle: "sosospider", trafficType: domain.TrafficTypeSearchBot, botName: "SosoSpider", botRole: domain.BotRoleSearch},
	{needle: "petalbot", trafficType: domain.TrafficTypeSearchBot, botName: "PetalBot", botRole: domain.BotRoleSearch},
	{needle: "applebot", trafficType: domain.TrafficTypeSearchBot, botName: "Applebot", botRole: domain.BotRoleSearch},
	{needle: "yandexbot", trafficType: domain.TrafficTypeSearchBot, botName: "YandexBot", botRole: domain.BotRoleSearch},
	{needle: "yandexmobilebot", trafficType: domain.TrafficTypeSearchBot, botName: "YandexBot", botRole: domain.BotRoleSearch},
	{needle: "yandeximages", trafficType: domain.TrafficTypeSearchBot, botName: "YandexBot", botRole: domain.BotRoleSearch},
	{needle: "duckduckbot", trafficType: domain.TrafficTypeSearchBot, botName: "DuckDuckBot", botRole: domain.BotRoleSearch},
	{needle: "yahoo! slurp", trafficType: domain.TrafficTypeSearchBot, botName: "Yahoo Slurp", botRole: domain.BotRoleSearch},
	{needle: "seznambot", trafficType: domain.TrafficTypeSearchBot, botName: "SeznamBot", botRole: domain.BotRoleSearch},
	{needle: "naverbot", trafficType: domain.TrafficTypeSearchBot, botName: "Naver Yeti", botRole: domain.BotRoleSearch},
	{needle: "yeti/", trafficType: domain.TrafficTypeSearchBot, botName: "Naver Yeti", botRole: domain.BotRoleSearch},
	{needle: "qwantbot", trafficType: domain.TrafficTypeSearchBot, botName: "QwantBot", botRole: domain.BotRoleSearch},
	{needle: "qwantify", trafficType: domain.TrafficTypeSearchBot, botName: "QwantBot", botRole: domain.BotRoleSearch},
	{needle: "mojeekbot", trafficType: domain.TrafficTypeSearchBot, botName: "MojeekBot", botRole: domain.BotRoleSearch},
}

// automatedUATokens 用于在真人访问上报中排除无头浏览器、命令行脚本、监控探针与未列名的泛爬虫。
var automatedUATokens = []string{
	"headlesschrome",
	"phantomjs",
	"playwright",
	"puppeteer",
	"selenium",
	"webdriver",
	"curl/",
	"wget/",
	"python-requests",
	"python-urllib",
	"httpx/",
	"aiohttp/",
	"go-http-client",
	"axios/",
	"node-fetch",
	"undici",
	"scrapy",
	"apache-httpclient",
	"okhttp/",
	"libwww-perl",
	"lighthouse",
	"pagespeed",
	"gtmetrix",
	"uptimerobot",
	"pingdom",
	"statuscake",
	"check_http",
	"bot/",
	"crawler",
	"spider",
}

// ClassifyBot 按 User-Agent 规则识别已知搜索引擎蜘蛛或 AI 爬虫。
func ClassifyBot(userAgent string) (BotMatch, bool) {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	if ua == "" {
		return BotMatch{}, false
	}
	for _, rule := range botRules {
		if strings.Contains(ua, rule.needle) {
			return BotMatch{
				TrafficType: rule.trafficType,
				BotName:     rule.botName,
				BotRole:     rule.botRole,
			}, true
		}
	}
	return BotMatch{}, false
}

// IsHeadlessBrowser 判断 UA 是否为无头自动化浏览器（用于在文章阅读量等接口过滤渲染型脚本）。
func IsHeadlessBrowser(userAgent string) bool {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	if ua == "" {
		return false
	}
	for _, tok := range []string{"headlesschrome", "phantomjs", "playwright", "puppeteer", "selenium", "webdriver"} {
		if strings.Contains(ua, tok) {
			return true
		}
	}
	return false
}

// IsAutomatedUserAgent 判断 UA 是否属于爬虫、无头浏览器、命令行客户端或拨测探针，用于净化真人浏览统计。
func IsAutomatedUserAgent(userAgent string) bool {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	if ua == "" {
		return true
	}
	if _, matched := ClassifyBot(ua); matched {
		return true
	}
	for _, tok := range automatedUATokens {
		if strings.Contains(ua, tok) {
			return true
		}
	}
	return false
}

// ClassifyResourceType 根据规范化路径识别资源语义类型（突出 GEO 关键文件）。
func ClassifyResourceType(cleanPath string) domain.ResourceType {
	lower := strings.ToLower(strings.TrimSpace(cleanPath))
	switch {
	case lower == "/llms.txt":
		return domain.ResourceTypeLLMs
	case lower == "/robots.txt":
		return domain.ResourceTypeRobots
	case lower == "/sitemap.xml" || (strings.HasPrefix(lower, "/sitemap-") && strings.HasSuffix(lower, ".xml")):
		return domain.ResourceTypeSitemap
	case lower == "/rss.xml" || lower == "/atom.xml":
		return domain.ResourceTypeFeed
	case strings.HasPrefix(lower, "/posts/") && strings.HasSuffix(lower, ".md"):
		return domain.ResourceTypeMarkdown
	case lower == "/" || strings.HasSuffix(lower, "/") || strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".htm"):
		return domain.ResourceTypeHTML
	default:
		return domain.ResourceTypeOther
	}
}

// ShouldIgnorePath 判断路径是否属于不应纳入流量统计的系统接口、后台或静态资源资产。
func ShouldIgnorePath(rawPath, adminPath string) bool {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return true
	}
	lower := strings.ToLower(p)
	if lower == "/healthz" ||
		lower == "/favicon.ico" ||
		lower == "/search-index.json" ||
		strings.HasPrefix(lower, "/api/") ||
		lower == "/api" ||
		strings.HasPrefix(lower, "/assets/") ||
		lower == "/assets" ||
		strings.HasPrefix(lower, "/uploads/") ||
		lower == "/uploads" {
		return true
	}
	adm := strings.ToLower(strings.TrimRight(strings.TrimSpace(adminPath), "/"))
	if adm != "" && (lower == adm || strings.HasPrefix(lower, adm+"/")) {
		return true
	}
	return false
}

// NormalizePath 清洗请求路径（去查询串/锚点、规范斜杠并截断超长路径），防止垃圾扫描污染聚合键。
func NormalizePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	if strings.ContainsAny(s, "\r\n\x00") {
		return ""
	}
	if !strings.HasPrefix(s, "/") {
		return ""
	}
	hasTrailingSlash := len(s) > 1 && strings.HasSuffix(s, "/")
	cleaned := path.Clean(s)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	if hasTrailingSlash && cleaned != "/" && !strings.HasSuffix(cleaned, "/") {
		cleaned += "/"
	}
	return truncateRunes(cleaned, 256)
}

// NormalizeReferrerHost 将外部 Referrer URL 规整为主域名；空值记为 "direct"，同站内部跳转返回空串以跳过外部来源排行。
func NormalizeReferrerHost(rawReferrer, siteHost string) string {
	raw := strings.TrimSpace(rawReferrer)
	if raw == "" {
		return "direct"
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := normalizeHost(u.Hostname())
	if host == "" {
		return ""
	}
	if siteHost != "" && host == normalizeHost(siteHost) {
		return ""
	}
	return truncateRunes(host, 128)
}

func normalizeHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimPrefix(h, "www.")
	return h
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}
