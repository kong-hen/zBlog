package stats

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"zblog/internal/domain"
)

const (
	defaultFlushInterval   = 20 * time.Second
	defaultViewDedupWindow = 30 * time.Minute
	defaultMaxDedupEntries = 50000
)

// CountStore 抽象计数刷盘与读取所需的最小持久化接口（由 domain.Store 满足）。
type CountStore interface {
	FlushPostCounts(ctx context.Context, deltas []domain.PostCounts) error
	GetPostCounts(ctx context.Context, postIDs []int64) (map[int64]domain.PostCounts, error)
}

// Options 配置阅读量内存聚合收集器。
type Options struct {
	Store           CountStore
	FlushInterval   time.Duration
	ViewWindow      time.Duration
	MaxDedupEntries int
	Now             func() time.Time
	Logger          *slog.Logger
}

// Collector 实现 domain.StatsCollector：内存聚合增量 + IP 滑窗 LRU 去重 + 定时与退出全量刷盘。
type Collector struct {
	store         CountStore
	flushInterval time.Duration
	viewWindow    time.Duration
	now           func() time.Time
	logger        *slog.Logger

	mu         sync.Mutex
	pending    map[int64]int64
	inFlight   map[int64]int64
	flushEpoch uint64
	closed     bool
	viewLRU    *dedupLRU

	flushMu sync.Mutex

	startOnce    sync.Once
	shutdownOnce sync.Once
	stopCh       chan struct{}
	doneCh       chan struct{}
	stopCtx      context.Context
	stopCancel   context.CancelFunc
	started      bool
}

// 编译期接口契约检查。
var _ domain.StatsCollector = (*Collector)(nil)

