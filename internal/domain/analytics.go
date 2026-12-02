package domain

import "time"

// TrafficType 定义流量主体大类（真人浏览、搜索引擎蜘蛛、AI 爬虫）。
type TrafficType string

const (
	TrafficTypeHuman     TrafficType = "human"
	TrafficTypeSearchBot TrafficType = "search_bot"
	TrafficTypeAIBot     TrafficType = "ai_bot"
)

// IsValid 判断流量类型是否合法。
func (t TrafficType) IsValid() bool {
	return t == TrafficTypeHuman || t == TrafficTypeSearchBot || t == TrafficTypeAIBot
}

// BotRole 细分爬虫行为角色（搜索索引、AI 语料训练、AI 实时检索、AI 用户即时触发）。
type BotRole string

const (
	BotRoleSearch     BotRole = "search"
	BotRoleAITraining BotRole = "ai_training"
	BotRoleAISearch   BotRole = "ai_search"
	BotRoleAIUser     BotRole = "ai_user"
)

// ResourceType 区分被抓取资源的语义类别，便于追踪 GEO 资产（HTML / Markdown 镜像 / llms.txt 等）。
type ResourceType string

const (
	ResourceTypeHTML     ResourceType = "html"
	ResourceTypeMarkdown ResourceType = "markdown"
	ResourceTypeLLMs     ResourceType = "llms"
	ResourceTypeSitemap  ResourceType = "sitemap"
	ResourceTypeFeed     ResourceType = "feed"
	ResourceTypeRobots   ResourceType = "robots"
	ResourceTypeOther    ResourceType = "other"
)

// HumanVisitInput 表示前台真实访客上报的一次页面访问输入。
type HumanVisitInput struct {
	Path       string
	Referrer   string
	PostID     int64
	ClientIP   string
	UserAgent  string
	OccurredAt time.Time
}

// CrawlerHitInput 表示 HTTP 中间件观测到的一次公开页面/资源访问输入。
type CrawlerHitInput struct {
	Method     string
	Path       string
	StatusCode int
	ClientIP   string
	UserAgent  string
	DurationMs int64
	OccurredAt time.Time
}

// TrafficSummaryDelta 表示单条按日汇总增量。
type TrafficSummaryDelta struct {
	Day         string
	TrafficType TrafficType
	BotName     string
	BotRole     BotRole
	Hits        int64
	Status2xx   int64
	Status3xx   int64
	Status4xx   int64
	Status5xx   int64
}

// TrafficVisitorDelta 表示某日观测到的单个匿名访客哈希。
type TrafficVisitorDelta struct {
	Day         string
	VisitorHash string
}

// TrafficHourlyDelta 表示按小时汇总的增量。
type TrafficHourlyDelta struct {
	HourBucket  string
	TrafficType TrafficType
	Hits        int64
}

// TrafficPathDelta 表示按日路径聚合增量。
type TrafficPathDelta struct {
	Day          string
	Path         string
	TrafficType  TrafficType
	ResourceType ResourceType
	PostID       int64
	Hits         int64
	ErrorHits    int64
}

// TrafficReferrerDelta 表示按日真人来源域名增量。
type TrafficReferrerDelta struct {
	Day          string
	ReferrerHost string
	Hits         int64
}

// CrawlerEvent 表示单条近期爬虫来访明细。
type CrawlerEvent struct {
	ID           int64        `json:"id"`
	OccurredAt   time.Time    `json:"occurred_at"`
	TrafficType  TrafficType  `json:"traffic_type"`
	BotName      string       `json:"bot_name"`
	BotRole      BotRole      `json:"bot_role"`
	Method       string       `json:"method"`
	Path         string       `json:"path"`
	ResourceType ResourceType `json:"resource_type"`
	StatusCode   int          `json:"status_code"`
	IPAddr       string       `json:"ip_addr"`
	UserAgent    string       `json:"user_agent"`
	DurationMs   int64        `json:"duration_ms"`
}

// TrafficFlushBatch 封装内存聚合层向 SQLite 单事务刷盘的全部增量。
type TrafficFlushBatch struct {
	Summaries []TrafficSummaryDelta
	Visitors  []TrafficVisitorDelta
	Hourly    []TrafficHourlyDelta
	Paths     []TrafficPathDelta
	Referrers []TrafficReferrerDelta
	Events    []CrawlerEvent
}

// Empty 判断待刷盘批次是否为空。
func (b TrafficFlushBatch) Empty() bool {
	return len(b.Summaries) == 0 &&
		len(b.Visitors) == 0 &&
		len(b.Hourly) == 0 &&
		len(b.Paths) == 0 &&
		len(b.Referrers) == 0 &&
		len(b.Events) == 0
}

// TrafficRange 定义后台流量看板支持的时间范围。
type TrafficRange string

const (
	TrafficRange24H TrafficRange = "24h"
	TrafficRange7D  TrafficRange = "7d"
	TrafficRange30D TrafficRange = "30d"
	TrafficRange90D TrafficRange = "90d"
)

// NormalizeTrafficRange 规范化查询时间范围，非法时回退 7d。
func NormalizeTrafficRange(raw string) TrafficRange {
	switch TrafficRange(raw) {
	case TrafficRange24H, TrafficRange7D, TrafficRange30D, TrafficRange90D:
		return TrafficRange(raw)
	default:
		return TrafficRange7D
	}
}

