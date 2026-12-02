package stats

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"zblog/internal/domain"
	"zblog/internal/storage/sqlite"
)

type memCountStore struct {
	mu         sync.Mutex
	counts     map[int64]domain.PostCounts
	flushErr   error
	flushCalls int
}

func newMemCountStore(initial ...domain.PostCounts) *memCountStore {
	m := make(map[int64]domain.PostCounts, len(initial))
	for _, c := range initial {
		m[c.PostID] = c
	}
	return &memCountStore{counts: m}
}

func (s *memCountStore) FlushPostCounts(_ context.Context, deltas []domain.PostCounts) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushCalls++
	if s.flushErr != nil {
		return s.flushErr
	}
	for _, d := range deltas {
		cur, ok := s.counts[d.PostID]
		if !ok {
			continue
		}
		cur.Views += d.Views
		s.counts[d.PostID] = cur
	}
	return nil
}

func (s *memCountStore) GetPostCounts(_ context.Context, postIDs []int64) (map[int64]domain.PostCounts, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[int64]domain.PostCounts, len(postIDs))
	for _, id := range postIDs {
		if c, ok := s.counts[id]; ok {
			out[id] = c
		}
	}
	return out, nil
}

func TestCollector_ViewDedupWindowAndLRUBound(t *testing.T) {
	store := newMemCountStore(domain.PostCounts{PostID: 1, Views: 10, Likes: 2})
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

	c := New(Options{
		Store:           store,
		ViewWindow:      30 * time.Minute,
		MaxDedupEntries: 3, // 小容量用于验证 LRU 防泄漏上限
		Now:             func() time.Time { return now },
	})

	// 1. 首次阅读计入 +1，同时保留数据库已有 Likes 计数不被覆盖。
	got, err := c.RecordView(context.Background(), 1, "203.0.113.1")
	if err != nil || got.Views != 11 || got.Likes != 2 {
		t.Fatalf("首次阅读期望 views=11 likes=2，实际 %+v err=%v", got, err)
	}
	countsMap, err := c.GetCounts(context.Background(), []int64{1})
	if err != nil || countsMap[1].Views != 11 || countsMap[1].Likes != 2 {
		t.Fatalf("GetCounts 期望 views=11 likes=2，实际 %+v err=%v", countsMap, err)
	}

	// 2. 29 分钟内同 IP 重复阅读去重。
	now = now.Add(29 * time.Minute)
	got, err = c.RecordView(context.Background(), 1, "203.0.113.1")
	if err != nil || got.Views != 11 {
		t.Fatalf("30 分钟窗内同 IP 应去重保持 views=11，实际 %+v err=%v", got, err)
	}

	// 3. 超过 30 分钟后同 IP 再次计入。
	now = now.Add(2 * time.Minute)
	got, err = c.RecordView(context.Background(), 1, "203.0.113.1")
	if err != nil || got.Views != 12 {
		t.Fatalf("超出 30 分钟滑窗应再次计入 views=12，实际 %+v err=%v", got, err)
	}

	// 4. 验证 LRU 上限不溢出。
	for i := 0; i < 10; i++ {
		_, _ = c.RecordView(context.Background(), 1, fmt.Sprintf("198.51.100.%d", i))
	}
	if c.viewLRU.Len() > 3 {
		t.Fatalf("viewLRU 超出上限 3，实际 %d", c.viewLRU.Len())
	}

	// 5. 不存在的文章返回 ErrNotFound。
	if _, err := c.RecordView(context.Background(), 999, "1.2.3.4"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("不存在文章期望 ErrNotFound，实际 %v", err)
	}
}

func TestCollector_FlushFailureRetryAndConcurrentAccess(t *testing.T) {
	store := newMemCountStore(
		domain.PostCounts{PostID: 1, Views: 0, Likes: 0},
	)
	c := New(Options{Store: store})

	// 并发写入 50 个不同 IP 的阅读增量。
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ip := fmt.Sprintf("10.0.0.%d", idx+1)
			if _, err := c.RecordView(context.Background(), 1, ip); err != nil {
				t.Errorf("并发 RecordView 失败: %v", err)
			}
		}(i)
	}
	wg.Wait()

	// 模拟首次刷盘失败，增量应回滚保底零丢失。
	store.flushErr = errors.New("temporary sqlite busy")
	if err := c.Flush(context.Background()); err == nil {
		t.Fatalf("模拟失败应返回错误")
	}
	countsBeforeRetry, err := c.GetCounts(context.Background(), []int64{1})
	if err != nil {
		t.Fatalf("GetCounts 失败: %v", err)
	}
	if countsBeforeRetry[1].Views != 50 {
		t.Fatalf("刷盘失败后内存增量丢失: %+v", countsBeforeRetry)
	}

	// 恢复后再次刷盘应准确落库。
	store.flushErr = nil
	if err := c.Flush(context.Background()); err != nil {
		t.Fatalf("重试刷盘失败: %v", err)
	}
	if store.counts[1].Views != 50 {
		t.Fatalf("刷盘落库值不符: %+v", store.counts)
	}
}

