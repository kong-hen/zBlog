package ssg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zblog/internal/config"
	"zblog/internal/domain"
)

// 编译期接口断言，确保 Engine 完整实现 domain.SSGEngine。
var _ domain.SSGEngine = (*Engine)(nil)

// ErrEngineClosed 表示 SSG 引擎已停止接收新的构建事件。
var ErrEngineClosed = errors.New("静态化构建引擎已关闭")

const (
	defaultKeepReleases = 2
	defaultPruneDelay   = 30 * time.Second
)

type redirectRule struct {
	target     string
	statusCode int
}

// pendingBatch 聚合在当前构建执行期间排队的新增事件（串行合并器状态）。
type pendingBatch struct {
	kind        domain.BuildKind
	postSlugs   map[string]struct{}
	changedURLs map[string]struct{}
	reasons     []string
	waiters     []chan error
}

// Engine 实现基于单 Worker 串行合并队列的两级纯静态化引擎（L1 单篇 Patch + L2 双缓冲软链原子切换）。
type Engine struct {
	cfg      *config.Config
	store    domain.Store
	renderer domain.ThemeRenderer
	indexNow domain.IndexNowNotifier
	logger   *slog.Logger

	activeReleaseRoot atomic.Pointer[string]
	buildingRelease   atomic.Pointer[string]
	redirects         atomic.Pointer[map[string]redirectRule]
	buildSeq          atomic.Uint64

	statusMu sync.RWMutex
	status   domain.BuildStatus

	queueMu    sync.Mutex
	pending    *pendingBatch
	closed     bool
	notifyCh   chan struct{}
	workerDone chan struct{}
	workerCtx  context.Context
	workerStop context.CancelFunc

	pruneMu      sync.Mutex
	pruneTimer   *time.Timer
	pruneStopped bool
	pruneWg      sync.WaitGroup
	pruneDelay   time.Duration
	keepHistory  int
}

// Option 定义 Engine 的可选构造参数（主要用于测试调整延迟清理时长等）。
type Option func(*Engine)

// WithPruneDelay 自定义旧 release 目录延迟清理时长（默认 30 秒）。
func WithPruneDelay(d time.Duration) Option {
	return func(e *Engine) {
		if d >= 0 {
			e.pruneDelay = d
		}
	}
}

// WithLogger 指定结构化日志记录器。
func WithLogger(logger *slog.Logger) Option {
	return func(e *Engine) {
		if logger != nil {
			e.logger = logger
		}
	}
}

// NewEngine 创建并启动内置单 Worker 串行 SSG 引擎。
func NewEngine(
	cfg *config.Config,
	store domain.Store,
	renderer domain.ThemeRenderer,
	indexNow domain.IndexNowNotifier,
	opts ...Option,
) *Engine {
	wctx, wcancel := context.WithCancel(context.Background())
	e := &Engine{
		cfg:         cfg,
		store:       store,
		renderer:    renderer,
		indexNow:    indexNow,
		logger:      slog.Default(),
		notifyCh:    make(chan struct{}, 1),
		workerDone:  make(chan struct{}),
		workerCtx:   wctx,
		workerStop:  wcancel,
		pruneDelay:  defaultPruneDelay,
		keepHistory: defaultKeepReleases,
	}
	emptyRedirects := make(map[string]redirectRule)
	e.redirects.Store(&emptyRedirects)

	for _, opt := range opts {
		opt(e)
	}

	go e.workerLoop()
	return e
}

// EnsureInitialBuild 执行容器启动自检：清理残留临时目录、加载重定向快照，并在缺失或模板升级时执行冷启动 L2 构建。
func (e *Engine) EnsureInitialBuild(ctx context.Context) error {
	if err := e.cfg.EnsureDataDirs(); err != nil {
		return err
	}
	if err := e.cfg.CleanTmpDirs(); err != nil {
		return err
	}
	if err := e.ReloadRedirects(ctx); err != nil {
		return fmt.Errorf("冷启动加载重定向表失败: %w", err)
	}

	if activeDir, ok := e.detectReusableRelease(ctx); ok {
		e.setActiveReleaseRoot(activeDir)
		e.statusMu.Lock()
		e.status.LastRelease = filepath.Base(activeDir)
		e.statusMu.Unlock()
		e.logger.Info("复用现有有效静态版本", "release", filepath.Base(activeDir))
		e.schedulePruneOldReleases()
		return nil
	}

	e.logger.Info("检测到首次冷启动或模板版本变更，开始执行初始全量静态构建")
	return e.TriggerAndWait(ctx, domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "startup-initial-build",
		RequestedAt: time.Now().UTC(),
	}, 30*time.Second)
}

