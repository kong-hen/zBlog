package indexnow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"zblog/internal/domain"
	"zblog/internal/netutil"
)

const (
	// DefaultEndpoint 是 IndexNow 官方批量提交接口地址。
	DefaultEndpoint = "https://api.indexnow.org/indexnow"

	defaultDebounce     = 10 * time.Second
	defaultTimeout      = 10 * time.Second
	maxBatchURLs        = 10000
	maxErrorBodySnippet = 512
)

// Options 配置 IndexNow 异步防抖批量推送客户端。
type Options struct {
	SiteURL    string
	Key        string
	Endpoint   string
	Debounce   time.Duration
	Timeout    time.Duration
	HTTPClient *http.Client
	Logger     *slog.Logger
}

// Notifier 实现 domain.IndexNowNotifier：仅在合法密钥且公网 SiteURL 时启用，10s 防抖去重异步提交。
type Notifier struct {
	enabled     bool
	siteURL     string
	host        string
	key         string
	keyLocation string
	endpoint    string
	debounce    time.Duration
	timeout     time.Duration
	httpClient  *http.Client
	logger      *slog.Logger

	mu         sync.Mutex
	closed     bool
	pending    map[string]struct{}
	wakeCh     chan struct{}
	stopCh     chan struct{}
	doneCh     chan struct{}
	stopOnce   sync.Once
	loopCtx    context.Context
	loopCancel context.CancelFunc
}

// 编译期接口契约检查。
var _ domain.IndexNowNotifier = (*Notifier)(nil)

type submitPayload struct {
	Host        string   `json:"host"`
	Key         string   `json:"key"`
	KeyLocation string   `json:"keyLocation"`
	URLList     []string `json:"urlList"`
}

// New 创建 IndexNow 异步推送客户端；若密钥为空/非法或站点非公网地址则静默处于禁用态。
func New(opts Options) *Notifier {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	key := strings.TrimSpace(opts.Key)
	siteURL, siteErr := domain.NormalizeSiteURL(opts.SiteURL)
	if key == "" || domain.ValidateIndexNowKey(key) != nil || siteErr != nil || !IsPublicSiteURL(siteURL) {
		return &Notifier{
			enabled: false,
			logger:  logger,
		}
	}

	u, err := url.Parse(siteURL)
	if err != nil || u.Host == "" {
		return &Notifier{
			enabled: false,
			logger:  logger,
		}
	}

	endpoint := strings.TrimSpace(opts.Endpoint)
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	debounce := opts.Debounce
	if debounce <= 0 {
		debounce = defaultDebounce
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = netutil.NewSafeHTTPClient(timeout, false, "IndexNow 安全策略禁止出站请求自动重定向")
	}

	loopCtx, loopCancel := context.WithCancel(context.Background())
	n := &Notifier{
		enabled:     true,
		siteURL:     siteURL,
		host:        strings.ToLower(u.Host),
		key:         key,
		keyLocation: siteURL + "/" + key + ".txt",
		endpoint:    endpoint,
		debounce:    debounce,
		timeout:     timeout,
		httpClient:  hc,
		logger:      logger,
		pending:     make(map[string]struct{}),
		wakeCh:      make(chan struct{}, 1),
		stopCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
		loopCtx:     loopCtx,
		loopCancel:  loopCancel,
	}

	go n.loop()
	return n
}

// Enabled 返回当前 IndexNow 推送是否已启用。
func (n *Notifier) Enabled() bool {
	return n.enabled
}

// Notify 非阻塞投递一个或多个变更 URL（支持相对路径或同主机绝对 URL），内部去重并进入 10s 防抖批处理。
func (n *Notifier) Notify(urls ...string) {
	if !n.enabled || len(urls) == 0 {
		return
	}

	normalized := make([]string, 0, len(urls))
	for _, raw := range urls {
		if full, ok := n.normalizeURL(raw); ok {
			normalized = append(normalized, full)
		}
	}
	if len(normalized) == 0 {
		return
	}

	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return
	}
	for _, u := range normalized {
		n.pending[u] = struct{}{}
	}
	n.mu.Unlock()

	select {
	case n.wakeCh <- struct{}{}:
	default:
	}
}

