package user

import (
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"zblog/internal/domain"
)

const (
	defaultEmailCooldown     = 60 * time.Second
	defaultCodeIPWindow      = 15 * time.Minute
	defaultCodeIPMaxAttempts = 5
	defaultMaxTrackedEntries = 10000
)

// CodeRateLimitOptions 配置邮箱验证码发送冷却与单 IP 频次限流器。
type CodeRateLimitOptions struct {
	EmailCooldown time.Duration
	IPWindow      time.Duration
	IPMaxAttempts int
	MaxTracked    int
	Now           func() time.Time
	Logger        *slog.Logger
}

// CodeRateLimiter 实现同邮箱发送冷却（默认 60 秒）与单 IP 滑动窗口限流（默认 15 分钟最多 5 次）。
type CodeRateLimiter struct {
	mu            sync.Mutex
	emailCooldown time.Duration
	ipWindow      time.Duration
	ipMaxAttempts int
	maxTracked    int
	now           func() time.Time
	logger        *slog.Logger
	emailLastSent map[string]time.Time
	ipAttempts    map[string][]time.Time
}

// NewCodeRateLimiter 创建邮箱验证码发送限流器实例。
func NewCodeRateLimiter(opts CodeRateLimitOptions) *CodeRateLimiter {
	cooldown := opts.EmailCooldown
	if cooldown <= 0 {
		cooldown = defaultEmailCooldown
	}
	ipWindow := opts.IPWindow
	if ipWindow <= 0 {
		ipWindow = defaultCodeIPWindow
	}
	ipMax := opts.IPMaxAttempts
	if ipMax <= 0 {
		ipMax = defaultCodeIPMaxAttempts
	}
	maxTracked := opts.MaxTracked
	if maxTracked <= 0 {
		maxTracked = defaultMaxTrackedEntries
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &CodeRateLimiter{
		emailCooldown: cooldown,
		ipWindow:      ipWindow,
		ipMaxAttempts: ipMax,
		maxTracked:    maxTracked,
		now:           nowFn,
		logger:        logger,
		emailLastSent: make(map[string]time.Time),
		ipAttempts:    make(map[string][]time.Time),
	}
}

// CooldownSeconds 返回同邮箱发送冷却秒数。
func (l *CodeRateLimiter) CooldownSeconds() int {
	return int(l.emailCooldown.Seconds())
}

// Reserve 校验并预占指定邮箱与客户端 IP 的验证码发送配额。
func (l *CodeRateLimiter) Reserve(email, clientIP string) (time.Time, error) {
	normEmail := strings.ToLower(strings.TrimSpace(email))
	ip := normalizeClientIP(clientIP)
	now := l.now().UTC()

	l.mu.Lock()
	defer l.mu.Unlock()

	// 1. 检查单 IP 滑动窗口限流（15 分钟最多 5 次）。
	ipCutoff := now.Add(-l.ipWindow)
	if hits, ok := l.ipAttempts[ip]; ok {
		hits = pruneTimestamps(hits, ipCutoff)
		if len(hits) == 0 {
			delete(l.ipAttempts, ip)
		} else {
			l.ipAttempts[ip] = hits
			if len(hits) >= l.ipMaxAttempts {
				l.logger.Warn("触发邮箱验证码 IP 频次限制", "client_ip", ip, "window_minutes", int(l.ipWindow.Minutes()))
				return time.Time{}, fmt.Errorf("%w: 当前 IP 获取验证码过于频繁，请稍后再试", domain.ErrRateLimited)
			}
		}
	}

	// 2. 检查同邮箱发送冷却时间（60 秒）。
	if lastSent, ok := l.emailLastSent[normEmail]; ok {
		elapsed := now.Sub(lastSent)
		if elapsed < l.emailCooldown {
			remain := int(math.Ceil((l.emailCooldown - elapsed).Seconds()))
			if remain < 1 {
				remain = 1
			}
			return time.Time{}, fmt.Errorf("%w: 验证码发送过于频繁，请 %d 秒后再试", domain.ErrRateLimited, remain)
		}
		delete(l.emailLastSent, normEmail)
	}

	// 3. 容量上限淘汰清理。
	if len(l.ipAttempts) >= l.maxTracked {
		l.evictIPLocked(ipCutoff)
	}
	if len(l.emailLastSent) >= l.maxTracked {
		l.evictEmailLocked(now.Add(-l.emailCooldown))
	}

	// 4. 原子记录本次 IP 配额消耗与邮箱冷却起点。
	l.ipAttempts[ip] = append(l.ipAttempts[ip], now)
	l.emailLastSent[normEmail] = now
	return now, nil
}

// ReleaseEmail 在邮件发送尚未成功投递时回退本次邮箱冷却记录（保留 IP 次数防恶意触发发信）。
func (l *CodeRateLimiter) ReleaseEmail(email string, reservedAt time.Time) {
	if reservedAt.IsZero() {
		return
	}
	normEmail := strings.ToLower(strings.TrimSpace(email))
	l.mu.Lock()
	defer l.mu.Unlock()
	if cur, ok := l.emailLastSent[normEmail]; ok && cur.Equal(reservedAt) {
		delete(l.emailLastSent, normEmail)
	}
}

func (l *CodeRateLimiter) evictIPLocked(cutoff time.Time) {
	for ip, hits := range l.ipAttempts {
		kept := pruneTimestamps(hits, cutoff)
		if len(kept) == 0 {
			delete(l.ipAttempts, ip)
		} else {
			l.ipAttempts[ip] = kept
		}
	}
	if len(l.ipAttempts) < l.maxTracked {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	for ip, hits := range l.ipAttempts {
		last := hits[len(hits)-1]
		if oldestKey == "" || last.Before(oldestTime) {
			oldestKey = ip
			oldestTime = last
		}
	}
	if oldestKey != "" {
		delete(l.ipAttempts, oldestKey)
	}
}

func (l *CodeRateLimiter) evictEmailLocked(cutoff time.Time) {
	for email, ts := range l.emailLastSent {
		if ts.Before(cutoff) {
			delete(l.emailLastSent, email)
		}
	}
	if len(l.emailLastSent) < l.maxTracked {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	for email, ts := range l.emailLastSent {
		if oldestKey == "" || ts.Before(oldestTime) {
			oldestKey = email
			oldestTime = ts
		}
	}
	if oldestKey != "" {
		delete(l.emailLastSent, oldestKey)
	}
}

func pruneTimestamps(ts []time.Time, cutoff time.Time) []time.Time {
	keep := ts[:0]
	for _, t := range ts {
		if !t.Before(cutoff) {
			keep = append(keep, t)
		}
	}
	return keep
}

func normalizeClientIP(ip string) string {
	s := strings.TrimSpace(ip)
	if s == "" {
		return "unknown"
	}
	return s
}
