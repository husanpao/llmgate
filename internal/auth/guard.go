package auth

import (
	"strings"
	"sync"
)

const (
	guardWindowMS  = int64(60000)
	guardThreshold = 3
	guardBaseMS    = int64(1000)
	guardMaxMS     = int64(15 * 60000)
)

type guardEntry struct {
	count int
	since int64
	until int64
}

// Guard throttles console login failures per username and source IP. State is
// in memory only: restarting clears it and no source IP is ever persisted.
type Guard struct {
	mu      sync.Mutex
	entries map[string]*guardEntry
	now     func() int64
}

func newGuard(now func() int64) *Guard {
	return &Guard{entries: map[string]*guardEntry{}, now: now}
}

func guardKey(username, ip string) string {
	return strings.ToLower(username) + "|" + ip
}

// Check reports whether the caller is in cooldown, and for how many seconds.
func (g *Guard) Check(username, ip string) (int, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := guardKey(username, ip)
	e, ok := g.entries[key]
	if !ok {
		return 0, false
	}
	now := g.now()
	if e.until > now {
		return retryAfter(e.until - now), true
	}
	if now >= e.since+guardWindowMS {
		delete(g.entries, key)
	}
	return 0, false
}

// Failure records a failed attempt and returns the cooldown that now applies.
func (g *Guard) Failure(username, ip string) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := guardKey(username, ip)
	now := g.now()
	count := 0
	if e, ok := g.entries[key]; ok {
		if now < e.since+guardWindowMS {
			count = e.count
		}
	}
	count++
	var cooldown int64
	if count >= guardThreshold {
		cooldown = guardBaseMS << (count - guardThreshold)
		if cooldown > guardMaxMS {
			cooldown = guardMaxMS
		}
	}
	g.entries[key] = &guardEntry{count: count, since: now, until: now + cooldown}
	return cooldown
}

// Success clears the counter for the username / IP pair.
func (g *Guard) Success(username, ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.entries, guardKey(username, ip))
}

// Count reports the failures recorded inside the current window.
func (g *Guard) Count(username, ip string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	e, ok := g.entries[guardKey(username, ip)]
	if !ok || g.now() >= e.since+guardWindowMS {
		return 0
	}
	return e.count
}

// Reset drops all state (tests).
func (g *Guard) Reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.entries = map[string]*guardEntry{}
}

// Sweep drops entries whose window has passed and whose cooldown has expired.
func (g *Guard) Sweep() {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for key, e := range g.entries {
		if now >= e.since+guardWindowMS && e.until <= now {
			delete(g.entries, key)
		}
	}
}

func retryAfter(ms int64) int {
	secs := int((ms + 999) / 1000)
	if secs < 1 {
		return 1
	}
	return secs
}
