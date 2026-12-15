package admit

import (
	"context"
	"sync"
	"testing"
	"time"
)

// testBase 是 2026-01-01 00:15:30 UTC：分钟偏移 30000ms，便于断言 Retry-After。
const testBase = int64(1767225600000 + 15*60000 + 30000)

type fakeClock struct {
	mu  sync.Mutex
	now int64
}

func newFakeClock(now int64) *fakeClock { return &fakeClock{now: now} }

func (c *fakeClock) NowMS() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d int64) {
	c.mu.Lock()
	c.now += d
	c.mu.Unlock()
}

func (c *fakeClock) Set(now int64) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

// sleeper 返回把时间推进的 Sleeper，用于出站速率排队测试。
func (c *fakeClock) sleeper() Sleeper {
	return func(ctx context.Context, d time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		c.Advance(d.Milliseconds())
		return nil
	}
}

func mustGrant(t *testing.T, l *Limiter, ctx context.Context, req *Request) *Grant {
	t.Helper()
	g, rej := l.Admit(ctx, req)
	if rej != nil {
		t.Fatalf("Admit 意外被拒绝: %v", rej)
	}
	return g
}

func wantRejection(t *testing.T, rej *Rejection, reason Reason) *Rejection {
	t.Helper()
	if rej == nil {
		t.Fatalf("期望拒绝（%s），实际通过", reason)
	}
	if rej.Reason != reason {
		t.Fatalf("拒绝原因 = %s，期望 %s", rej.Reason, reason)
	}
	if rej.Status != 429 {
		t.Fatalf("状态码 = %d，期望 429", rej.Status)
	}
	return rej
}

func bucketCount(l *Limiter, scope LimitScope, kind BucketKind, minute int64) int64 {
	return l.counters.Get(BucketKey{Scope: scope, Kind: kind, Minute: minute})
}
