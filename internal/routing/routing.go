// Package routing turns the stored route table into an ordered candidate list:
// model visibility for /v1/models, name resolution (route, alias, wildcard) and
// the attempt order (priority groups, strategy, nesting, fallbacks), like
// lg_router_plan. It never calls upstream and never mutates the table.
package routing

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/husanpao/llmgate/internal/route"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// MaxNesting is the deepest target nesting the reference accepts.
const MaxNesting = 3

// Resolution errors the gateway maps to its error envelope.
var (
	ErrRouteNotFound  = errors.New("route not found")
	ErrRouteForbidden = errors.New("route forbidden")
)

// Resolution is one matched route. Rest is the part after a wildcard prefix and
// is substituted for the "*" upstream model.
type Resolution struct {
	Route    route.Route
	Rest     string
	Wildcard bool
}

// Candidate is one upstream the request may be sent to.
type Candidate struct {
	Route         string
	Credential    store.Credential
	UpstreamModel string
	ModelRef      []string
}

// Key is the dedupe key: one {credential, upstream model} is tried once.
func (c Candidate) Key() string { return c.Credential.ID + "\x00" + c.UpstreamModel }

type wildcard struct {
	prefix string
	route  string
}

type snapshot struct {
	routes    map[string]route.Route
	aliases   map[string]string
	wildcards []wildcard // longest prefix first
	creds     map[string]store.Credential
}

// Table is the in-memory view of the route and credential tables. The console
// API invalidates it after a write, so new routes are visible immediately.
type Table struct {
	db  *sqlite.DB
	cd  *Cooldown
	aff *affinityTable

	mu        sync.Mutex
	snap      *snapshot
	planState func(credID string) (kind string, resetAt *int64)
	affUsable func(Candidate) string
	liveStats func(credID, model string) (inflight, queued, answering int)
}

// NewTable builds an empty table; the first lookup loads it.
func NewTable(db *sqlite.DB) *Table {
	return &Table{
		db:  db,
		cd:  NewCooldown(func() int64 { return time.Now().UnixMilli() }),
		aff: newAffinityTable(),
	}
}

// SetLiveStats installs the callback the console's live target rows use for the
// per-target concurrency counters and the number of in-flight answers.
func (t *Table) SetLiveStats(fn func(credID, model string) (inflight, queued, answering int)) {
	t.mu.Lock()
	t.liveStats = fn
	t.mu.Unlock()
}

// Cooldown exposes the target cooldown table (README: lg_cooldown).
func (t *Table) Cooldown() *Cooldown { return t.cd }

// SetPlanState installs the subscription quota hook: kind is normal, reserve or
// exhausted (lg_plan:state/1).
func (t *Table) SetPlanState(fn func(credID string) (string, *int64)) {
	t.mu.Lock()
	t.planState = fn
	t.mu.Unlock()
}

// Credential returns one stored credential.
func (t *Table) Credential(id string) (store.Credential, bool) {
	s, err := t.view()
	if err != nil {
		return store.Credential{}, false
	}
	c, ok := s.creds[id]
	return c, ok
}

