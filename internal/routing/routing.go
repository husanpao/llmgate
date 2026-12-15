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
	db *sqlite.DB
	cd *Cooldown

	mu   sync.Mutex
	snap *snapshot
}

// NewTable builds an empty table; the first lookup loads it.
func NewTable(db *sqlite.DB) *Table {
	return &Table{db: db, cd: NewCooldown(func() int64 { return time.Now().UnixMilli() })}
}

// Cooldown exposes the target cooldown table (README: lg_cooldown).
func (t *Table) Cooldown() *Cooldown { return t.cd }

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

// allowed mirrors lg_router_plan:allowed/2.
func allowed(key store.APIKey, r route.Route) bool {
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
	own := t.tiered(s, res.Route, res.Rest, 0, map[string]bool{res.Route.Name: true})
	all := own
	for _, fb := range res.Route.Fallbacks {
		fr, ok := s.routes[fb]
		if !ok || !fr.Enabled {
			continue
		}
		all = append(all, t.tiered(s, fr, res.Rest, 0, map[string]bool{res.Route.Name: true, fb: true})...)
	}
	all = dedupe(all)
	if maxAttempts > 0 && len(all) > maxAttempts {
		all = all[:maxAttempts]
	}
	// Hot targets first; cooling ones stay as the last resort.
	sort.SliceStable(all, func(i, j int) bool {
		ci := t.cd.Cooling(all[i].Credential.ID, all[i].UpstreamModel)
		cj := t.cd.Cooling(all[j].Credential.ID, all[j].UpstreamModel)
		if ci != cj {
			return !ci
		}
		return false
	})
	return all, nil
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
			out = append(out, Candidate{Route: r.Name, Credential: cred, UpstreamModel: model})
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
