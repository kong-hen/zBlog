package admin

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"zblog/internal/config"
	"zblog/internal/domain"
)

const maxRateLimiterKeys = 4096

// slidingWindowLimiter 实现并发安全的内存滑动窗口限流器，供 AI SEO 辅助接口独立限流（默认 10 次/分）。
type slidingWindowLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	nowFn   func() time.Time
	buckets map[string][]time.Time
}

func newSlidingWindowLimiter(limit int, window time.Duration, nowFn func() time.Time) *slidingWindowLimiter {
	if limit <= 0 {
		limit = 10
	}
	if window <= 0 {
		window = time.Minute
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &slidingWindowLimiter{
		limit:   limit,
		window:  window,
		nowFn:   nowFn,
		buckets: make(map[string][]time.Time),
	}
}

// Allow 判断本次请求是否放行；若超限则返回需要等待的最短重试时间。
func (l *slidingWindowLimiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.nowFn().UTC()
	cutoff := now.Add(-l.window)

	recent, exists := l.buckets[key]
	recent = pruneTimestamps(recent, cutoff)

	// 控制内存上限：优先清理已过期桶；若活跃键仍达上限且当前为新键，再淘汰最久未活跃的桶。
	if len(l.buckets) >= maxRateLimiterKeys && !exists {
		for k, times := range l.buckets {
			pruned := pruneTimestamps(times, cutoff)
			if len(pruned) == 0 {
				delete(l.buckets, k)
			} else {
				l.buckets[k] = pruned
			}
		}
		for len(l.buckets) >= maxRateLimiterKeys {
			var oldestKey string
			var oldestTime time.Time
			for k, times := range l.buckets {
				var lastReq time.Time
				if len(times) > 0 {
					lastReq = times[len(times)-1]
				}
				if oldestKey == "" || lastReq.Before(oldestTime) {
					oldestKey = k
					oldestTime = lastReq
				}
			}
			if oldestKey == "" {
				break
			}
			delete(l.buckets, oldestKey)
		}
	}
	if len(recent) >= l.limit {
		l.buckets[key] = recent
		retryAfter := recent[0].Add(l.window).Sub(now)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return false, retryAfter
	}

	recent = append(recent, now)
	l.buckets[key] = recent
	return true, 0
}

func pruneTimestamps(items []time.Time, cutoff time.Time) []time.Time {
	if len(items) == 0 {
		return nil
	}
	idx := 0
	for idx < len(items) && !items[idx].After(cutoff) {
		idx++
	}
	if idx == 0 {
		return items
	}
	if idx >= len(items) {
		return nil
	}
	kept := make([]time.Time, len(items)-idx)
	copy(kept, items[idx:])
	return kept
}

// extractRealIP 在未注入外层 RealIP 提取器时，按 config.TrustedProxies 白名单解析客户端真实 IP。
// 优先级与 internal/web 对齐：显式配置请求头（默认 X-Forwarded-For）→ X-Forwarded-For 自右向左首个非具体代理合法 IP → 最右合法 IP / RemoteAddr，
// 不再隐式采信未配置的 EO-Connecting-IP、CF-Connecting-IP 或 X-Real-IP，防止反向代理透传客户端伪造请求头绕过限流。
func extractRealIP(cfg *config.Config, r *http.Request) string {
	remoteHost := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(remoteHost); err == nil {
		remoteHost = host
	}
	remoteAddr := parseCleanAdminIP(remoteHost)
	if !remoteAddr.IsValid() {
		return remoteHost
	}
	if cfg == nil || !cfg.IsTrustedProxy(remoteAddr) {
		return remoteAddr.String()
	}

	specificTrusted := domain.FilterSpecificPrefixes(cfg.TrustedProxies)
	isSpecificProxy := func(addr netip.Addr) bool {
		return domain.IsIPInPrefixes(addr, specificTrusted)
	}

	preferred := domain.NormalizeRealIPHeader(cfg.RealIPHeader)
	if !strings.EqualFold(preferred, "X-Forwarded-For") {
		if rawVals := strings.TrimSpace(strings.Join(r.Header.Values(preferred), ",")); rawVals != "" {
			parts := strings.Split(rawVals, ",")
			var rightmostValid netip.Addr
			for i := len(parts) - 1; i >= 0; i-- {
				parsed := parseCleanAdminIP(parts[i])
				if !parsed.IsValid() {
					continue
				}
				if !rightmostValid.IsValid() {
					rightmostValid = parsed
				}
				if !isSpecificProxy(parsed) {
					return parsed.String()
				}
			}
			if rightmostValid.IsValid() {
				return rightmostValid.String()
			}
		}
	}

	var rightmostValid netip.Addr
	if xff := strings.TrimSpace(strings.Join(r.Header.Values("X-Forwarded-For"), ",")); xff != "" {
		parts := strings.Split(xff, ",")
		// 从右向左跳过具体受信任代理跳（忽略 0.0.0.0/0 与 ::/0 通配网段），取最右端不可信客户端地址。
		for i := len(parts) - 1; i >= 0; i-- {
			parsed := parseCleanAdminIP(parts[i])
			if !parsed.IsValid() {
				continue
			}
			if !rightmostValid.IsValid() {
				rightmostValid = parsed
			}
			if !isSpecificProxy(parsed) {
				return parsed.String()
			}
		}
	}
	if rightmostValid.IsValid() {
		return rightmostValid.String()
	}
	return remoteAddr.String()
}

func parseCleanAdminIP(raw string) netip.Addr {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Addr{}
	}
	s := strings.Trim(trimmed, "[]")
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap()
	}
	if ap, err := netip.ParseAddrPort(trimmed); err == nil {
		return ap.Addr().Unmap()
	}
	return netip.Addr{}
}