// TriggerAndWait 投递构建事件并在给定超时时间内等待包含该事件的批次构建完成。
func (e *Engine) TriggerAndWait(ctx context.Context, event domain.BuildEvent, waitTimeout time.Duration) error {
	return e.Trigger(ctx, event, waitTimeout)
}

// Trigger 实现 domain.SSGEngine.Trigger：将事件合入串行队列；
// waitTimeout <= 0 时异步返回；waitTimeout > 0 时同步等待结果，超时返回包装 context.DeadlineExceeded 的提示错误（后台构建继续完成）。
func (e *Engine) Trigger(ctx context.Context, event domain.BuildEvent, waitTimeout time.Duration) error {
	if event.Kind == "" {
		event.Kind = domain.BuildKindFull
	}
	if event.RequestedAt.IsZero() {
		event.RequestedAt = time.Now().UTC()
	}

	var waitCh chan error
	if waitTimeout > 0 {
		waitCh = make(chan error, 1)
	}

	e.queueMu.Lock()
	if e.closed {
		e.queueMu.Unlock()
		return ErrEngineClosed
	}
	e.mergeEventLocked(event, waitCh)
	e.queueMu.Unlock()

	select {
	case e.notifyCh <- struct{}{}:
	default:
	}

	if waitCh == nil {
		return nil
	}

	timer := time.NewTimer(waitTimeout)
	defer timer.Stop()

	select {
	case err := <-waitCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return fmt.Errorf("静态构建已转入后台异步执行: %w", context.DeadlineExceeded)
	}
}

// Status 返回 SSG 引擎当前状态及最近一次构建摘要的只读副本。
func (e *Engine) Status() domain.BuildStatus {
	e.statusMu.RLock()
	defer e.statusMu.RUnlock()
	cp := e.status
	if e.status.LastBuiltAt != nil {
		t := *e.status.LastBuiltAt
		cp.LastBuiltAt = &t
	}
	return cp
}

// ActiveReleaseRoot 无锁返回当前线上活跃的物理静态根目录路径（供 Web 层单次绑定读取）。
func (e *Engine) ActiveReleaseRoot() string {
	ptr := e.activeReleaseRoot.Load()
	if ptr == nil {
		return ""
	}
	return *ptr
}

// LookupRedirectRule 在 O(1) 内存重定向快照中查找规范路径的跳转目标与 HTTP 状态码（301/308）。
func (e *Engine) LookupRedirectRule(path string) (string, int, bool) {
	ptr := e.redirects.Load()
	if ptr == nil {
		return "", 0, false
	}
	rule, ok := (*ptr)[path]
	if !ok {
		return "", 0, false
	}
	code := rule.statusCode
	if code != 308 {
		code = 301
	}
	return rule.target, code, true
}

// ReloadRedirects 从 SQLite 重新加载全量重定向规则并原子替换内存快照。
func (e *Engine) ReloadRedirects(ctx context.Context) error {
	rules, err := e.store.ListRedirects(ctx)
	if err != nil {
		return err
	}
	m := make(map[string]redirectRule, len(rules))
	for _, r := range rules {
		code := r.StatusCode
		if code != 308 {
			code = 301
		}
		m[r.FromPath] = redirectRule{
			target:     r.ToPath,
			statusCode: code,
		}
	}
	e.redirects.Store(&m)
	return nil
}

// Shutdown 停止接收新事件并等待当前在途与已排队的构建批次及后台清理任务安全收尾，保障优雅停机无半写静态页或残留协程。
func (e *Engine) Shutdown(ctx context.Context) error {
	e.queueMu.Lock()
	alreadyClosed := e.closed
	e.closed = true
	e.queueMu.Unlock()

	if !alreadyClosed {
		select {
		case e.notifyCh <- struct{}{}:
		default:
		}
	}

	var retErr error
	select {
	case <-e.workerDone:
		e.workerStop()
	case <-ctx.Done():
		e.workerStop()
		<-e.workerDone
		retErr = ctx.Err()
	}

	// 在 worker 完全退出后停用延迟清理定时器，并等待任何已触发的清理任务结束。
	e.pruneMu.Lock()
	e.pruneStopped = true
	if e.pruneTimer != nil {
		e.pruneTimer.Stop()
		e.pruneTimer = nil
	}
	e.pruneMu.Unlock()
	e.pruneWg.Wait()

	return retErr
}

