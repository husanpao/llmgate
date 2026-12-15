// Package limits stores rate limits and spend budgets (lg_limits.erl) and
// tracks period spend for budget enforcement.
package limits

import (
	"encoding/json"
	"time"

	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/sqlite"
	"github.com/husanpao/llmgate/internal/tags"
)

// Scope identifies a limit or budget target. Type selects which field is used.
type Scope struct {
	Type   string
	KeyID  string
	Route  string
	UserID string
	Tag    string
}

// Error is a validation failure whose field the API turns into
// "Missing field: x" / "Invalid field: x".
type Error struct {
	Missing bool
	Field   string
}

func (e *Error) Error() string {
	if e.Missing {
		return "Missing field: " + e.Field
	}
	return "Invalid field: " + e.Field
}

func invalid(field string) error { return &Error{Field: field} }

// ToMap renders the scope in the API shape.
func (s Scope) ToMap() map[string]any {
	switch s.Type {
	case "key":
		return map[string]any{"type": "key", "key_id": s.KeyID}
	case "route":
		return map[string]any{"type": "route", "route": s.Route}
	case "key_route":
		return map[string]any{"type": "key_route", "key_id": s.KeyID, "route": s.Route}
	case "user":
		return map[string]any{"type": "user", "user_id": s.UserID}
	default:
		return map[string]any{"type": "tag", "tag": s.Tag}
	}
}

// ScopeFromMap parses a scope object (lg_limits:scope_from_map/1).
func ScopeFromMap(m map[string]any) (Scope, error) {
	kind, _ := m["type"].(string)
	str := func(key string) (string, bool) {
		v, ok := m[key].(string)
		return v, ok && v != ""
	}
	switch kind {
	case "key":
		if v, ok := str("key_id"); ok {
			return Scope{Type: kind, KeyID: v}, nil
		}
	case "route":
		if v, ok := str("route"); ok {
			return Scope{Type: kind, Route: v}, nil
		}
	case "key_route":
		k, ok1 := str("key_id")
		r, ok2 := str("route")
		if ok1 && ok2 {
			return Scope{Type: kind, KeyID: k, Route: r}, nil
		}
	case "user":
		if v, ok := str("user_id"); ok {
			return Scope{Type: kind, UserID: v}, nil
		}
	case "tag":
		v, ok := str("tag")
		if !ok {
			break
		}
		if normalized := tags.Normalize([]string{v}); len(normalized) == 1 && normalized[0] == v {
			return Scope{Type: kind, Tag: v}, nil
		}
		return Scope{}, invalid("scope.tag")
	}
	return Scope{}, invalid("scope")
}

// Service owns the limit and budget tables plus the in-memory spend counters.
type Service struct {
	db    *sqlite.DB
	spend *Spend
}

// New builds the service and rebuilds period spend from the usage counters.
func New(db *sqlite.DB) *Service {
	s := &Service{db: db, spend: NewSpend()}
	if db != nil {
		_ = s.spend.Rebuild(db)
	}
	return s
}

// Spend exposes the spend tracker.
func (s *Service) Spend() *Spend { return s.spend }

// LimitsFor returns the limits that apply to one request.
func (s *Service) LimitsFor(keyID, route string) ([]store.Limit, error) {
	if s.db == nil {
		return nil, nil
	}
	return s.db.LimitsFor(keyID, route)
}

// ListLimits returns every limit in API shape.
func (s *Service) ListLimits() ([]map[string]any, error) {
	rows, err := s.db.ListLimits()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, l := range rows {
		out = append(out, limitToMap(l))
	}
	return out, nil
}

