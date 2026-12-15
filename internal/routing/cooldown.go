package routing

import (
	"sync"
	"time"
)

// Cooldown durations mirror lg_cooldown: a failed target is moved to the end of
// the attempt order for a while, scoped to the credential for quota / balance /
// auth failures and to one {credential, model} otherwise.
const (
	creditCooldown = 30 * time.Minute
	quotaCooldown  = 15 * time.Minute
	authCap        = 10 * time.Minute
	modelCap       = 10 * time.Minute
	retryCap       = time.Hour
)

// Cooldown is the in-memory target cooldown table (lg_cooldown).
type Cooldown struct {
	now func() int64

	mu    sync.RWMutex
	until map[string]entry // "credential\x00model" -> cooldown
}

type entry struct {
	until int64
	kind  string
}

// NewCooldown builds an empty table.
func NewCooldown(now func() int64) *Cooldown {
	if now == nil {
		now = func() int64 { return time.Now().UnixMilli() }
	}
	return &Cooldown{now: now, until: map[string]entry{}}
}

func coolKey(credID, model string) string { return credID + "\x00" + model }

// Mark records a failure. kind drives the scope and the duration; base is
// route_cooldown_ms and retryAfterMs the upstream Retry-After, when present.
func (c *Cooldown) Mark(credID, model, kind string, base, retryAfterMs int64) {
	if base <= 0 {
		base = 10000
	}
	d := time.Duration(base) * time.Millisecond
	key := coolKey(credID, model)
	switch kind {
	case "credit":
		d = creditCooldown
		key = coolKey(credID, "*")
	case "quota":
		d = quotaCooldown
		key = coolKey(credID, "*")
	case "auth":
		d *= 6
		if d > authCap {
			d = authCap
		}
		key = coolKey(credID, "*")
	case "rate_limit":
		d = retryDuration(retryAfterMs, d, retryCap)
	default:
		d = retryDuration(retryAfterMs, d, modelCap)
	}
	until := c.now() + d.Milliseconds()
	c.mu.Lock()
	if until > c.until[key].until {
		c.until[key] = entry{until: until, kind: kind}
	}
	c.mu.Unlock()
}

func retryDuration(retryAfterMs int64, fallback, cap time.Duration) time.Duration {
	if retryAfterMs > 0 {
		d := time.Duration(retryAfterMs) * time.Millisecond
		if d > cap {
			d = cap
		}
		return d
	}
	if fallback > cap {
		return cap
	}
	return fallback
}

// Cooling reports whether the target, or its whole credential, is cooling.
func (c *Cooldown) Cooling(credID, model string) bool {
	now := c.now()
	c.mu.RLock()
	defer c.mu.RUnlock()
	if e, ok := c.until[coolKey(credID, model)]; ok && e.until > now {
		return true
	}
	e, ok := c.until[coolKey(credID, "*")]
	return ok && e.until > now
}

// Succeeded clears the target's own cooldown (a credential-wide one stays).
func (c *Cooldown) Succeeded(credID, model string) {
	c.mu.Lock()
	delete(c.until, coolKey(credID, model))
	c.mu.Unlock()
}

// Info reports the cooldown covering a target (lg_cooldown:info/1).
func (c *Cooldown) Info(credID, model string) map[string]any {
	now := c.now()
	c.mu.RLock()
	defer c.mu.RUnlock()
	best := entry{}
	scope := ""
	for _, k := range []struct {
		key   string
		scope string
	}{{coolKey(credID, model), "target"}, {coolKey(credID, "*"), "credential"}} {
		if e, ok := c.until[k.key]; ok && e.until > now && e.until > best.until {
			best, scope = e, k.scope
		}
	}
	if scope == "" {
		return nil
	}
	return map[string]any{"remaining_ms": best.until - now, "kind": best.kind, "scope": scope}
}

// Reset clears the cooldown of one target and of its credential
// (lg_cooldown:reset/1).
func (c *Cooldown) Reset(credID, model string) {
	c.mu.Lock()
	delete(c.until, coolKey(credID, model))
	delete(c.until, coolKey(credID, "*"))
	c.mu.Unlock()
}

// Clear drops every cooldown (lg_cooldown:clear/0).
func (c *Cooldown) Clear() {
	c.mu.Lock()
	c.until = map[string]entry{}
	c.mu.Unlock()
}

// Sweep drops expired entries; the server calls it periodically.
func (c *Cooldown) Sweep() {
	now := c.now()
	c.mu.Lock()
	for k, e := range c.until {
		if e.until <= now {
			delete(c.until, k)
		}
	}
	c.mu.Unlock()
}