// mergeEventLocked 将单个 BuildEvent 合并至当前待执行批次：
// - 同一篇单篇 Patch 去重保留 L1；
// - 出现多篇不同 Slug 或夹杂任一 Full 事件时自动升级为 L2 全量构建；
// - 变更 URL 始终做并集保留供 IndexNow 推送。
func (e *Engine) mergeEventLocked(ev domain.BuildEvent, waitCh chan error) {
	if e.pending == nil {
		e.pending = &pendingBatch{
			kind:        ev.Kind,
			postSlugs:   make(map[string]struct{}),
			changedURLs: make(map[string]struct{}),
		}
	}

	b := e.pending
	if ev.Kind == domain.BuildKindFull || strings.TrimSpace(ev.PostSlug) == "" {
		b.kind = domain.BuildKindFull
	} else {
		slug := strings.TrimSpace(ev.PostSlug)
		b.postSlugs[slug] = struct{}{}
		// 合并多篇不同文章的 Patch 直接升级为一次 L2 全量构建。
		if b.kind == domain.BuildKindPatch && len(b.postSlugs) > 1 {
			b.kind = domain.BuildKindFull
		}
	}

	for _, u := range ev.ChangedURLs {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			b.changedURLs[trimmed] = struct{}{}
		}
	}
	if ev.PostSlug != "" && len(ev.ChangedURLs) == 0 {
		b.changedURLs["/posts/"+strings.TrimSpace(ev.PostSlug)+".html"] = struct{}{}
	}
	if ev.Reason != "" {
		b.reasons = append(b.reasons, ev.Reason)
	}
	if waitCh != nil {
		b.waiters = append(b.waiters, waitCh)
	}
}

func (e *Engine) popPendingBatch() (*pendingBatch, bool) {
	e.queueMu.Lock()
	defer e.queueMu.Unlock()
	if e.pending != nil {
		b := e.pending
		e.pending = nil
		return b, false
	}
	return nil, e.closed
}

func (e *Engine) workerLoop() {
	defer close(e.workerDone)

	for {
		batch, shouldExit := e.popPendingBatch()
		if batch != nil {
			e.executeBatch(batch)
			continue
		}
		if shouldExit {
			return
		}
		select {
		case <-e.notifyCh:
		case <-e.workerCtx.Done():
			return
		}
	}
}

func (e *Engine) executeBatch(batch *pendingBatch) {
	start := time.Now()
	e.statusMu.Lock()
	e.status.Running = true
	e.statusMu.Unlock()

	var (
		actualKind  = batch.kind
		releaseName string
		pageCount   int
		err         error
	)

	if batch.kind == domain.BuildKindPatch && len(batch.postSlugs) == 1 {
		var onlySlug string
		for s := range batch.postSlugs {
			onlySlug = s
		}
		var upgraded bool
		releaseName, pageCount, upgraded, err = e.buildPatch(e.workerCtx, onlySlug)
		if upgraded {
			actualKind = domain.BuildKindFull
		}
	} else {
		actualKind = domain.BuildKindFull
		releaseName, pageCount, err = e.buildFull(e.workerCtx)
	}

	dur := time.Since(start)
	finishedAt := time.Now().UTC()

	e.statusMu.Lock()
	e.status.Running = false
	e.status.LastKind = actualKind
	e.status.LastDurationMS = dur.Milliseconds()
	e.status.LastBuiltAt = &finishedAt
	if err != nil {
		e.status.LastError = err.Error()
	} else {
		e.status.LastError = ""
		e.status.LastRelease = releaseName
		e.status.TotalBuilds++
		if actualKind == domain.BuildKindFull {
			e.status.PageCount = pageCount
		}
	}
	e.statusMu.Unlock()

	if err != nil {
		e.logger.Error("静态化构建失败",
			"kind", actualKind,
			"duration_ms", dur.Milliseconds(),
			"reasons", batch.reasons,
			"err", err,
		)
	} else {
		e.logger.Info("静态化构建完成",
			"kind", actualKind,
			"release", releaseName,
			"pages", pageCount,
			"duration_ms", dur.Milliseconds(),
		)
		e.notifyIndexNow(batch.changedURLs)
	}

	for _, ch := range batch.waiters {
		ch <- err
	}
}

func (e *Engine) notifyIndexNow(changedURLs map[string]struct{}) {
	if e.indexNow == nil || len(changedURLs) == 0 || e.cfg.IndexNowKey == "" {
		return
	}
	urls := make([]string, 0, len(changedURLs))
	for raw := range changedURLs {
		if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
			urls = append(urls, raw)
		} else {
			urls = append(urls, joinSiteURL(e.cfg.SiteURL, raw))
		}
	}
	sort.Strings(urls)
	e.indexNow.Notify(urls...)
}

func (e *Engine) setActiveReleaseRoot(dir string) {
	clean := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = filepath.Clean(resolved)
	}
	e.activeReleaseRoot.Store(&clean)
}