// SetLimit upserts a limit. All three metrics null deletes the entry, which is
// reported as deleted=true (lg_limits:set_limit/2).
func (s *Service) SetLimit(scope Scope, p map[string]any) (map[string]any, bool, error) {
	rpm, err := posOrNull("rpm", p)
	if err != nil {
		return nil, false, err
	}
	tpm, err := posOrNull("tpm", p)
	if err != nil {
		return nil, false, err
	}
	parallel, err := posOrNull("max_parallel", p)
	if err != nil {
		return nil, false, err
	}
	if rpm == nil && tpm == nil && parallel == nil {
		if err := s.DeleteLimit(scope); err != nil {
			return nil, false, err
		}
		return nil, true, nil
	}
	l := store.Limit{
		ScopeType: scope.Type, A: scopeA(scope), B: scopeB(scope),
		RPM: rpm, TPM: tpm, MaxParallel: parallel, UpdatedAt: nowMS(),
	}
	if err := s.db.SetLimit(l); err != nil {
		return nil, false, err
	}
	return limitToMap(l), false, nil
}

// DeleteLimit removes one scope.
func (s *Service) DeleteLimit(scope Scope) error {
	return s.db.DeleteLimit(scope.Type, scopeA(scope), scopeB(scope))
}

// LimitFields returns the limit metrics embedded in key/route list items.
func (s *Service) LimitFields(scope Scope) (map[string]any, bool, error) {
	l, ok, err := s.db.Limit(scope.Type, scopeA(scope), scopeB(scope))
	if err != nil || !ok {
		return nil, false, err
	}
	return map[string]any{
		"rpm": l.RPM, "tpm": l.TPM, "max_parallel": l.MaxParallel,
	}, true, nil
}

// KeyLimits lists the per-key exceptions of one route.
func (s *Service) KeyLimits(route string) ([]map[string]any, error) {
	rows, err := s.db.ListLimits()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, l := range rows {
		if l.ScopeType == "key_route" && l.B == route {
			out = append(out, map[string]any{
				"key_id": l.A, "rpm": l.RPM, "tpm": l.TPM, "max_parallel": l.MaxParallel,
			})
		}
	}
	return out, nil
}

// SetBudget upserts a budget; max_usd null deletes it (deleted=true).
func (s *Service) SetBudget(scope Scope, p map[string]any) (map[string]any, bool, error) {
	if raw, ok := p["max_usd"]; ok && raw == nil {
		return nil, true, s.db.DeleteBudget(scope.Type, scopeA(scope))
	}
	period := "month"
	if raw, ok := p["period"]; ok {
		str, ok := raw.(string)
		if !ok || (str != "day" && str != "week" && str != "month") {
			return nil, false, invalid("period")
		}
		period = str
	}
	max, ok := number(p["max_usd"])
	if !ok || max < 0 {
		return nil, false, invalid("max_usd")
	}
	b := store.Budget{ScopeType: scope.Type, A: scopeA(scope), Period: period, MaxUSD: max, UpdatedAt: nowMS()}
	if err := s.db.SetBudget(b); err != nil {
		return nil, false, err
	}
	return s.budgetStatus(b), false, nil
}

// ListBudgets returns every budget with its current status.
func (s *Service) ListBudgets() ([]map[string]any, error) {
	rows, err := s.db.ListBudgets()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, b := range rows {
		out = append(out, s.budgetStatus(b))
	}
	return out, nil
}

// BudgetStatus reports period spend for a scope, or nil when unset.
func (s *Service) BudgetStatus(scope Scope) (map[string]any, bool, error) {
	b, ok, err := s.db.Budget(scope.Type, scopeA(scope))
	if err != nil || !ok {
		return nil, false, err
	}
	return s.budgetStatus(b), true, nil
}

func (s *Service) budgetStatus(b store.Budget) map[string]any {
	now := nowMS()
	return map[string]any{
		"scope": budgetScope(b).ToMap(), "period": b.Period, "max_usd": b.MaxUSD,
		"status": map[string]any{
			"period": b.Period, "max_usd": b.MaxUSD,
			"spent_usd": s.spend.Spent(b.ScopeType, b.A, b.Period, now),
			"resets_at": PeriodEnd(b.Period, now),
		},
		"updated_at": b.UpdatedAt,
	}
}