// TrafficSummaryMetrics 汇总当前统计周期的核心流量指标与上期对比基数。
type TrafficSummaryMetrics struct {
	HumanPV           int64 `json:"human_pv"`
	HumanUV           int64 `json:"human_uv"`
	SearchBotHits     int64 `json:"search_bot_hits"`
	SearchBotCount    int   `json:"search_bot_count"`
	SearchBot3xxHits  int64 `json:"search_bot_3xx_hits"`
	AIBotHits         int64 `json:"ai_bot_hits"`
	AIBotCount        int   `json:"ai_bot_count"`
	AISearchHits      int64 `json:"ai_search_hits"`
	AITrainingHits    int64 `json:"ai_training_hits"`
	Bot2xxHits        int64 `json:"bot_2xx_hits"`
	Bot3xxHits        int64 `json:"bot_3xx_hits"`
	Bot4xxHits        int64 `json:"bot_4xx_hits"`
	Bot5xxHits        int64 `json:"bot_5xx_hits"`
	BotErrorHits      int64 `json:"bot_error_hits"`
	PrevHumanPV       int64 `json:"prev_human_pv"`
	PrevSearchBotHits int64 `json:"prev_search_bot_hits"`
	PrevAIBotHits     int64 `json:"prev_ai_bot_hits"`
}

// TrafficTrendPoint 表示趋势图中的单个时间桶（按小时或按天）。
type TrafficTrendPoint struct {
	Bucket    string `json:"bucket"`
	Label     string `json:"label"`
	HumanPV   int64  `json:"human_pv"`
	HumanUV   int64  `json:"human_uv"`
	SearchBot int64  `json:"search_bot"`
	AIBot     int64  `json:"ai_bot"`
}

// BotBreakdownItem 表示单个搜索引擎或 AI 爬虫的抓取分布统计。
type BotBreakdownItem struct {
	BotName   string  `json:"bot_name"`
	BotRole   BotRole `json:"bot_role"`
	Hits      int64   `json:"hits"`
	Status2xx int64   `json:"status_2xx"`
	Status3xx int64   `json:"status_3xx"`
	Status4xx int64   `json:"status_4xx"`
	Status5xx int64   `json:"status_5xx"`
	SharePct  float64 `json:"share_pct"`
}

// ResourceBreakdownItem 表示爬虫按资源类型（HTML / Markdown 镜像 / llms.txt 等）的抓取分布。
type ResourceBreakdownItem struct {
	ResourceType ResourceType `json:"resource_type"`
	SearchBot    int64        `json:"search_bot"`
	AIBot        int64        `json:"ai_bot"`
	Total        int64        `json:"total"`
	SharePct     float64      `json:"share_pct"`
}

// PathRankItem 表示受访内容排行榜条目。
type PathRankItem struct {
	Path         string       `json:"path"`
	Title        string       `json:"title"`
	PostID       int64        `json:"post_id,omitempty"`
	ResourceType ResourceType `json:"resource_type"`
	Hits         int64        `json:"hits"`
	ErrorHits    int64        `json:"error_hits"`
	SharePct     float64      `json:"share_pct"`
}

// TopPathsByCategory 按流量大类分组的热门受访内容榜。
type TopPathsByCategory struct {
	Human     []PathRankItem `json:"human"`
	SearchBot []PathRankItem `json:"search_bot"`
	AIBot     []PathRankItem `json:"ai_bot"`
}

// ReferrerRankItem 表示真人访问外部来源排行条目。
type ReferrerRankItem struct {
	Host     string  `json:"host"`
	Hits     int64   `json:"hits"`
	SharePct float64 `json:"share_pct"`
}

// ErrorPathItem 表示爬虫命中的 4xx/5xx 异常路径汇总。
type ErrorPathItem struct {
	Path         string       `json:"path"`
	ResourceType ResourceType `json:"resource_type"`
	SearchBot    int64        `json:"search_bot"`
	AIBot        int64        `json:"ai_bot"`
	ErrorHits    int64        `json:"error_hits"`
}

// TrafficOverview 表示流量分析看板主接口的完整聚合响应。
type TrafficOverview struct {
	Range         TrafficRange            `json:"range"`
	Granularity   string                  `json:"granularity"`
	Timezone      string                  `json:"timezone"`
	RetentionDays int                     `json:"retention_days"`
	Summary       TrafficSummaryMetrics   `json:"summary"`
	Trend         []TrafficTrendPoint     `json:"trend"`
	SearchBots    []BotBreakdownItem      `json:"search_bots"`
	AIBots        []BotBreakdownItem      `json:"ai_bots"`
	Resources     []ResourceBreakdownItem `json:"resources"`
	TopPaths      TopPathsByCategory      `json:"top_paths"`
	TopReferrers  []ReferrerRankItem      `json:"top_referrers"`
	ErrorPaths    []ErrorPathItem         `json:"error_paths"`
}

// TrafficTodaySummary 表示后台「数据概览」页展示的轻量今日流量摘要。
type TrafficTodaySummary struct {
	Day           string `json:"day"`
	HumanPV       int64  `json:"human_pv"`
	HumanUV       int64  `json:"human_uv"`
	SearchBotHits int64  `json:"search_bot_hits"`
	AIBotHits     int64  `json:"ai_bot_hits"`
}

// CrawlerEventFilter 定义后台分页筛选爬虫抓取明细的条件。
type CrawlerEventFilter struct {
	TrafficType string // "" | "search_bot" | "ai_bot"
	BotName     string
	StatusClass string // "" | "2xx" | "3xx" | "4xx" | "5xx"
	Query       string
	Page        int
	PageSize    int
}
