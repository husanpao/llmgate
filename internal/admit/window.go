package admit

import (
	"math"
	"sync"
)

const (
	minuteMS = int64(60000)
	dayMS    = int64(86400000)
)

// BucketKind 区分同一分钟桶的三种计数。
type BucketKind uint8

const (
	// BucketRPM 请求数。
	BucketRPM BucketKind = iota + 1
	// BucketTPM token 数（预扣 + 回补）。
	BucketTPM
	// BucketOut 出站请求数（按 {凭证, 上游模型}）。
	BucketOut
)

// BucketKey 是分钟桶的键。
//
// Scope 是可比较的结构体，省去热路径上的字符串拼接：
//   - RPM / TPM：Scope 为限额作用域；
//   - 出站速率：Scope.Kind = ScopeTarget，KeyID = 凭证，Route = 上游模型。
type BucketKey struct {
	Scope  LimitScope
	Kind   BucketKind
	Minute int64
}

// CounterStore 是分钟桶计数器，对应 ETS 表 lg_limiter_rate / lg_out_rate_win。
//
// 所有方法必须并发安全；Add 返回累加后的值。
type CounterStore interface {
	Add(k BucketKey, delta int64) int64
	Get(k BucketKey) int64
	// SweepBefore 删除 Minute < before 的桶（lg_limiter / lg_out_rate 的 60s 清扫）。
	SweepBefore(before int64)
	// DeleteScope 删除该作用域的全部桶（lg_out_rate:reset/1）。
	DeleteScope(scope LimitScope)
	// DeleteCredential 删除某凭证全部出站目标的桶（lg_out_rate:reset_credential/1）。
	DeleteCredential(credentialID string)
}

const counterShards = 32

// MemoryCounters 是 CounterStore 的分片内存实现。
type MemoryCounters struct {
	shards [counterShards]counterShard
}

type counterShard struct {
	mu sync.RWMutex
	m  map[BucketKey]int64
}

// NewMemoryCounters 创建空的内存计数器。
func NewMemoryCounters() *MemoryCounters {
	c := &MemoryCounters{}
	for i := range c.shards {
		c.shards[i].m = make(map[BucketKey]int64)
	}
	return c
}

// Add 原子累加并返回累加后的值。
func (c *MemoryCounters) Add(k BucketKey, delta int64) int64 {
	s := &c.shards[bucketShard(k)]
	s.mu.Lock()
	v := s.m[k] + delta
	s.m[k] = v
	s.mu.Unlock()
	return v
}

// Get 读取当前值，不存在时为 0。
func (c *MemoryCounters) Get(k BucketKey) int64 {
	s := &c.shards[bucketShard(k)]
	s.mu.RLock()
	v := s.m[k]
	s.mu.RUnlock()
	return v
}

// SweepBefore 删除 Minute < before 的桶。
func (c *MemoryCounters) SweepBefore(before int64) {
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		for k := range s.m {
			if k.Minute < before {
				delete(s.m, k)
			}
		}
		s.mu.Unlock()
	}
}

// DeleteScope 删除该作用域的全部桶。
func (c *MemoryCounters) DeleteScope(scope LimitScope) {
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		for k := range s.m {
			if k.Scope == scope {
				delete(s.m, k)
			}
		}
		s.mu.Unlock()
	}
}

// DeleteCredential 删除该凭证全部出站目标的桶。
func (c *MemoryCounters) DeleteCredential(credentialID string) {
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		for k := range s.m {
			if k.Scope.Kind == ScopeTarget && k.Scope.KeyID == credentialID {
				delete(s.m, k)
			}
		}
		s.mu.Unlock()
	}
}

// FNV-1a：只用作用域名与分钟做分片，避免每次 map 访问再取随机种子。
func bucketShard(k BucketKey) uint32 {
	const (
		offset = 2166136261
		prime  = 16777619
	)
	h := uint32(offset)
	for i := 0; i < len(k.Scope.KeyID); i++ {
		h = (h ^ uint32(k.Scope.KeyID[i])) * prime
	}
	for i := 0; i < len(k.Scope.Route); i++ {
		h = (h ^ uint32(k.Scope.Route[i])) * prime
	}
	h = (h ^ uint32(k.Scope.Kind)) * prime
	h = (h ^ uint32(k.Kind)) * prime
	h = (h ^ uint32(k.Minute)) * prime
	h ^= h >> 16
	return h % counterShards
}

func minuteOf(nowMS int64) int64 { return nowMS / minuteMS }

func elapsedFraction(nowMS int64) float64 {
	return float64(nowMS%minuteMS) / float64(minuteMS)
}

// windowValue 是 lg_limiter:rate/3 与 lg_out_rate:rate/1 的滑动窗口近似：
//
//	上一分钟计数 × (1 - 本分钟已过比例) + 本分钟计数
func windowValue(c CounterStore, scope LimitScope, kind BucketKind, nowMS int64) float64 {
	m := minuteOf(nowMS)
	prev := c.Get(BucketKey{Scope: scope, Kind: kind, Minute: m - 1})
	cur := c.Get(BucketKey{Scope: scope, Kind: kind, Minute: m})
	return float64(prev)*(1-elapsedFraction(nowMS)) + float64(cur)
}

// roundedWindowValue 对应 lg_out_rate:rate/1 末尾的 round/1。
func roundedWindowValue(c CounterStore, scope LimitScope, kind BucketKind, nowMS int64) int {
	return int(math.Round(windowValue(c, scope, kind, nowMS)))
}

// retryToNextMinute 是 60000 - Now rem 60000：窗口滚动前剩余的毫秒数。
func retryToNextMinute(nowMS int64) int64 {
	return minuteMS - nowMS%minuteMS
}
