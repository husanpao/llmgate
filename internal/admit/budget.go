package admit

import (
	"math"
	"sync"
	"time"
)

// Period 是预算周期，对应 #lg_budget.period（UTC 自然周期）。
type Period uint8

const (
	// PeriodDay 从 UTC 00:00 起算。
	PeriodDay Period = iota + 1
	// PeriodWeek 从周一 00:00 起算。
	PeriodWeek
	// PeriodMonth 从当月 1 日 00:00 起算。
	PeriodMonth
)

// String 返回 day / week / month。
func (p Period) String() string {
	switch p {
	case PeriodDay:
		return "day"
	case PeriodWeek:
		return "week"
	case PeriodMonth:
		return "month"
	default:
		return "unknown"
	}
}

// BudgetRule 是一条预算配置，对应 #lg_budget{}。
type BudgetRule struct {
	Period Period
	MaxUSD float64
}

// PeriodStart 返回给定毫秒时刻所在周期的起点（lg_budget:period_start/2）。
func PeriodStart(p Period, ms int64) int64 {
	switch p {
	case PeriodDay:
		return ms - ms%dayMS
	case PeriodWeek:
		// 1970-01-01 是周四：(Day+3) rem 7 为距周一的天数
		day := ms / dayMS
		return (day - (day+3)%7) * dayMS
	case PeriodMonth:
		t := time.UnixMilli(ms).UTC()
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	default:
		return ms
	}
}

// PeriodEnd 返回给定毫秒时刻所在周期的结束时刻（下个周期起点，lg_budget:period_end/2）。
func PeriodEnd(p Period, ms int64) int64 {
	switch p {
	case PeriodDay:
		return PeriodStart(p, ms) + dayMS
	case PeriodWeek:
		return PeriodStart(p, ms) + 7*dayMS
	case PeriodMonth:
		t := time.UnixMilli(ms).UTC()
		return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	default:
		return ms
	}
}

// SpendKey 是花费计数的键：作用域 × 周期 × 周期起点。
type SpendKey struct {
	Scope   BudgetScope
	Period  Period
	StartMS int64
}

// SpendStore 是本期花费计数，对应 ETS 表 lg_budget_spend（单位：微美元）。
type SpendStore interface {
	Spent(scope BudgetScope, period Period, startMS int64) int64
	AddSpend(scope BudgetScope, period Period, startMS, microUSD int64)
	SweepBefore(startMS int64)
}

// MemorySpends 是 SpendStore 的分片内存实现。
type MemorySpends struct {
	shards [counterShards]spendShard
}

type spendShard struct {
	mu sync.RWMutex
	m  map[SpendKey]int64
}

// NewMemorySpends 创建空的花费计数。
func NewMemorySpends() *MemorySpends {
	s := &MemorySpends{}
	for i := range s.shards {
		s.shards[i].m = make(map[SpendKey]int64)
	}
	return s
}

// Spent 返回本期已花费（微美元）。
func (s *MemorySpends) Spent(scope BudgetScope, period Period, startMS int64) int64 {
	sh := &s.shards[spendShardIndex(scope, startMS)]
	sh.mu.RLock()
	v := sh.m[SpendKey{Scope: scope, Period: period, StartMS: startMS}]
	sh.mu.RUnlock()
	return v
}

// AddSpend 累加本期花费（微美元）。
func (s *MemorySpends) AddSpend(scope BudgetScope, period Period, startMS, microUSD int64) {
	sh := &s.shards[spendShardIndex(scope, startMS)]
	k := SpendKey{Scope: scope, Period: period, StartMS: startMS}
	sh.mu.Lock()
	sh.m[k] += microUSD
	sh.mu.Unlock()
}

// SweepBefore 删除周期起点早于 cutoff 的计数（lg_budget 每小时清扫 40 天前的数据）。
func (s *MemorySpends) SweepBefore(cutoff int64) {
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		for k := range sh.m {
			if k.StartMS < cutoff {
				delete(sh.m, k)
			}
		}
		sh.mu.Unlock()
	}
}

func spendShardIndex(scope BudgetScope, startMS int64) uint32 {
	const (
		offset = 2166136261
		prime  = 16777619
	)
	h := uint32(offset)
	for i := 0; i < len(scope.ID); i++ {
		h = (h ^ uint32(scope.ID[i])) * prime
	}
	h = (h ^ uint32(scope.Kind)) * prime
	h = (h ^ uint32(startMS)) * prime
	h ^= h >> 16
	return h % counterShards
}

// checkBudget 对应 lg_budget:check/2：按 key → user → tag 顺序检查命中的预算。
func (l *Limiter) checkBudget(keyID, userID string, tags []string, nowMS int64) *Rejection {
	if l.budgets == nil {
		return nil
	}
	if rej := l.checkBudgetScope(BudgetScope{Kind: BudgetKey, ID: keyID}, nowMS); rej != nil {
		return rej
	}
	if userID != "" {
		if rej := l.checkBudgetScope(BudgetScope{Kind: BudgetUser, ID: userID}, nowMS); rej != nil {
			return rej
		}
	}
	for _, tag := range tags {
		if rej := l.checkBudgetScope(BudgetScope{Kind: BudgetTag, ID: tag}, nowMS); rej != nil {
			return rej
		}
	}
	return nil
}

func (l *Limiter) checkBudgetScope(scope BudgetScope, nowMS int64) *Rejection {
	rule, ok, err := l.budgets.Budget(scope)
	if err != nil {
		// fail-open：读取失败等同于未配置，错误由 OnStoreError 上报
		l.storeError("budget", err)
		return nil
	}
	if !ok {
		return nil
	}
	spent := l.spends.Spent(scope, rule.Period, PeriodStart(rule.Period, nowMS))
	if float64(spent) >= rule.MaxUSD*1.0e6 {
		return budgetRejection(scope, PeriodEnd(rule.Period, nowMS)-nowMS)
	}
	return nil
}

// AddSpend 在请求结束后累计花费（lg_budget:add/4），同时记入日 / 周 / 月三个周期。
func (l *Limiter) AddSpend(keyID, userID string, tags []string, costUSD float64) {
	l.AddSpendAt(keyID, userID, tags, costUSD, l.clock.NowMS())
}

// AddSpendAt 按指定时刻累计花费；用于从用量历史重建（lg_budget:rebuild/0）。
func (l *Limiter) AddSpendAt(keyID, userID string, tags []string, costUSD float64, atMS int64) {
	if costUSD <= 0 || l.spends == nil {
		return
	}
	micro := int64(math.Round(costUSD * 1.0e6))
	for _, p := range [...]Period{PeriodDay, PeriodWeek, PeriodMonth} {
		start := PeriodStart(p, atMS)
		if keyID != "" {
			l.spends.AddSpend(BudgetScope{Kind: BudgetKey, ID: keyID}, p, start, micro)
		}
		if userID != "" {
			l.spends.AddSpend(BudgetScope{Kind: BudgetUser, ID: userID}, p, start, micro)
		}
		for _, tag := range tags {
			l.spends.AddSpend(BudgetScope{Kind: BudgetTag, ID: tag}, p, start, micro)
		}
	}
}

// Spent 返回作用域在指定周期的已花费美元数（lg_budget:spent/2）。
func (l *Limiter) Spent(scope BudgetScope, period Period) float64 {
	if l.spends == nil {
		return 0
	}
	start := PeriodStart(period, l.clock.NowMS())
	return float64(l.spends.Spent(scope, period, start)) / 1.0e6
}
