package analytics

import (
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"zblog/internal/domain"
)

const (
	defaultFlushInterval       = 20 * time.Second
	defaultHumanDedupWindow    = 30 * time.Second
	defaultMaxDedupEntries     = 50000
	defaultMaxPendingEvents    = 2000
	defaultMaxPendingPaths     = 2000
	defaultMaxPendingReferrers = 500
	overflowAggregatedPath     = "/__other__"
	overflowAggregatedReferrer = "other"
	maxEventUARunes            = 240
	maxEventIPChars            = 64
)

// TrafficStore 定义流量分析内存聚合器所需的最小持久化契约（由 domain.Store 满足）。
type TrafficStore interface {
	FlushTrafficBatch(ctx context.Context, batch domain.TrafficFlushBatch) error
}

// Options 配置真人访问与爬虫流量内存聚合收集器。
type Options struct {
	Store               TrafficStore
	SiteURL             string
	AdminPath           string
	Timezone            string
	VisitorSalt         []byte
	FlushInterval       time.Duration
	HumanDedupWindow    time.Duration
	MaxDedupEntries     int
	MaxPendingEvents    int
	MaxPendingPaths     int
	MaxPendingReferrers int
	Now                 func() time.Time
	Logger              *slog.Logger
}

type summaryKey struct {
	day         string
	trafficType domain.TrafficType
	botName     string
}

type hourlyKey struct {
	hourBucket  string
	trafficType domain.TrafficType
}

type pathKey struct {
	day         string
	path        string
	trafficType domain.TrafficType
}

type referrerKey struct {
	day  string
	host string
}

type visitorKey struct {
	day  string
	hash string
}

// Collector 实现 domain.TrafficCollector：
// 热路径纯内存聚合（零请求期写库）+ 定时批量事务刷盘 + 优雅停机全量落盘。
type Collector struct {
	store            TrafficStore
	siteHost         string
	adminPath        string
	visitorSalt      []byte
	loc              *time.Location
	flushInterval       time.Duration
	humanDedupWindow    time.Duration
	maxPendingEvents    int
	maxPendingPaths     int
	maxPendingReferrers int
	nowFn               func() time.Time
	logger              *slog.Logger

	mu             sync.Mutex
	closed         bool
	summaries      map[summaryKey]domain.TrafficSummaryDelta
	visitors       map[visitorKey]struct{}
	hourly         map[hourlyKey]int64
	paths          map[pathKey]domain.TrafficPathDelta
	referrers      map[referrerKey]int64
	events         []domain.CrawlerEvent
	humanDedupLRU  *ttlLRU
	visitorSeenLRU *ttlLRU

	flushMu sync.Mutex

	startOnce    sync.Once
	shutdownOnce sync.Once
	stopCh       chan struct{}
	doneCh       chan struct{}
	stopCtx      context.Context
	stopCancel   context.CancelFunc
	started      bool
}

var _ domain.TrafficCollector = (*Collector)(nil)

