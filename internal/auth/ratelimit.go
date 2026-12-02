package auth

import (
	"log/slog"
	"strings"
	"sync"
	"time"

	"zblog/internal/domain"
)

const (
	defaultLoginWindow       = 5 * time.Minute
	defaultLoginMaxFailures  = 5
	defaultLoginLockDuration = 15 * time.Minute
	defaultMaxTrackedIPs     = 10000
)

// RateLimitOptions 配置基于 RealIP 的登录防爆破限流器。
type RateLimitOptions struct {
	Window       time.Duration
	MaxFailures  int
	LockDuration time.Duration
	MaxTracked   int
	Now          func() time.Time
	Logger       *slog.Logger
}

type ipFailState struct {
	failures    []time.Time
	lockedUntil time.Time
	lastSeen    time.Time
}

// LoginRateLimiter 实现单 IP 5 分钟内失败 5 次锁定 15 分钟的滑动窗口防爆破限流。
type LoginRateLimiter struct {
	mu           sync.Mutex
	window       time.Duration
	maxFailures  int
	lockDuration time.Duration
	maxTracked   int
	now          func() time.Time
	logger       *slog.Logger
	entries      map[string]*ipFailState
}

// NewLoginRateLimiter 创建登录防爆破限流器实例。
func NewLoginRateLimiter(opts RateLimitOptions) *LoginRateLimiter {
	window := opts.Window
	if window <= 0 {
		window = defaultLoginWindow
	}
	maxFail := opts.MaxFailures
	if maxFail <= 0 {
		maxFail = defaultLoginMaxFailures
	}
	lockDur := opts.LockDuration
	if lockDur <= 0 {
		lockDur = defaultLoginLockDuration
	}
	maxTracked := opts.MaxTracked
	if maxTracked <= 0 {
		maxTracked = defaultMaxTrackedIPs
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &LoginRateLimiter{
		window:       window,
		maxFailures:  maxFail,
		lockDuration: lockDur,
		maxTracked:   maxTracked,
		now:          nowFn,
		logger:       logger,
		entries:      make(map[string]*ipFailState),
	}
}

// Check 检查指定 RealIP 是否正处于锁定状态。
func (l *LoginRateLimiter) Check(clientIP string) error {
	ip := normalizeClientIP(clientIP)
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	st, ok := l.entries[ip]
	if !ok {
		return nil
	}
	if !st.lockedUntil.IsZero() {
		if now.Before(st.lockedUntil) {
			return domain.ErrRateLimited
		}
		// 锁定期已过，清理旧记录。
		delete(l.entries, ip)
		return nil
	}
	st.failures = pruneOlderThan(st.failures, now.Add(-l.window))
	if len(st.failures) == 0 {
		delete(l.entries, ip)
	}
	return nil
}

// RecordFailure 记录一次登录失败，若滑窗内达到阈值则立即锁定并输出告警日志。
func (l *LoginRateLimiter) RecordFailure(clientIP string) {
	ip := normalizeClientIP(clientIP)
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	st, ok := l.entries[ip]
	if !ok {
		if len(l.entries) >= l.maxTracked {
			l.evictLocked(now)
		}
		st = &ipFailState{}
		l.entries[ip] = st
	}
	st.lastSeen = now

	if !st.lockedUntil.IsZero() && now.Before(st.lockedUntil) {
		return
	}
	st.lockedUntil = time.Time{}
	st.failures = pruneOlderThan(st.failures, now.Add(-l.window))
	st.failures = append(st.failures, now)

	if len(st.failures) >= l.maxFailures {
		st.lockedUntil = now.Add(l.lockDuration)
		st.failures = nil
		l.logger.Warn("触发后台登录防爆破锁定",
			"client_ip", ip,
			"lock_minutes", int(l.lockDuration.Minutes()),
		)
	}
}

// Clear 登录成功后清空该 RealIP 的失败计数与锁定状态。
func (l *LoginRateLimiter) Clear(clientIP string) {
	ip := normalizeClientIP(clientIP)
	l.mu.Lock()
	delete(l.entries, ip)
	l.mu.Unlock()
}

func (l *LoginRateLimiter) evictLocked(now time.Time) {
	cutoff := now.Add(-l.window)
	for ip, st := range l.entries {
		if !st.lockedUntil.IsZero() && !now.Before(st.lockedUntil) {
			delete(l.entries, ip)
			continue
		}
		if st.lockedUntil.IsZero() && st.lastSeen.Before(cutoff) {
			delete(l.entries, ip)
		}
	}
	if len(l.entries) < l.maxTracked {
		return
	}
	// 若仍达容量上限，优先淘汰最久未活跃的未锁定条目，仅在全员锁定时才淘汰最久未活跃条目，防止泛洪驱逐锁定记录。
	for len(l.entries) >= l.maxTracked {
		var oldestUnlockedIP string
		var oldestUnlockedTime time.Time
		var oldestAnyIP string
		var oldestAnyTime time.Time
		for ip, st := range l.entries {
			if st.lockedUntil.IsZero() {
				if oldestUnlockedIP == "" || st.lastSeen.Before(oldestUnlockedTime) {
					oldestUnlockedIP = ip
					oldestUnlockedTime = st.lastSeen
				}
			}
			if oldestAnyIP == "" || st.lastSeen.Before(oldestAnyTime) {
				oldestAnyIP = ip
				oldestAnyTime = st.lastSeen
			}
		}
		victim := oldestUnlockedIP
		if victim == "" {
			victim = oldestAnyIP
		}
		if victim == "" {
			break
		}
		delete(l.entries, victim)
	}
}

func pruneOlderThan(ts []time.Time, cutoff time.Time) []time.Time {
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