// Routes lists every stored route.
func (t *Table) Routes() []route.Route {
	s, err := t.view()
	if err != nil {
		return nil
	}
	out := make([]route.Route, 0, len(s.routes))
	for _, r := range s.routes {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Invalidate drops the cached snapshot; the next request reloads it.
func (t *Table) Invalidate() {
	t.mu.Lock()
	t.snap = nil
	t.mu.Unlock()
}

func (t *Table) view() (*snapshot, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.snap != nil {
		return t.snap, nil
	}
	s, err := t.load()
	if err != nil {
		return nil, err
	}
	t.snap = s
	return s, nil
}

func (t *Table) load() (*snapshot, error) {
	rows, err := t.db.RouteRows()
	if err != nil {
		return nil, err
	}
	owners, err := t.db.RouteAliasOwners()
	if err != nil {
		return nil, err
	}
	creds, err := t.db.ListCredentials()
	if err != nil {
		return nil, err
	}
	s := &snapshot{
		routes:  make(map[string]route.Route, len(rows)),
		aliases: make(map[string]string, len(owners)),
		creds:   make(map[string]store.Credential, len(creds)),
	}
	for _, c := range creds {
		s.creds[c.ID] = c
	}
	for _, row := range rows {
		r, err := decodeRoute(row)
		if err != nil {
			return nil, err
		}
		s.routes[r.Name] = r
		if len(r.Aliases) > 0 {
			for _, a := range r.Aliases {
				s.aliases[a] = r.Name
			}
		}
	}
	for owner, aliases := range owners {
		r, ok := s.routes[owner]
		if !ok {
			continue
		}
		r.Aliases = aliases
		s.routes[owner] = r
		for _, alias := range aliases {
			s.aliases[alias] = owner
		}
	}
	for name := range s.routes {
		if route.IsWildcard(name) {
			s.wildcards = append(s.wildcards, wildcard{prefix: strings.TrimSuffix(name, "*"), route: name})
		}
	}
	sort.Slice(s.wildcards, func(i, j int) bool {
		if len(s.wildcards[i].prefix) != len(s.wildcards[j].prefix) {
			return len(s.wildcards[i].prefix) > len(s.wildcards[j].prefix)
		}
		return s.wildcards[i].route < s.wildcards[j].route
	})
	return s, nil
}

func decodeRoute(row sqlite.RouteRow) (route.Route, error) {
	r := route.Route{
		Name:      row.Name,
		Access:    route.DecodeAccess([]byte(row.Access)),
		Options:   map[string]any{},
		Enabled:   row.Enabled,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
	}
	if row.Targets != "" {
		if err := json.Unmarshal([]byte(row.Targets), &r.Targets); err != nil {
			return route.Route{}, err
		}
	}
	if row.Fallbacks != "" {
		if err := json.Unmarshal([]byte(row.Fallbacks), &r.Fallbacks); err != nil {
			return route.Route{}, err
		}
	}
	if row.Options != "" {
		if err := json.Unmarshal([]byte(row.Options), &r.Options); err != nil {
			return route.Route{}, err
		}
	}
	if r.Aliases == nil {
		r.Aliases = []string{}
	}
	return r, nil
}

// Resolve matches a requested model name: route name, then alias, then the
// longest wildcard prefix, and checks the key's visibility.
func (t *Table) Resolve(key store.APIKey, name string) (Resolution, error) {
	s, err := t.view()
	if err != nil {
		return Resolution{}, err
	}
	if r, ok := s.routes[name]; ok && r.Enabled {
		if !allowed(key, r) {
			return Resolution{}, ErrRouteForbidden
		}
		return Resolution{Route: r}, nil
	}
	if routeName, ok := s.aliases[name]; ok {
		if r, ok := s.routes[routeName]; ok && r.Enabled {
			if !allowed(key, r) {
				return Resolution{}, ErrRouteForbidden
			}
			return Resolution{Route: r}, nil
		}
	}
	for _, w := range s.wildcards {
		if len(name) <= len(w.prefix) || !strings.HasPrefix(name, w.prefix) {
			continue
		}
		r, ok := s.routes[w.route]
		if !ok || !r.Enabled {
			continue
		}
		if !allowed(key, r) {
			return Resolution{}, ErrRouteForbidden
		}
		return Resolution{Route: r, Rest: name[len(w.prefix):], Wildcard: true}, nil
	}
	return Resolution{}, ErrRouteNotFound
}

// Match resolves a model name without visibility filtering (lg_routes:match/1),
// used by capabilities and the live console.
func (t *Table) Match(name string) (route.Route, string, bool) {
	s, err := t.view()
	if err != nil {
		return route.Route{}, "", false
	}
	if r, ok := s.routes[name]; ok && r.Enabled {
		return r, "", true
	}
	if routeName, ok := s.aliases[name]; ok {
		if r, ok := s.routes[routeName]; ok && r.Enabled {
			return r, "", true
		}
	}
	for _, w := range s.wildcards {
		if len(name) <= len(w.prefix) || !strings.HasPrefix(name, w.prefix) {
			continue
		}
		if r, ok := s.routes[w.route]; ok && r.Enabled {
			return r, name[len(w.prefix):], true
		}
	}
	return route.Route{}, "", false
}

// allowed mirrors lg_router_plan:allowed/2.
func allowed(key store.APIKey, r route.Route) bool {
	if key.Unrestricted {
		return true
	}
	if !key.AllRoutes {
		found := false
		for _, n := range key.AllowedRoutes {
			if n == r.Name {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	switch access := r.Access.(type) {
	case string:
		return access == "all"
	case []string:
		for _, id := range access {
			if id == key.ID {
				return true
			}
		}
		return false
	case []any:
		for _, item := range access {
			if id, ok := item.(string); ok && id == key.ID {
				return true
			}
		}
		return false
	default:
		return true
	}
}

// Models lists the model names a key may call (lg_router_plan:models/1). A
// wildcard route without a model catalog contributes its own name.
func (t *Table) Models(key store.APIKey) ([]string, error) {
	s, err := t.view()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for name, r := range s.routes {
		if !r.Enabled || !allowed(key, r) || !serviceable(s, r) {
			continue
		}
		names := []string{name}
		names = append(names, r.Aliases...)
		for _, n := range names {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// serviceable is lg_router_plan:expand/1: a route whose direct targets all
// point at disabled credentials cannot serve and is hidden from /v1/models.
func serviceable(s *snapshot, r route.Route) bool {
	direct := 0
	for _, tgt := range r.Targets {
		if tgt.Route != "" {
			continue
		}
		direct++
		if cred, ok := s.creds[tgt.Credential]; ok && cred.Enabled {
			return true
		}
	}
	return direct == 0
}

// Route returns the stored route by name (used by /v1/models for created_at).
func (t *Table) Route(name string) (route.Route, bool) {
	s, err := t.view()
	if err != nil {
		return route.Route{}, false
	}
	r, ok := s.routes[name]
	return r, ok
}

// Plan expands the resolution into the attempt order: own targets grouped by
// priority and ordered by strategy, then the fallbacks one level deep, nested
// routes inline, capped at route_max_attempts.
func (t *Table) Plan(res Resolution, maxAttempts int, strategy string) ([]Candidate, error) {
	s, err := t.view()
	if err != nil {
		return nil, err
	}
	return t.planRoute(s, res.Route, res.Rest, maxAttempts), nil
}

// PlanWithRule applies a matched rule to the plan: a "use" rule puts that
// route's candidates first (the matched route follows), a "skip" rule drops
// candidates by credential id or nested route name
// (lg_router:apply_rule/6).
func (t *Table) PlanWithRule(res Resolution, decision RuleDecision, maxAttempts int) ([]Candidate, error) {
	s, err := t.view()
	if err != nil {
		return nil, err
	}
	base := t.planRoute(s, res.Route, res.Rest, maxAttempts)
	if !decision.Matched {
		return base, nil
	}
	if decision.Use != "" && decision.Use != res.Route.Name {
		if r2, ok := s.routes[decision.Use]; ok && r2.Enabled {
			first := t.planRoute(s, r2, res.Rest, maxAttempts)
			if len(first) > 0 {
				base = dedupe(append(first, base...))
				if maxAttempts > 0 && len(base) > maxAttempts {
					base = base[:maxAttempts]
				}
			}
		}
	}
	if len(decision.Skip) > 0 {
		kept := make([]Candidate, 0, len(base))
		for _, cand := range base {
			if !containsString(decision.Skip, cand.Credential.ID) &&
				!containsString(decision.Skip, cand.Route) {
				kept = append(kept, cand)
			}
		}
		// A skip rule that drops every candidate keeps the original order so the
		// request still has a chance to succeed (lg_router:apply_rule/6).
		if len(kept) > 0 {
			base = kept
		}
	}
	return base, nil
}

// planRoute builds one route's ordered candidates with its fallbacks.
func (t *Table) planRoute(s *snapshot, r route.Route, rest string, maxAttempts int) []Candidate {
	own := t.tiered(s, r, rest, 0, map[string]bool{r.Name: true})
	all := own
	for _, fb := range r.Fallbacks {
		fr, ok := s.routes[fb]
		if !ok || !fr.Enabled {
			continue
		}
		all = append(all, t.tiered(s, fr, rest, 0, map[string]bool{r.Name: true, fb: true})...)
	}
	all = dedupe(all)
	// Plan quota exhausted targets cannot serve; normal targets come before
	// reserve, cooling or both (lg_router_plan:tier/2, tier_rank/1).
	kept := all[:0]
	for _, cand := range all {
		if t.tier(cand) != tierExhausted {
			kept = append(kept, cand)
		}
	}
	all = kept
	sort.SliceStable(all, func(i, j int) bool {
		return tierRank(t.tier(all[i])) < tierRank(t.tier(all[j]))
	})
	if maxAttempts > 0 && len(all) > maxAttempts {
		all = all[:maxAttempts]
	}
	return all
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

const (
	tierHot = iota
	tierReserve
	tierCold
	tierColdReserve
	tierExhausted
)

func tierRank(tier int) int {
	switch tier {
	case tierHot:
		return 0
	case tierReserve:
		return 1
	case tierCold:
		return 2
	case tierColdReserve:
		return 3
	default:
		return 4
	}
}

func (t *Table) tier(cand Candidate) int {
	cold := t.cd.Cooling(cand.Credential.ID, cand.UpstreamModel)
	state := "normal"
	if t.planState != nil {
		state, _ = t.planState(cand.Credential.ID)
	}
	switch {
	case state == "exhausted":
		return tierExhausted
	case state == "reserve" && cold:
		return tierColdReserve
	case state == "reserve":
		return tierReserve
	case cold:
		return tierCold
	default:
		return tierHot
	}
}

// Candidates renders one route's targets for the live console view, including
// targets skipped because their quota is exhausted.
func (t *Table) Candidates(name string) []map[string]any {
	s, err := t.view()
	if err != nil {
		return nil
	}
	r, ok := s.routes[name]
	if !ok {
		return nil
	}
	out := []map[string]any{}
	t.mu.Lock()
	statsFn := t.liveStats
	t.mu.Unlock()
	for _, cand := range dedupe(t.tiered(s, r, "", 0, map[string]bool{name: true})) {
		tier := t.tier(cand)
		inflight, queued, answering := 0, 0, 0
		if statsFn != nil {
			inflight, queued, answering = statsFn(cand.Credential.ID, cand.UpstreamModel)
		}
		state := "idle"
		switch {
		case answering > 0:
			state = "answering"
		case tier == tierExhausted:
			state = "exhausted"
		case t.cd.Cooling(cand.Credential.ID, cand.UpstreamModel):
			state = "cooling"
		}
		var concurrency any
		if max := optionInt(cand.Credential.Options, "max_concurrency"); max > 0 {
			concurrency = map[string]any{
				"inflight": inflight, "queued": queued, "max": max,
			}
		}
		out = append(out, map[string]any{
			"route": name, "credential": cand.Credential.ID, "credential_name": cand.Credential.Name,
			"upstream_model": cand.UpstreamModel, "tier": tierName(tier), "state": state,
			"answering":   answering,
			"cooldown":    t.cd.Info(cand.Credential.ID, cand.UpstreamModel),
			"concurrency": concurrency, "note": nil,
		})
	}
	return out
}

// tierName renders the routing tier of one candidate (lg_router_plan:tier/2).
func tierName(tier int) string {
	switch tier {
	case tierReserve:
		return "reserve"
	case tierCold:
		return "cold"
	case tierColdReserve:
		return "cold_reserve"
	case tierExhausted:
		return "exhausted"
	default:
		return "hot"
	}
}

func optionInt(options map[string]any, key string) int {
	v, ok := options[key]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, err := n.Int64()
		if err == nil {
			return int(i)
		}
	}
	return 0
}

// tiered expands one route: enabled targets by priority group, strategy order,
// nested members inline and credentials that are disabled dropped.
func (t *Table) tiered(s *snapshot, r route.Route, rest string, depth int, visited map[string]bool) []Candidate {
	if depth > MaxNesting {
		return nil
	}
	strategy := "weighted"
	if v, ok := r.Options["strategy"].(string); ok && v != "" {
		strategy = v
	}
	groups := map[int64][]route.Target{}
	var prios []int64
	for _, tgt := range r.Targets {
		if !tgt.Enabled {
			continue
		}
		if _, ok := groups[tgt.Priority]; !ok {
			prios = append(prios, tgt.Priority)
		}
		groups[tgt.Priority] = append(groups[tgt.Priority], tgt)
	}
	sort.Slice(prios, func(i, j int) bool { return prios[i] < prios[j] })
	var out []Candidate
	for _, p := range prios {
		ordered := strategyOrder(strategy, groups[p])
		for _, tgt := range ordered {
			if tgt.Route != "" {
				nested, ok := s.routes[tgt.Route]
				if !ok || !nested.Enabled || visited[tgt.Route] {
					continue
				}
				next := make(map[string]bool, len(visited)+1)
				for k := range visited {
					next[k] = true
				}
				next[tgt.Route] = true
				out = append(out, t.tiered(s, nested, rest, depth+1, next)...)
				continue
			}
			cred, ok := s.creds[tgt.Credential]
			if !ok || !cred.Enabled {
				continue
			}
			model := tgt.UpstreamModel
			if model == "*" {
				if rest == "" {
					continue
				}
				model = rest
			}
			out = append(out, Candidate{Route: r.Name, Credential: cred, UpstreamModel: model,
				ModelRef: tgt.ModelRef})
		}
	}
	return out
}

// strategyOrder applies options.strategy within one priority group. Strategies
// that need plan quota or affinity data (rotate/usage/smart/pace) fall back to
// weighted until those tables exist.
func strategyOrder(strategy string, targets []route.Target) []route.Target {
	if len(targets) < 2 || strategy == "order" {
		return targets
	}
	// Weighted sampling without replacement (lg_strategy:weighted/1).
	remaining := make([]route.Target, len(targets))
	copy(remaining, targets)
	out := make([]route.Target, 0, len(remaining))
	for len(remaining) > 0 {
		total := int64(0)
		for _, tgt := range remaining {
			w := tgt.Weight
			if w < 1 {
				w = 1
			}
			total += w
		}
		n := rand.Int64N(total) + 1
		pick := 0
		for i, tgt := range remaining {
			w := tgt.Weight
			if w < 1 {
				w = 1
			}
			if n <= w {
				pick = i
				break
			}
			n -= w
		}
		out = append(out, remaining[pick])
		remaining = append(remaining[:pick], remaining[pick+1:]...)
	}
	return out
}

func dedupe(list []Candidate) []Candidate {
	seen := make(map[string]bool, len(list))
	out := list[:0]
	for _, c := range list {
		k := c.Key()
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	return out
}