// New 构造流量分析内存聚合收集器。
func New(opts Options) *Collector {
	flushInterval := opts.FlushInterval
	if flushInterval <= 0 {
		flushInterval = defaultFlushInterval
	}
	humanDedup := opts.HumanDedupWindow
	if humanDedup <= 0 {
		humanDedup = defaultHumanDedupWindow
	}
	maxDedup := opts.MaxDedupEntries
	if maxDedup <= 0 {
		maxDedup = defaultMaxDedupEntries
	}
	maxEvents := opts.MaxPendingEvents
	if maxEvents <= 0 {
		maxEvents = defaultMaxPendingEvents
	}
	maxPaths := opts.MaxPendingPaths
	if maxPaths <= 0 {
		maxPaths = defaultMaxPendingPaths
	}
	maxReferrers := opts.MaxPendingReferrers
	if maxReferrers <= 0 {
		maxReferrers = defaultMaxPendingReferrers
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	loc := LoadLocation(opts.Timezone)

	siteHost := ""
	if raw := strings.TrimSpace(opts.SiteURL); raw != "" {
		if u, err := url.Parse(raw); err == nil {
			siteHost = normalizeHost(u.Hostname())
		}
	}

	salt := make([]byte, len(opts.VisitorSalt))
	copy(salt, opts.VisitorSalt)
	if len(salt) == 0 {
		salt = make([]byte, 32)
		_, _ = rand.Read(salt)
	}

	stopCtx, stopCancel := context.WithCancel(context.Background())
	return &Collector{
		store:            opts.Store,
		siteHost:         siteHost,
		adminPath:        strings.TrimRight(strings.TrimSpace(opts.AdminPath), "/"),
		visitorSalt:      salt,
		loc:              loc,
		flushInterval:       flushInterval,
		humanDedupWindow:    humanDedup,
		maxPendingEvents:    maxEvents,
		maxPendingPaths:     maxPaths,
		maxPendingReferrers: maxReferrers,
		nowFn:               nowFn,
		logger:           logger,
		summaries:        make(map[summaryKey]domain.TrafficSummaryDelta),
		visitors:         make(map[visitorKey]struct{}),
		hourly:           make(map[hourlyKey]int64),
		paths:            make(map[pathKey]domain.TrafficPathDelta),
		referrers:        make(map[referrerKey]int64),
		events:           make([]domain.CrawlerEvent, 0, 64),
		humanDedupLRU:    newTTLLRU(maxDedup),
		visitorSeenLRU:   newTTLLRU(maxDedup),
		stopCh:           make(chan struct{}),
		doneCh:           make(chan struct{}),
		stopCtx:          stopCtx,
		stopCancel:       stopCancel,
	}
}

// LoadLocation 加载配置的时区（默认回退 Asia/Shanghai，最终兜底 UTC）。
func LoadLocation(tz string) *time.Location {
	name := strings.TrimSpace(tz)
	if name == "" {
		name = "Asia/Shanghai"
	}
	if loc, err := time.LoadLocation(name); err == nil && loc != nil {
		return loc
	}
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil && loc != nil {
		return loc
	}
	return time.UTC
}

// RecordHumanVisit 记录一次经过穿透接口上报的真实用户页面访问。
func (c *Collector) RecordHumanVisit(input domain.HumanVisitInput) {
	if c == nil {
		return
	}
	if IsAutomatedUserAgent(input.UserAgent) {
		return
	}
	rawPath := stripPathQueryFragment(input.Path)
	if rawPath == "" || ShouldIgnorePath(rawPath, c.adminPath) {
		return
	}
	cleanPath := NormalizePath(rawPath)
	if cleanPath == "" || ShouldIgnorePath(cleanPath, c.adminPath) {
		return
	}

	// 纵深防 PostID 投毒：仅文章详情页 /posts/*.html 允许记录 PostID，其余路径一律忽略。
	postID := int64(0)
	if input.PostID > 0 && strings.HasPrefix(cleanPath, "/posts/") && strings.HasSuffix(cleanPath, ".html") {
		postID = input.PostID
	}

	ts := input.OccurredAt
	if ts.IsZero() {
		ts = c.nowFn()
	}
	localTS := ts.In(c.loc)
	day := localTS.Format("2006-01-02")
	hourBucket := localTS.Format("2006-01-02T15")
	visitorHash := c.hashVisitor(input.ClientIP, input.UserAgent)
	refHost := NormalizeReferrerHost(input.Referrer, c.siteHost)
	resType := ClassifyResourceType(cleanPath)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}

	// 短窗口（默认 30 秒）内同访客重复刷新同一路径不重复计 PV，防手抖连点刷量。
	if !c.humanDedupLRU.Allow(visitorHash+"|"+cleanPath, ts, c.humanDedupWindow) {
		return
	}

	sk := summaryKey{day: day, trafficType: domain.TrafficTypeHuman, botName: ""}
	sd := c.summaries[sk]
	sd.Day = day
	sd.TrafficType = domain.TrafficTypeHuman
	sd.Hits++
	sd.Status2xx++
	c.summaries[sk] = sd

	if c.visitorSeenLRU.Allow(day+"|"+visitorHash, ts, 25*time.Hour) {
		c.visitors[visitorKey{day: day, hash: visitorHash}] = struct{}{}
	}

	hk := hourlyKey{hourBucket: hourBucket, trafficType: domain.TrafficTypeHuman}
	c.hourly[hk]++

	c.addPathDeltaLocked(domain.TrafficPathDelta{
		Day:          day,
		Path:         cleanPath,
		TrafficType:  domain.TrafficTypeHuman,
		ResourceType: resType,
		PostID:       postID,
		Hits:         1,
	})

	if refHost != "" {
		c.addReferrerDeltaLocked(day, refHost, 1)
	}
}