// detectReusableRelease 校验现有 www/current 软链指向目录是否完整且模板版本未变化。
func (e *Engine) detectReusableRelease(ctx context.Context) (string, bool) {
	resolved, err := filepath.EvalSymlinks(e.cfg.CurrentLinkPath())
	if err != nil {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", false
	}
	if err := verifyCriticalFiles(resolved); err != nil {
		return "", false
	}

	expectedVer := e.renderer.TemplateVersion()
	if expectedVer != "" {
		fileVerBytes, err := os.ReadFile(filepath.Join(resolved, templateVersionFile))
		if err != nil || strings.TrimSpace(string(fileVerBytes)) != expectedVer {
			return "", false
		}
		storedVer, err := e.store.GetSetting(ctx, domain.SettingLastTemplateVersion)
		if err != nil || strings.TrimSpace(storedVer) != expectedVer {
			return "", false
		}
	}

	// 若配置了 IndexNow Key，确认对应验证文件已存在于当前 release 中。
	if e.cfg.IndexNowKey != "" {
		if _, err := os.Stat(filepath.Join(resolved, e.cfg.IndexNowKey+".txt")); err != nil {
			return "", false
		}
	}

	// 校验构建配置指纹（覆盖 SiteURL、是否默认 /admin 路径、IndexNowKey 与模板版本），配置变化时强制重启重建。
	fpBytes, err := os.ReadFile(filepath.Join(resolved, releaseFingerprintFile))
	if err != nil || strings.TrimSpace(string(fpBytes)) != e.computeReleaseFingerprint() {
		return "", false
	}
	return resolved, true
}

func (e *Engine) computeReleaseFingerprint() string {
	raw := strings.Join([]string{
		strings.TrimSpace(e.renderer.TemplateVersion()),
		strings.TrimSpace(e.cfg.SiteURL),
		strconv.FormatBool(e.cfg.AdminPath == "/admin"),
		strings.TrimSpace(e.cfg.IndexNowKey),
	}, "\n")
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// schedulePruneOldReleases 按配置延迟异步清理超出保留上限的历史 release 目录，避免影响在途连接。
func (e *Engine) schedulePruneOldReleases() {
	e.pruneMu.Lock()
	if e.pruneStopped {
		e.pruneMu.Unlock()
		return
	}
	if e.pruneTimer != nil {
		e.pruneTimer.Stop()
		e.pruneTimer = nil
	}
	if e.pruneDelay == 0 {
		e.pruneWg.Add(1)
		e.pruneMu.Unlock()
		defer e.pruneWg.Done()
		e.pruneOldReleases()
		return
	}
	e.pruneTimer = time.AfterFunc(e.pruneDelay, func() {
		e.pruneMu.Lock()
		if e.pruneStopped {
			e.pruneMu.Unlock()
			return
		}
		e.pruneWg.Add(1)
		e.pruneMu.Unlock()
		defer e.pruneWg.Done()
		e.pruneOldReleases()
	})
	e.pruneMu.Unlock()
}

func (e *Engine) setBuildingRelease(name string) {
	if name == "" {
		e.buildingRelease.Store(nil)
		return
	}
	v := name
	e.buildingRelease.Store(&v)
}

func (e *Engine) getBuildingRelease() string {
	if p := e.buildingRelease.Load(); p != nil {
		return *p
	}
	return ""
}

func (e *Engine) pruneOldReleases() {
	entries, err := os.ReadDir(e.cfg.ReleasesDir())
	if err != nil {
		return
	}

	activeBase := filepath.Base(e.ActiveReleaseRoot())
	buildingName := e.getBuildingRelease()
	type releaseItem struct {
		name    string
		modTime time.Time
		ts      string
		seq     uint64
	}
	var items []releaseItem
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "build-") {
			ts, seq := parseBuildSeqFromName(entry.Name())
			var mt time.Time
			if info, err := entry.Info(); err == nil {
				mt = info.ModTime()
			}
			items = append(items, releaseItem{
				name:    entry.Name(),
				modTime: mt,
				ts:      ts,
				seq:     seq,
			})
		}
	}
	if len(items) <= e.keepHistory {
		return
	}

	// 按时间戳、目录修改时间与序号降序排列，保留最新的 keepHistory 个目录且绝不删除当前活跃目录或构建中目录。
	sort.Slice(items, func(i, j int) bool {
		if items[i].ts != items[j].ts {
			return items[i].ts > items[j].ts
		}
		if !items[i].modTime.Equal(items[j].modTime) {
			return items[i].modTime.After(items[j].modTime)
		}
		if items[i].seq != items[j].seq {
			return items[i].seq > items[j].seq
		}
		return items[i].name > items[j].name
	})

	kept := 0
	for _, item := range items {
		if item.name == buildingName {
			continue
		}
		if item.name == activeBase || kept < e.keepHistory {
			kept++
			continue
		}
		target := filepath.Join(e.cfg.ReleasesDir(), item.name)
		if err := os.RemoveAll(target); err != nil {
			e.logger.Warn("清理旧静态版本目录失败", "release", item.name, "err", err)
		}
	}
}
