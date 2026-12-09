package auth

import (
	"sync"
	"time"
)

// ReplayCache 一次性键缓存：GitHub token 没有 nonce/jti，
// 用 (run_id, run_attempt, sha) 做一次性键，防止 5 分钟有效期内被重放。
type ReplayCache struct {
	mu  sync.Mutex
	ttl time.Duration
	m   map[string]time.Time
}

func NewReplayCache(ttl time.Duration) *ReplayCache {
	return &ReplayCache{ttl: ttl, m: make(map[string]time.Time)}
}

// Allow 首次见到返回 true；ttl 内重复返回 false。
func (c *ReplayCache) Allow(key string) bool {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if exp, ok := c.m[key]; ok && now.Before(exp) {
		return false
	}
	for k, exp := range c.m {
		if now.After(exp) {
			delete(c.m, k)
		}
	}
	c.m[key] = now.Add(c.ttl)
	return true
}

// ReplayKey 重放防护的一次性键。
func (c *Claims) ReplayKey() string {
	return string(c.RunID) + "/" + string(c.RunAttempt) + "/" + string(c.SHA)
}
