package stats

import (
	"container/list"
	"time"
)

type dedupKey struct {
	postID int64
	ip     string
}

type dedupEntry struct {
	key       dedupKey
	expiresAt time.Time
}

// dedupLRU 实现有容量上限的 IP+PostID 滑动时间窗口去重缓存，防止高并发扫描导致内存泄漏。
type dedupLRU struct {
	capacity int
	ll       *list.List
	items    map[dedupKey]*list.Element
}

func newDedupLRU(capacity int) *dedupLRU {
	if capacity <= 0 {
		capacity = 50000
	}
	return &dedupLRU{
		capacity: capacity,
		ll:       list.New(),
		items:    make(map[dedupKey]*list.Element),
	}
}

// Allow 检查指定 (postID, ip) 在窗口内是否首次触发：
// 若命中且尚未过期返回 false；否则写入/刷新到期时间并返回 true。
func (c *dedupLRU) Allow(postID int64, ip string, now time.Time, ttl time.Duration) bool {
	if ip == "" || ttl <= 0 {
		return true
	}
	key := dedupKey{postID: postID, ip: ip}
	if elem, ok := c.items[key]; ok {
		ent := elem.Value.(*dedupEntry)
		if now.Before(ent.expiresAt) {
			return false
		}
		// 窗口已过期，允许新一轮计数并刷新过期时间与 LRU 位置。
		ent.expiresAt = now.Add(ttl)
		c.ll.MoveToFront(elem)
		return true
	}

	c.evictExpiredTail(now, 8)
	if c.ll.Len() >= c.capacity {
		c.evictOldest()
	}
	elem := c.ll.PushFront(&dedupEntry{
		key:       key,
		expiresAt: now.Add(ttl),
	})
	c.items[key] = elem
	return true
}

func (c *dedupLRU) evictExpiredTail(now time.Time, limit int) {
	for i := 0; i < limit; i++ {
		back := c.ll.Back()
		if back == nil {
			return
		}
		ent := back.Value.(*dedupEntry)
		if now.Before(ent.expiresAt) {
			return
		}
		delete(c.items, ent.key)
		c.ll.Remove(back)
	}
}

func (c *dedupLRU) Len() int {
	return c.ll.Len()
}

func (c *dedupLRU) evictOldest() {
	back := c.ll.Back()
	if back == nil {
		return
	}
	ent := back.Value.(*dedupEntry)
	delete(c.items, ent.key)
	c.ll.Remove(back)
}