// OverBudget reports the first exceeded budget scope and its reset time
// (lg_budget:check/2).
func (s *Service) OverBudget(keyID, userID string, keyTags []string) (Scope, int64, bool, error) {
	type target struct{ scopeType, id string }
	targets := []target{{"key", keyID}}
	if userID != "" {
		targets = append(targets, target{"user", userID})
	}
	for _, tag := range keyTags {
		targets = append(targets, target{"tag", tag})
	}
	now := nowMS()
	for _, t := range targets {
		if t.id == "" {
			continue
		}
		b, ok, err := s.db.Budget(t.scopeType, t.id)
		if err != nil {
			return Scope{}, 0, false, err
		}
		if !ok {
			continue
		}
		if s.spend.SpentMicro(b.ScopeType, b.A, b.Period, now) >= micro(b.MaxUSD) {
			return budgetScope(b), PeriodEnd(b.Period, now), true, nil
		}
	}
	return Scope{}, 0, false, nil
}

// budgetScope converts a stored budget into its scope.
func budgetScope(b store.Budget) Scope {
	switch b.ScopeType {
	case "key":
		return Scope{Type: "key", KeyID: b.A}
	case "user":
		return Scope{Type: "user", UserID: b.A}
	default:
		return Scope{Type: "tag", Tag: b.A}
	}
}

// PurgeKey removes limits and budgets of a deleted key.
func (s *Service) PurgeKey(id string) error { return s.db.PurgeKeyLimits(id) }

// PurgeRoute removes limits of a deleted route.
func (s *Service) PurgeRoute(name string) error { return s.db.PurgeRouteLimits(name) }

// PurgeUser removes the budget of a deleted user.
func (s *Service) PurgeUser(id string) error { return s.db.PurgeUserBudget(id) }

func limitToMap(l store.Limit) map[string]any {
	scope := Scope{Type: l.ScopeType, KeyID: l.A, Route: l.A}
	if l.ScopeType == "key_route" {
		scope = Scope{Type: l.ScopeType, KeyID: l.A, Route: l.B}
	}
	return map[string]any{
		"scope": scope.ToMap(), "rpm": l.RPM, "tpm": l.TPM,
		"max_parallel": l.MaxParallel, "updated_at": l.UpdatedAt,
	}
}

func scopeA(s Scope) string {
	switch s.Type {
	case "key", "key_route":
		return s.KeyID
	case "route":
		return s.Route
	case "user":
		return s.UserID
	default:
		return s.Tag
	}
}

func scopeB(s Scope) string {
	if s.Type == "key_route" {
		return s.Route
	}
	return ""
}

func posOrNull(key string, p map[string]any) (*int64, error) {
	raw, ok := p[key]
	if !ok || raw == nil {
		return nil, nil
	}
	n, ok := number(raw)
	if !ok || n <= 0 {
		return nil, invalid(key)
	}
	v := int64(n)
	if float64(v) != n {
		return nil, invalid(key)
	}
	return &v, nil
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func micro(usd float64) int64 { return int64(usd*1e6 + 0.5) }

func nowMS() int64 { return time.Now().UnixMilli() }

// PeriodStart is the UTC start of the period containing ms (lg_budget).
func PeriodStart(period string, ms int64) int64 {
	switch period {
	case "day":
		return ms - mod(ms, 86400000)
	case "week":
		day := ms / 86400000
		return (day - mod(day+3, 7)) * 86400000
	default:
		t := time.UnixMilli(ms).UTC()
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	}
}

// PeriodEnd is the UTC end of the period containing ms.
func PeriodEnd(period string, ms int64) int64 {
	switch period {
	case "day":
		return PeriodStart("day", ms) + 86400000
	case "week":
		return PeriodStart("week", ms) + 7*86400000
	default:
		t := time.UnixMilli(ms).UTC()
		return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	}
}

func mod(a, b int64) int64 {
	r := a % b
	if r < 0 {
		r += b
	}
	return r
}
