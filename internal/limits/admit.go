package limits

import (
	"github.com/husanpao/llmgate/internal/admit"
)

// The admit engine reads limits, budgets, quota and spend through these small
// interfaces; Service implements them directly so there is exactly one spend
// counter shared by enforcement and the console.

// Limits returns the limits that apply to one request (admit.LimitProvider).
func (s *Service) Limits(keyID, route string) ([]admit.Limit, error) {
	rows, err := s.LimitsFor(keyID, route)
	if err != nil {
		return nil, err
	}
	out := make([]admit.Limit, 0, len(rows))
	for _, l := range rows {
		limit := admit.Limit{}
		switch l.ScopeType {
		case "key":
			limit.Scope = admit.LimitScope{Kind: admit.ScopeKey, KeyID: l.A}
		case "route":
			limit.Scope = admit.LimitScope{Kind: admit.ScopeRoute, Route: l.A}
		default:
			limit.Scope = admit.LimitScope{Kind: admit.ScopeKeyRoute, KeyID: l.A, Route: l.B}
		}
		if l.RPM != nil {
			limit.RPM = int(*l.RPM)
		}
		if l.TPM != nil {
			limit.TPM = int(*l.TPM)
		}
		if l.MaxParallel != nil {
			limit.MaxParallel = int(*l.MaxParallel)
		}
		out = append(out, limit)
	}
	return out, nil
}

// Budget returns one budget rule (admit.BudgetProvider).
func (s *Service) Budget(scope admit.BudgetScope) (admit.BudgetRule, bool, error) {
	scopeType, ok := budgetScopeType(scope.Kind)
	if !ok || scope.ID == "" {
		return admit.BudgetRule{}, false, nil
	}
	b, found, err := s.db.Budget(scopeType, scope.ID)
	if err != nil || !found {
		return admit.BudgetRule{}, false, err
	}
	rule := admit.BudgetRule{MaxUSD: b.MaxUSD}
	switch b.Period {
	case "day":
		rule.Period = admit.PeriodDay
	case "week":
		rule.Period = admit.PeriodWeek
	default:
		rule.Period = admit.PeriodMonth
	}
	return rule, true, nil
}

// Spent reports the request's period spend in micro-USD (admit.SpendStore).
func (s *Service) Spent(scope admit.BudgetScope, period admit.Period, startMS int64) int64 {
	scopeType, ok := budgetScopeType(scope.Kind)
	if !ok {
		return 0
	}
	return s.spend.microAt(scopeType, scope.ID, period.String(), startMS)
}

// AddSpend accumulates spend in micro-USD (admit.SpendStore).
func (s *Service) AddSpend(scope admit.BudgetScope, period admit.Period, startMS, microUSD int64) {
	scopeType, ok := budgetScopeType(scope.Kind)
	if !ok {
		return
	}
	s.spend.addAt(scopeType, scope.ID, period.String(), startMS, microUSD)
}

// SweepBefore drops spend buckets that ended before startMS (admit.SpendStore).
func (s *Service) SweepBefore(startMS int64) { s.spend.sweepBefore(startMS) }

func budgetScopeType(kind admit.BudgetScopeKind) (string, bool) {
	switch kind {
	case admit.BudgetKey:
		return "key", true
	case admit.BudgetUser:
		return "user", true
	case admit.BudgetTag:
		return "tag", true
	default:
		return "", false
	}
}