// Shutdown 关闭防抖循环，并尝试在给定 ctx 预算内刷出剩余待推送 URL。
func (n *Notifier) Shutdown(ctx context.Context) error {
	if !n.enabled {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	n.stopOnce.Do(func() {
		n.mu.Lock()
		n.closed = true
		n.mu.Unlock()
		close(n.stopCh)
	})

	if n.loopCancel != nil {
		defer n.loopCancel()
	}

	select {
	case <-n.doneCh:
		// 循环退出后在调用方 ctx 预算内提交最后一批未发 URL。
		if batch := n.drainPending(); len(batch) > 0 {
			n.submitAll(ctx, batch)
		}
		return nil
	case <-ctx.Done():
		if n.loopCancel != nil {
			n.loopCancel()
		}
		return ctx.Err()
	}
}

func (n *Notifier) loop() {
	defer close(n.doneCh)

	var (
		timer        *time.Timer
		timerCh      <-chan time.Time
		maxWaitTimer *time.Timer
		maxWaitCh    <-chan time.Time
	)
	maxWait := n.debounce * 4
	stopOneTimer := func(t *time.Timer, ch *<-chan time.Time) {
		if t == nil {
			return
		}
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
		*ch = nil
	}
	resetDebounce := func() {
		if timer == nil {
			timer = time.NewTimer(n.debounce)
		} else {
			stopOneTimer(timer, &timerCh)
			timer.Reset(n.debounce)
		}
		timerCh = timer.C
		if maxWaitCh == nil {
			if maxWaitTimer == nil {
				maxWaitTimer = time.NewTimer(maxWait)
			} else {
				stopOneTimer(maxWaitTimer, &maxWaitCh)
				maxWaitTimer.Reset(maxWait)
			}
			maxWaitCh = maxWaitTimer.C
		}
	}
	flushNow := func() {
		stopOneTimer(timer, &timerCh)
		stopOneTimer(maxWaitTimer, &maxWaitCh)
		if batch := n.drainPending(); len(batch) > 0 {
			parent := n.loopCtx
			if parent == nil {
				parent = context.Background()
			}
			n.submitAll(parent, batch)
		}
	}
	defer func() {
		stopOneTimer(timer, &timerCh)
		stopOneTimer(maxWaitTimer, &maxWaitCh)
	}()

	for {
		select {
		case <-n.wakeCh:
			if n.pendingCount() >= maxBatchURLs {
				flushNow()
				continue
			}
			resetDebounce()

		case <-timerCh:
			timerCh = nil
			flushNow()

		case <-maxWaitCh:
			maxWaitCh = nil
			flushNow()

		case <-n.stopCh:
			return
		}
	}
}

func (n *Notifier) pendingCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.pending)
}

func (n *Notifier) drainPending() []string {
	n.mu.Lock()
	if len(n.pending) == 0 {
		n.mu.Unlock()
		return nil
	}
	urls := make([]string, 0, len(n.pending))
	for u := range n.pending {
		urls = append(urls, u)
	}
	n.pending = make(map[string]struct{})
	n.mu.Unlock()

	sort.Strings(urls)
	return urls
}

func (n *Notifier) submitAll(parentCtx context.Context, urls []string) {
	for start := 0; start < len(urls); start += maxBatchURLs {
		if parentCtx.Err() != nil {
			return
		}
		end := start + maxBatchURLs
		if end > len(urls) {
			end = len(urls)
		}
		n.submitBatch(parentCtx, urls[start:end])
	}
}

func (n *Notifier) submitBatch(parentCtx context.Context, batch []string) {
	if len(batch) == 0 {
		return
	}
	reqCtx, cancel := context.WithTimeout(parentCtx, n.timeout)
	defer cancel()

	bodyBytes, err := json.Marshal(submitPayload{
		Host:        n.host,
		Key:         n.key,
		KeyLocation: n.keyLocation,
		URLList:     batch,
	})
	if err != nil {
		n.logger.Warn("编码 IndexNow 提交载荷失败", "err", err)
		return
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, n.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		n.logger.Warn("构造 IndexNow 请求失败", "err", err)
		return
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := n.httpClient.Do(req)
	if err != nil {
		n.logger.Warn("IndexNow 异步推送失败", "count", len(batch), "err", err)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		n.logger.Info("IndexNow 推送成功", "count", len(batch), "status", resp.StatusCode)
		return
	}

	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySnippet))
	n.logger.Warn("IndexNow 推送返回非成功状态码",
		"count", len(batch),
		"status", resp.StatusCode,
		"body", strings.TrimSpace(string(snippet)),
	)
}

func (n *Notifier) normalizeURL(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		s = n.siteURL + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	if !strings.EqualFold(u.Host, n.host) {
		return "", false
	}
	u.Scheme = scheme
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	return u.String(), true
}

// IsPublicSiteURL 判断 ZBLOG_SITE_URL 是否指向公网可达地址（排除 localhost、内网/环回/链路本地 IP 与本地域名后缀）。
func IsPublicSiteURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	hostname := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if hostname == "" || hostname == "localhost" {
		return false
	}

	// 若主机为 IP 字面量，仅放行全球单播公网 IP。
	if addr, err := netip.ParseAddr(hostname); err == nil {
		addr = addr.Unmap()
		if addr.IsLoopback() ||
			addr.IsPrivate() ||
			addr.IsLinkLocalUnicast() ||
			addr.IsLinkLocalMulticast() ||
			addr.IsMulticast() ||
			addr.IsUnspecified() {
			return false
		}
		// 拦截 CGNAT 100.64.0.0/10 保留地址段。
		if cgnat := netip.MustParsePrefix("100.64.0.0/10"); cgnat.Contains(addr) {
			return false
		}
		return addr.IsGlobalUnicast()
	}

	// 域名必须包含点号（排除单标签容器名如 zblog）且不得为内网保留后缀。
	if !strings.Contains(hostname, ".") {
		return false
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".lan", ".invalid", ".test", ".home.arpa"} {
		if strings.HasSuffix(hostname, suffix) {
			return false
		}
	}
	return true
}