func TestCollector_BackgroundTickerAndSQLitePreservesContentUpdatedAt(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "zblog.db")
	st, err := sqlite.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("打开临时 SQLite 失败: %v", err)
	}
	defer func() { _ = st.Close() }()

	pubAt := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	post := &domain.Post{
		Slug:             "stats-test-post",
		Title:            "计数刷盘不修改内容时间",
		ContentMD:        "正文",
		ContentHTML:      "<p>正文</p>",
		Status:           domain.StatusPublished,
		PublishedAt:      &pubAt,
		ContentUpdatedAt: pubAt,
	}
	if err := st.CreatePost(context.Background(), post, nil); err != nil {
		t.Fatalf("创建测试文章失败: %v", err)
	}
	origUpdated := post.ContentUpdatedAt

	c := New(Options{
		Store:         st,
		FlushInterval: 40 * time.Millisecond,
	})
	bgCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(bgCtx)

	if _, err := c.RecordView(context.Background(), post.ID, "203.0.113.55"); err != nil {
		t.Fatalf("RecordView 失败: %v", err)
	}

	// 等待定时刷盘并执行优雅关闭。
	time.Sleep(80 * time.Millisecond)
	if err := c.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown 失败: %v", err)
	}

	reloaded, err := st.GetPostByID(context.Background(), post.ID)
	if err != nil {
		t.Fatalf("重读文章失败: %v", err)
	}
	if reloaded.Views != 1 {
		t.Fatalf("期望 SQLite 落库 views=1，实际 views=%d", reloaded.Views)
	}
	if !reloaded.ContentUpdatedAt.Equal(origUpdated) {
		t.Fatalf("刷盘计数严禁修改 content_updated_at: orig=%v now=%v", origUpdated, reloaded.ContentUpdatedAt)
	}
}

func TestDraftPostCountsHiddenAndViewRejected(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "draft_stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	draft := &domain.Post{
		Slug:        "secret-draft",
		Title:       "草稿",
		ContentMD:   "draft",
		ContentHTML: "<p>draft</p>",
		Status:      domain.StatusDraft,
	}
	if err := st.CreatePost(ctx, draft, nil); err != nil {
		t.Fatal(err)
	}

	c := New(Options{Store: st})
	got, err := c.GetCounts(ctx, []int64{draft.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("草稿文章计数不应暴露给前台，实际: %+v", got)
	}
	if _, err := c.RecordView(ctx, draft.ID, "198.51.100.1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("草稿文章上报阅读量期望 ErrNotFound，实际: %v", err)
	}
}

func TestCollector_ClosedDropsNewPending(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "closed_stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	p := &domain.Post{
		Slug:        "closed-post",
		Title:       "关闭测试",
		ContentMD:   "c",
		ContentHTML: "<p>c</p>",
		Status:      domain.StatusPublished,
	}
	if err := st.CreatePost(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	c := New(Options{Store: st})
	if err := c.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	counts, err := c.RecordView(ctx, p.ID, "198.51.100.55")
	if err != nil {
		t.Fatal(err)
	}
	if counts.Views != 0 {
		t.Fatalf("Shutdown 后 RecordView 不得继续写入新计数: %+v", counts)
	}
}

func TestDedupLRU_EvictsExpiredTailBeforeCapacity(t *testing.T) {
	lru := newDedupLRU(100)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		if !lru.Allow(1, fmt.Sprintf("198.51.100.%d", i), t0, time.Minute) {
			t.Fatalf("首次写入不应去重: %d", i)
		}
	}
	if lru.Len() != 5 {
		t.Fatalf("期望 LRU 长度为 5，实际 %d", lru.Len())
	}
	t1 := t0.Add(2 * time.Minute)
	if !lru.Allow(1, "198.51.100.99", t1, time.Minute) {
		t.Fatal("新 IP 应放行")
	}
	if lru.Len() != 1 {
		t.Fatalf("写入新条目时应从队尾淘汰全部 5 条已过期项，仅剩 1 条，实际 %d", lru.Len())
	}
}
