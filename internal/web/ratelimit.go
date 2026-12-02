package web

import (
	"sort"
	"sync"
	"time"
)

// ipRateLimiter 实现基于真实滑动窗口与容量上限的内存 IP 限流器，供前台 /api/v1/* 防刷使用。
type ipRateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	maxKeys int
	entries map[string]*rateEntry
	nowFunc func() time.Time
}

type rateEntry struct {
	timestamps []time.Time
}

func newIPRateLimiter(limit int, window time.Duration, maxKeys int) *ipRateLimiter {
	if limit <= 0 {
		limit = 60
	}
	if window <= 0 {
		window = time.Minute
	}
	if maxKeys <= 0 {
		maxKeys = 10000
	}
	return &ipRateLimiter{
		limit:   limit,
		window:  window,
		maxKeys: maxKeys,
		entries: make(map[string]*rateEntry, 256),
		nowFunc: time.Now,
	}
}

// Allow 判断给定键（通常为 scope + "|" + realIP）在当前滑动时间窗内是否放行。
func (l *ipRateLimiter) Allow(key string) bool {
	now := l.nowFunc()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	if entry, ok := l.entries[key]; ok {
		kept := pruneRateTimestamps(entry.timestamps, cutoff)
		if len(kept) >= l.limit {
			entry.timestamps = kept
			return false
		}
		entry.timestamps = append(kept, now)
		return true
	}

	if len(l.entries) >= l.maxKeys {
		l.evictExpiredLocked(cutoff)
	}
	l.entries[key] = &rateEntry{
		timestamps: []time.Time{now},
	}
	return true
}

func pruneRateTimestamps(ts []time.Time, cutoff time.Time) []time.Time {
	idx := 0
	for idx < len(ts) && !ts[idx].After(cutoff) {
		idx++
	}
	if idx == 0 {
		return ts
	}
	if idx >= len(ts) {
		return nil
	}
	kept := make([]time.Time, len(ts)-idx)
	copy(kept, ts[idx:])
	return kept
}

func (l *ipRateLimiter) evictExpiredLocked(cutoff time.Time) {
	for k, e := range l.entries {
		kept := pruneRateTimestamps(e.timestamps, cutoff)
		if len(kept) == 0 {
			delete(l.entries, k)
		} else {
			e.timestamps = kept
		}
	}
	// 若全部活跃仍达上限，按每个条目最后活跃时间（timestamps[len-1] 最早者）淘汰最久未活跃的约 10% 条目，
	// 防止恶意 IP 泛洪打爆内存，同时避免随机淘汰重置正在被限流的攻击 IP 配额。
	if len(l.entries) >= l.maxKeys {
		drop := l.maxKeys / 10
		if drop < 1 {
			drop = 1
		}
		if overflow := len(l.entries) - l.maxKeys + 1; drop < overflow {
			drop = overflow
		}
		if drop > len(l.entries) {
			drop = len(l.entries)
		}
		type evictCandidate struct {
			key        string
			lastActive time.Time
		}
		candidates := make([]evictCandidate, 0, len(l.entries))
		for k, e := range l.entries {
			last := time.Time{}
			if n := len(e.timestamps); n > 0 {
				last = e.timestamps[n-1]
			}
			candidates = append(candidates, evictCandidate{
				key:        k,
				lastActive: last,
			})
		}
		sort.Slice(candidates, func(i, j int) bool {
			if !candidates[i].lastActive.Equal(candidates[j].lastActive) {
				return candidates[i].lastActive.Before(candidates[j].lastActive)
			}
			return candidates[i].key < candidates[j].key
		})
		for i := 0; i < drop; i++ {
			delete(l.entries, candidates[i].key)
		}
	}
}