// New 创建阅读量聚合收集器实例。
func New(opts Options) *Collector {
	flushInterval := opts.FlushInterval
	if flushInterval <= 0 {
		flushInterval = defaultFlushInterval
	}
	viewWindow := opts.ViewWindow
	if viewWindow <= 0 {
		viewWindow = defaultViewDedupWindow
	}
	maxEntries := opts.MaxDedupEntries
	if maxEntries <= 0 {
		maxEntries = defaultMaxDedupEntries
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	stopCtx, stopCancel := context.WithCancel(context.Background())
	return &Collector{
		store:         opts.Store,
		flushInterval: flushInterval,
		viewWindow:    viewWindow,
		now:           nowFn,
		logger:        logger,
		pending:       make(map[int64]int64),
		inFlight:      make(map[int64]int64),
		viewLRU:       newDedupLRU(maxEntries),
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
		stopCtx:       stopCtx,
		stopCancel:    stopCancel,
	}
}

// RecordView 记录一次文章阅读：同一 IP 在 30 分钟滑窗内去重，返回合并内存增量后的最新计数。
func (c *Collector) RecordView(ctx context.Context, postID int64, clientIP string) (domain.PostCounts, error) {
	if postID <= 0 {
		return domain.PostCounts{}, domain.NewValidationError("post_id", "文章 ID 必须为正整数")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var base domain.PostCounts
	for attempt := 0; attempt < 3; attempt++ {
		c.mu.Lock()
		epochBefore := c.flushEpoch
		c.mu.Unlock()

		var err error
		base, err = c.fetchSingleBase(ctx, postID)
		if err != nil {
			return domain.PostCounts{}, err
		}

		c.mu.Lock()
		if c.flushEpoch == epochBefore || attempt == 2 {
			break
		}
		c.mu.Unlock()
	}

	if !c.closed {
		ip := strings.TrimSpace(clientIP)
		now := c.now()
		if c.viewLRU.Allow(postID, ip, now, c.viewWindow) {
			c.pending[postID]++
		}
	}
	total := c.mergeWithMemoryLocked(postID, base)
	c.mu.Unlock()

	return total, nil
}

// GetCounts 批量读取文章实时阅读量与点赞数（数据库快照 + 内存待刷盘与在途增量）。
func (c *Collector) GetCounts(ctx context.Context, postIDs []int64) (map[int64]domain.PostCounts, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	uniqueIDs := dedupPositiveIDs(postIDs)
	out := make(map[int64]domain.PostCounts, len(uniqueIDs))
	if len(uniqueIDs) == 0 {
		return out, nil
	}

	if c.store == nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, id := range uniqueIDs {
			out[id] = c.mergeWithMemoryLocked(id, domain.PostCounts{PostID: id})
		}
		return out, nil
	}

	var dbCounts map[int64]domain.PostCounts
	for attempt := 0; attempt < 3; attempt++ {
		c.mu.Lock()
		epochBefore := c.flushEpoch
		c.mu.Unlock()

		var err error
		dbCounts, err = c.store.GetPostCounts(ctx, uniqueIDs)
		if err != nil {
			return nil, err
		}

		c.mu.Lock()
		if c.flushEpoch == epochBefore || attempt == 2 {
			break
		}
		c.mu.Unlock()
	}
	defer c.mu.Unlock()

	for _, id := range uniqueIDs {
		base, ok := dbCounts[id]
		if !ok {
			continue
		}
		out[id] = c.mergeWithMemoryLocked(id, base)
	}
	return out, nil
}

// Flush 将当前内存聚合的阅读量增量一次性批量事务刷盘至 SQLite（严禁触动 content_updated_at）。
func (c *Collector) Flush(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.store == nil {
		return nil
	}

	c.flushMu.Lock()
	defer c.flushMu.Unlock()

	c.mu.Lock()
	if len(c.pending) == 0 {
		c.mu.Unlock()
		return nil
	}
	batch := make([]domain.PostCounts, 0, len(c.pending))
	for id, views := range c.pending {
		if views <= 0 {
			continue
		}
		batch = append(batch, domain.PostCounts{PostID: id, Views: views})
		c.inFlight[id] = views
	}
	c.pending = make(map[int64]int64)
	c.flushEpoch++
	c.mu.Unlock()

	if len(batch) == 0 {
		return nil
	}

	sort.Slice(batch, func(i, j int) bool {
		return batch[i].PostID < batch[j].PostID
	})

	if err := c.store.FlushPostCounts(ctx, batch); err != nil {
		// 刷盘失败时将在途增量回滚合并回 pending，确保零计数丢失。
		c.mu.Lock()
		for _, d := range batch {
			c.pending[d.PostID] += d.Views
			delete(c.inFlight, d.PostID)
		}
		c.flushEpoch++
		c.mu.Unlock()
		return err
	}

	c.mu.Lock()
	for _, d := range batch {
		delete(c.inFlight, d.PostID)
	}
	c.flushEpoch++
	c.mu.Unlock()
	return nil
}

// Start 启动后台定时刷盘协程（默认每 20s 刷盘一次），重复调用幂等安全。
func (c *Collector) Start(ctx context.Context) {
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
						c.logger.Warn("定时刷盘文章阅读计数失败", "err", err)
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

// Shutdown 停止后台定时刷盘协程并执行最终全量刷盘，适配优雅退出预算。
func (c *Collector) Shutdown(ctx context.Context) error {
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

func (c *Collector) fetchSingleBase(ctx context.Context, postID int64) (domain.PostCounts, error) {
	if c.store == nil {
		return domain.PostCounts{PostID: postID}, nil
	}
	res, err := c.store.GetPostCounts(ctx, []int64{postID})
	if err != nil {
		return domain.PostCounts{}, err
	}
	base, ok := res[postID]
	if !ok {
		return domain.PostCounts{}, domain.ErrNotFound
	}
	return base, nil
}

func (c *Collector) mergeWithMemoryLocked(postID int64, base domain.PostCounts) domain.PostCounts {
	return domain.PostCounts{
		PostID: postID,
		Views:  base.Views + c.pending[postID] + c.inFlight[postID],
		Likes:  base.Likes,
	}
}

func dedupPositiveIDs(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