// RecordCrawlerHit 在 HTTP 中间件完成响应后观测一次搜索引擎蜘蛛或 AI 爬虫抓取（含 200/304/4xx/5xx）。
func (c *Collector) RecordCrawlerHit(input domain.CrawlerHitInput) {
	if c == nil {
		return
	}
	method := strings.ToUpper(strings.TrimSpace(input.Method))
	if method != http.MethodGet && method != http.MethodHead {
		return
	}
	rawPath := stripPathQueryFragment(input.Path)
	if rawPath == "" || ShouldIgnorePath(rawPath, c.adminPath) {
		return
	}
	cleanPath := NormalizePath(rawPath)
	if cleanPath == "" || ShouldIgnorePath(cleanPath, c.adminPath) {
		return
	}
	match, ok := ClassifyBot(input.UserAgent)
	if !ok {
		return
	}

	ts := input.OccurredAt
	if ts.IsZero() {
		ts = c.nowFn()
	}
	localTS := ts.In(c.loc)
	day := localTS.Format("2006-01-02")
	hourBucket := localTS.Format("2006-01-02T15")
	resType := ClassifyResourceType(cleanPath)
	status := input.StatusCode
	if status <= 0 {
		status = http.StatusOK
	}
	durationMs := input.DurationMs
	if durationMs < 0 {
		durationMs = 0
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}

	sk := summaryKey{day: day, trafficType: match.TrafficType, botName: match.BotName}
	sd := c.summaries[sk]
	sd.Day = day
	sd.TrafficType = match.TrafficType
	sd.BotName = match.BotName
	if sd.BotRole == "" {
		sd.BotRole = match.BotRole
	}
	sd.Hits++
	switch {
	case status >= 200 && status < 300:
		sd.Status2xx++
	case status >= 300 && status < 400:
		sd.Status3xx++
	case status >= 400 && status < 500:
		sd.Status4xx++
	case status >= 500:
		sd.Status5xx++
	}
	c.summaries[sk] = sd

	hk := hourlyKey{hourBucket: hourBucket, trafficType: match.TrafficType}
	c.hourly[hk]++

	var errHits int64
	if status >= 400 {
		errHits = 1
	}
	c.addPathDeltaLocked(domain.TrafficPathDelta{
		Day:          day,
		Path:         cleanPath,
		TrafficType:  match.TrafficType,
		ResourceType: resType,
		Hits:         1,
		ErrorHits:    errHits,
	})

	if len(c.events) < c.maxPendingEvents {
		c.events = append(c.events, domain.CrawlerEvent{
			OccurredAt:   ts.UTC(),
			TrafficType:  match.TrafficType,
			BotName:      match.BotName,
			BotRole:      match.BotRole,
			Method:       method,
			Path:         cleanPath,
			ResourceType: resType,
			StatusCode:   status,
			IPAddr:       truncateRunes(strings.TrimSpace(input.ClientIP), maxEventIPChars),
			UserAgent:    truncateRunes(strings.TrimSpace(input.UserAgent), maxEventUARunes),
			DurationMs:   durationMs,
		})
	}
}

// Flush 将内存聚合的流量统计与爬虫明细单事务批量刷盘至 SQLite。
func (c *Collector) Flush(ctx context.Context) error {
	if c == nil || c.store == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	c.flushMu.Lock()
	defer c.flushMu.Unlock()

	batch := c.swapPending()
	if batch.Empty() {
		return nil
	}

	if err := c.store.FlushTrafficBatch(ctx, batch); err != nil {
		c.rollbackPending(batch)
		return err
	}
	return nil
}

// Start 启动后台定时刷盘协程，重复调用幂等安全。
func (c *Collector) Start(ctx context.Context) {
	if c == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.startOnce.Do(func() {
		c.mu.Lock()
		c.started = true
		c.mu.Unlock()

		go func() {
			defer close(c.doneCh)
			ticker := time.NewTicker(c.flushInterval)
			defer ticker.Stop()

			baseCtx := c.stopCtx
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			for {
				select {
				case <-ticker.C:
					flushCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
					if err := c.Flush(flushCtx); err != nil {
						c.logger.Warn("定时刷盘流量与爬虫统计失败", "err", err)
					}
					cancel()
				case <-ctx.Done():
					return
				case <-c.stopCh:
					return
				}
			}
		}()
	})
}

