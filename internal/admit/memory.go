package admit

import "sync"

// LimitProvider 返回某 Key × 路由命中的全部限额（lg_limits:limits_for/2）。
// 返回 nil / 空切片表示无限制。实现应返回稳定切片，Admit 期间不修改。
// 读取失败时返回 error：调用方按 fail-open 放行并上报指标（Options.OnStoreError）。
type LimitProvider interface {
	Limits(keyID, route string) ([]Limit, error)
}

// BudgetProvider 返回作用域的预算配置（lg_db:read(lg_budget, Scope)），ok = false 表示未配置。
type BudgetProvider interface {
	Budget(scope BudgetScope) (rule BudgetRule, ok bool, err error)
}

// QuotaProvider 返回凭证套餐额度状态（lg_plan:state/1）；返回 QuotaNormal 表示无约束。
type QuotaProvider interface {
	Quota(credentialID string) (QuotaState, error)
}

// LimitFunc 让函数适配 LimitProvider。
type LimitFunc func(keyID, route string) ([]Limit, error)

// Limits 实现 LimitProvider。
func (f LimitFunc) Limits(keyID, route string) ([]Limit, error) { return f(keyID, route) }

// BudgetFunc 让函数适配 BudgetProvider。
type BudgetFunc func(scope BudgetScope) (BudgetRule, bool, error)

// Budget 实现 BudgetProvider。
func (f BudgetFunc) Budget(scope BudgetScope) (BudgetRule, bool, error) { return f(scope) }

// QuotaFunc 让函数适配 QuotaProvider。
type QuotaFunc func(credentialID string) (QuotaState, error)

// Quota 实现 QuotaProvider。
func (f QuotaFunc) Quota(credentialID string) (QuotaState, error) { return f(credentialID) }

// MemoryLimits 是 LimitProvider 的内存实现（测试 / 单机模式）。
type MemoryLimits struct {
	mu sync.RWMutex
	m  map[LimitScope]Limit
}

// NewMemoryLimits 创建空限额表。
func NewMemoryLimits() *MemoryLimits {
	return &MemoryLimits{m: make(map[LimitScope]Limit)}
}

// Set 写入一条限额（rpm / tpm / max_parallel 全为 0 时等效删除）。
func (m *MemoryLimits) Set(limit Limit) {
	m.mu.Lock()
	m.m[limit.Scope] = limit
	m.mu.Unlock()
}

// Delete 删除一条限额。
func (m *MemoryLimits) Delete(scope LimitScope) {
	m.mu.Lock()
	delete(m.m, scope)
	m.mu.Unlock()
}

// Limits 按 key → route → key_route 的顺序返回命中的限额（lg_limits:limits_for/2）。
func (m *MemoryLimits) Limits(keyID, route string) ([]Limit, error) {
	scopes := [...]LimitScope{
		{Kind: ScopeKey, KeyID: keyID},
		{Kind: ScopeRoute, Route: route},
		{Kind: ScopeKeyRoute, KeyID: keyID, Route: route},
	}
	m.mu.RLock()
	var out []Limit
	for _, sc := range scopes {
		if lim, ok := m.m[sc]; ok {
			out = append(out, lim)
		}
	}
	m.mu.RUnlock()
	return out, nil
}

// MemoryBudgets 是 BudgetProvider 的内存实现。
type MemoryBudgets struct {
	mu sync.RWMutex
	m  map[BudgetScope]BudgetRule
}

// NewMemoryBudgets 创建空预算表。
func NewMemoryBudgets() *MemoryBudgets {
	return &MemoryBudgets{m: make(map[BudgetScope]BudgetRule)}
}

// Set 写入预算配置。
func (m *MemoryBudgets) Set(scope BudgetScope, rule BudgetRule) {
	m.mu.Lock()
	m.m[scope] = rule
	m.mu.Unlock()
}

// Delete 删除预算配置。
func (m *MemoryBudgets) Delete(scope BudgetScope) {
	m.mu.Lock()
	delete(m.m, scope)
	m.mu.Unlock()
}

// Budget 实现 BudgetProvider。
func (m *MemoryBudgets) Budget(scope BudgetScope) (BudgetRule, bool, error) {
	m.mu.RLock()
	rule, ok := m.m[scope]
	m.mu.RUnlock()
	return rule, ok, nil
}