// Shutdown 停止接收新数据并执行最终全量刷盘。
func (c *Collector) Shutdown(ctx context.Context) error {
	if c == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()

	c.shutdownOnce.Do(func() {
		close(c.stopCh)
		if c.stopCancel != nil {
			c.stopCancel()
		}
	})

	c.mu.Lock()
	started := c.started
	c.mu.Unlock()

	if started {
		select {
		case <-c.doneCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.Flush(ctx)
}

func (c *Collector) swapPending() domain.TrafficFlushBatch {
	c.mu.Lock()
	defer c.mu.Unlock()

	var batch domain.TrafficFlushBatch
	if len(c.summaries) > 0 {
		batch.Summaries = make([]domain.TrafficSummaryDelta, 0, len(c.summaries))
		for _, v := range c.summaries {
			batch.Summaries = append(batch.Summaries, v)
		}
		c.summaries = make(map[summaryKey]domain.TrafficSummaryDelta)
	}
	if len(c.visitors) > 0 {
		batch.Visitors = make([]domain.TrafficVisitorDelta, 0, len(c.visitors))
		for k := range c.visitors {
			batch.Visitors = append(batch.Visitors, domain.TrafficVisitorDelta{Day: k.day, VisitorHash: k.hash})
		}
		c.visitors = make(map[visitorKey]struct{})
	}
	if len(c.hourly) > 0 {
		batch.Hourly = make([]domain.TrafficHourlyDelta, 0, len(c.hourly))
		for k, hits := range c.hourly {
			batch.Hourly = append(batch.Hourly, domain.TrafficHourlyDelta{
				HourBucket:  k.hourBucket,
				TrafficType: k.trafficType,
				Hits:        hits,
			})
		}
		c.hourly = make(map[hourlyKey]int64)
	}
	if len(c.paths) > 0 {
		batch.Paths = make([]domain.TrafficPathDelta, 0, len(c.paths))
		for _, v := range c.paths {
			batch.Paths = append(batch.Paths, v)
		}
		c.paths = make(map[pathKey]domain.TrafficPathDelta)
	}
	if len(c.referrers) > 0 {
		batch.Referrers = make([]domain.TrafficReferrerDelta, 0, len(c.referrers))
		for k, hits := range c.referrers {
			batch.Referrers = append(batch.Referrers, domain.TrafficReferrerDelta{
				Day:          k.day,
				ReferrerHost: k.host,
				Hits:         hits,
			})
		}
		c.referrers = make(map[referrerKey]int64)
	}
	if len(c.events) > 0 {
		batch.Events = c.events
		c.events = make([]domain.CrawlerEvent, 0, 64)
	}
	return batch
}

func (c *Collector) rollbackPending(batch domain.TrafficFlushBatch) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, s := range batch.Summaries {
		sk := summaryKey{day: s.Day, trafficType: s.TrafficType, botName: s.BotName}
		cur := c.summaries[sk]
		cur.Day = s.Day
		cur.TrafficType = s.TrafficType
		cur.BotName = s.BotName
		if cur.BotRole == "" {
			cur.BotRole = s.BotRole
		}
		cur.Hits += s.Hits
		cur.Status2xx += s.Status2xx
		cur.Status3xx += s.Status3xx
		cur.Status4xx += s.Status4xx
		cur.Status5xx += s.Status5xx
		c.summaries[sk] = cur
	}
	for _, v := range batch.Visitors {
		c.visitors[visitorKey{day: v.Day, hash: v.VisitorHash}] = struct{}{}
	}
	for _, h := range batch.Hourly {
		c.hourly[hourlyKey{hourBucket: h.HourBucket, trafficType: h.TrafficType}] += h.Hits
	}
	for _, p := range batch.Paths {
		c.addPathDeltaLocked(p)
	}
	for _, r := range batch.Referrers {
		c.addReferrerDeltaLocked(r.Day, r.ReferrerHost, r.Hits)
	}
	if len(batch.Events) > 0 && len(c.events) < c.maxPendingEvents {
		remain := c.maxPendingEvents - len(c.events)
		if len(batch.Events) > remain {
			c.events = append(c.events, batch.Events[:remain]...)
		} else {
			c.events = append(c.events, batch.Events...)
		}
	}
}

// addPathDeltaLocked 在持有 c.mu 时合并按日路径增量；超出基数上限时归并至 "/__other__"，防止恶意扫描撑爆内存与永久表。
func (c *Collector) addPathDeltaLocked(delta domain.TrafficPathDelta) {
	if delta.Day == "" || delta.Path == "" || !delta.TrafficType.IsValid() || delta.Hits <= 0 {
		return
	}
	pk := pathKey{day: delta.Day, path: delta.Path, trafficType: delta.TrafficType}
	pd, exists := c.paths[pk]
	if !exists && len(c.paths) >= c.maxPendingPaths {
		pk = pathKey{day: delta.Day, path: overflowAggregatedPath, trafficType: delta.TrafficType}
		pd = c.paths[pk]
		pd.Day = delta.Day
		pd.Path = overflowAggregatedPath
		pd.TrafficType = delta.TrafficType
		pd.ResourceType = domain.ResourceTypeOther
		pd.PostID = 0
		pd.Hits += delta.Hits
		pd.ErrorHits += delta.ErrorHits
		c.paths[pk] = pd
		return
	}
	pd.Day = delta.Day
	pd.Path = delta.Path
	pd.TrafficType = delta.TrafficType
	if delta.Path == overflowAggregatedPath {
		pd.ResourceType = domain.ResourceTypeOther
		pd.PostID = 0
	} else {
		if pd.ResourceType == "" {
			pd.ResourceType = delta.ResourceType
		}
		if delta.PostID > 0 && pd.PostID == 0 {
			pd.PostID = delta.PostID
		}
	}
	pd.Hits += delta.Hits
	pd.ErrorHits += delta.ErrorHits
	c.paths[pk] = pd
}

// addReferrerDeltaLocked 在持有 c.mu 时合并按日来源域名增量；超出基数上限时归并至 "other"。
func (c *Collector) addReferrerDeltaLocked(day, host string, hits int64) {
	if day == "" || host == "" || hits <= 0 {
		return
	}
	rk := referrerKey{day: day, host: host}
	if _, exists := c.referrers[rk]; !exists && len(c.referrers) >= c.maxPendingReferrers {
		rk = referrerKey{day: day, host: overflowAggregatedReferrer}
	}
	c.referrers[rk] += hits
}

// stripPathQueryFragment 剥离原始路径的查询串与锚点，供路径清洗前做前缀过滤（防路径穿越绕过忽略名单）。
func stripPathQueryFragment(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	return s
}

func (c *Collector) hashVisitor(clientIP, userAgent string) string {
	mac := hmac.New(sha256.New, c.visitorSalt)
	_, _ = mac.Write([]byte(strings.TrimSpace(clientIP)))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(strings.ToLower(strings.TrimSpace(truncateRunes(userAgent, 160)))))
	sum := mac.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

type ttlLRUEntry struct {
	key       string
	expiresAt time.Time
}

type ttlLRU struct {
	capacity int
	ll       *list.List
	items    map[string]*list.Element
}

func newTTLLRU(capacity int) *ttlLRU {
	if capacity <= 0 {
		capacity = defaultMaxDedupEntries
	}
	return &ttlLRU{
		capacity: capacity,
		ll:       list.New(),
		items:    make(map[string]*list.Element),
	}
}

func (c *ttlLRU) Allow(key string, now time.Time, ttl time.Duration) bool {
	if key == "" || ttl <= 0 {
		return true
	}
	if elem, ok := c.items[key]; ok {
		ent := elem.Value.(*ttlLRUEntry)
		if now.Before(ent.expiresAt) {
			return false
		}
		ent.expiresAt = now.Add(ttl)
		c.ll.MoveToFront(elem)
		return true
	}
	for i := 0; i < 8; i++ {
		back := c.ll.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*ttlLRUEntry)
		if now.Before(ent.expiresAt) {
			break
		}
		delete(c.items, ent.key)
		c.ll.Remove(back)
	}
	if c.ll.Len() >= c.capacity {
		if back := c.ll.Back(); back != nil {
			ent := back.Value.(*ttlLRUEntry)
			delete(c.items, ent.key)
			c.ll.Remove(back)
		}
	}
	elem := c.ll.PushFront(&ttlLRUEntry{
		key:       key,
		expiresAt: now.Add(ttl),
	})
	c.items[key] = elem
	return true
}
