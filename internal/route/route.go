// Package route owns the route graph: validation, aliases and the nested
// target rules shared by the routes API and configuration import.
package route

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// MaxNesting is the deepest target nesting the reference accepts.
const MaxNesting = 3

// Error is a validation failure whose message is the one the API returns.
// Unknown carries the rejected top-level fields so the API can localise the
// message (lg_api:describe/2 has an English and a Chinese variant).
type Error struct {
	Msg     string
	Unknown []string
}

func (e *Error) Error() string { return e.Msg }

func fail(format string, args ...any) *Error {
	return &Error{Msg: fmt.Sprintf(format, args...)}
}

// Target is one upstream behind a route.
type Target struct {
	Route         string   `json:"route,omitempty"`
	Credential    string   `json:"credential,omitempty"`
	UpstreamModel string   `json:"upstream_model,omitempty"`
	ModelRef      []string `json:"model_ref"`
	Weight        int64    `json:"weight"`
	Priority      int64    `json:"priority"`
	Enabled       bool     `json:"enabled"`
}

// Route is the validated, storable form of a route.
type Route struct {
	Name      string
	Targets   []Target
	Fallbacks []string
	Access    any // "all" or a sorted []string
	Options   map[string]any
	Aliases   []string
	Enabled   bool
	CreatedAt int64
	UpdatedAt int64
}

// Query resolves the references a route build has to check.
type Query interface {
	RouteExists(name string) (bool, error)
	RouteEnabled(name string) (bool, error)
	CredentialExists(id string) (bool, error)
	AliasOwner(alias string) (string, bool, error)
}

// Options are the build inputs that are not part of the route itself.
type Options struct {
	// CheckRefs is false for the first import pass, where referenced routes may
	// not be written yet (lg_routes:build_tx/3 check_refs).
	CheckRefs bool
	// Aliases are the alias names the route should end up with.
	Aliases []string
	// Existing is the stored route for a partial update: omitted fields keep
	// their current value and options are merged (lg_routes:update/2).
	Existing *Route
}

// routeFields are the top-level keys a route document may carry. Unknown keys
// are rejected instead of silently dropped (lg_routes build/2), so a misplaced
// rules / classifier block cannot look saved.
var routeFields = map[string]bool{
	"name": true, "targets": true, "fallbacks": true, "access": true,
	"options": true, "aliases": true, "enabled": true,
}

// UnknownFieldsMessage formats the rejection message (English variant).
func UnknownFieldsMessage(fields []string) string {
	return "Unknown top-level fields: " + strings.Join(fields, ", ") +
		" (extension settings such as rules/classifier belong under options)"
}

// Build validates one route document. name is the route key (import uses the
// name field, the API the path).
func Build(input map[string]any, name string, q Query, opts Options) (Route, []string, error) {
	r := Route{Name: name, Access: "all", Enabled: true}
	if opts.Existing != nil {
		r = *opts.Existing
		r.Name = name
		opts.Aliases = append([]string(nil), r.Aliases...)
	}

	var unknown []string
	for key := range input {
		if !routeFields[key] {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return r, nil, &Error{Msg: UnknownFieldsMessage(unknown), Unknown: unknown}
	}

	if rawTargets, ok := input["targets"]; ok {
		list, ok := rawTargets.([]any)
		if !ok || len(list) == 0 {
			return r, nil, fail("Invalid field: targets")
		}
		r.Targets = nil
		hasWildcardModel := false
		for _, item := range list {
			t, ok := item.(map[string]any)
			if !ok {
				return r, nil, fail("Invalid field: targets")
			}
			target, wildcard, err := buildTarget(name, t, q, opts.CheckRefs)
			if err != nil {
				return r, nil, err
			}
			hasWildcardModel = hasWildcardModel || wildcard
			r.Targets = append(r.Targets, target)
		}
		// A wildcard upstream model is only allowed on wildcard routes: the match
		// itself already decides the model.
		if hasWildcardModel && !IsWildcard(name) {
			return r, nil, fail("Invalid field: upstream_model")
		}
	} else if opts.Existing == nil {
		return r, nil, fail("Missing field: targets")
	}

	if raw, ok := input["fallbacks"]; ok {
		fallbacks, ok := raw.([]any)
		if !ok {
			return r, nil, fail("Invalid field: fallbacks")
		}
		r.Fallbacks = nil
		for _, item := range fallbacks {
			f, ok := item.(string)
			if !ok || f == name {
				return r, nil, fail("Invalid field: fallbacks")
			}
			if opts.CheckRefs {
				exists, err := q.RouteExists(f)
				if err != nil {
					return r, nil, err
				}
				if !exists {
					return r, nil, fail("Unknown route: %s", f)
				}
			}
			r.Fallbacks = append(r.Fallbacks, f)
		}
	}

	if raw, ok := input["access"]; ok {
		switch v := raw.(type) {
		case string:
			if v != "all" {
				return r, nil, fail("Invalid field: access")
			}
			r.Access = "all"
		case []any:
			access := make([]string, 0, len(v))
			for _, item := range v {
				s, ok := item.(string)
				if !ok {
					return r, nil, fail("Invalid field: access")
				}
				access = append(access, s)
			}
			sort.Strings(access)
			r.Access = dedupe(access)
		default:
			return r, nil, fail("Invalid field: access")
		}
	}

	if raw, ok := input["options"]; ok {
		options, ok := raw.(map[string]any)
		if !ok {
			return r, nil, fail("Invalid field: options")
		}
		merged, err := MergeOptions(RouteSpec, options, r.Options)
		if err != nil {
			return r, nil, err
		}
		r.Options = merged
	}

	if err := checkRouteRefs(r.Options, q, opts.CheckRefs); err != nil {
		return r, nil, err
	}

	if raw, ok := input["aliases"]; ok {
		aliases, ok := raw.([]any)
		if !ok {
			return r, nil, fail("Invalid field: aliases")
		}
		names := make([]string, 0, len(aliases))
		for _, item := range aliases {
			s, ok := item.(string)
			if !ok {
				return r, nil, fail("Invalid field: aliases")
			}
			names = append(names, s)
		}
		sort.Strings(names)
		names = dedupe(names)
		for _, alias := range names {
			if !ValidName(alias) || IsWildcard(alias) || alias == name {
				return r, nil, fail("Invalid field: aliases")
			}
			exists, err := q.RouteExists(alias)
			if err != nil {
				return r, nil, err
			}
			if exists {
				return r, nil, fail("Alias already used by a route or another alias: %s", alias)
			}
			owner, found, err := q.AliasOwner(alias)
			if err != nil {
				return r, nil, err
			}
			if found && owner != name {
				return r, nil, fail("Alias already used by a route or another alias: %s", alias)
			}
		}
		opts.Aliases = names
	}

	if raw, ok := input["enabled"]; ok {
		enabled, ok := raw.(bool)
		if !ok {
			return r, nil, fail("Invalid field: enabled")
		}
		r.Enabled = enabled
	}
	return r, opts.Aliases, nil
}

func buildTarget(self string, t map[string]any, q Query, checkRefs bool) (Target, bool, error) {
	if nested, ok := t["route"]; ok {
		name, ok := nested.(string)
		if !ok || name == "" || name == self || IsWildcard(name) {
			return Target{}, false, fail("Invalid field: targets")
		}
		if checkRefs {
			exists, err := q.RouteExists(name)
			if err != nil {
				return Target{}, false, err
			}
			if !exists {
				return Target{}, false, fail("Unknown route: %s", name)
			}
		}
		weight, err := positiveInt(t["weight"], 1, "weight")
		if err != nil {
			return Target{}, false, err
		}
		priority, err := nonNegativeInt(t["priority"], 0, "priority")
		if err != nil {
			return Target{}, false, err
		}
		return Target{Route: name, Weight: weight, Priority: priority, Enabled: t["enabled"] != false}, false, nil
	}

	credential, _ := t["credential"].(string)
	model, _ := t["upstream_model"].(string)
	if credential == "" || model == "" {
		return Target{}, false, fail("Invalid field: targets")
	}
	exists, err := q.CredentialExists(credential)
	if err != nil {
		return Target{}, false, err
	}
	if !exists {
		return Target{}, false, fail("Unknown credential: %s", credential)
	}
	weight, err := positiveInt(t["weight"], 1, "weight")
	if err != nil {
		return Target{}, false, err
	}
	priority, err := nonNegativeInt(t["priority"], 0, "priority")
	if err != nil {
		return Target{}, false, err
	}
	target := Target{
		Credential:    credential,
		UpstreamModel: model,
		Weight:        weight,
		Priority:      priority,
		Enabled:       t["enabled"] != false,
	}
	if raw, ok := t["model_ref"]; ok && raw != nil {
		ref, ok := raw.([]any)
		if !ok || len(ref) != 2 {
			return Target{}, false, fail("Invalid field: model_ref")
		}
		provider, ok1 := ref[0].(string)
		modelID, ok2 := ref[1].(string)
		if !ok1 || !ok2 {
			return Target{}, false, fail("Invalid field: model_ref")
		}
		target.ModelRef = []string{provider, modelID}
	}
	return target, model == "*", nil
}

// checkRouteRefs verifies classifier / decision_route point at an existing,
// enabled route (lg_routes:check_classifier/1).
func checkRouteRefs(options map[string]any, q Query, checkRefs bool) error {
	for _, key := range []string{"classifier", "decision_route"} {
		ref, ok := options[key].(string)
		if !ok || ref == "" {
			continue
		}
		exists, err := q.RouteExists(ref)
		if err != nil {
			return err
		}
		if !exists {
			if !checkRefs {
				continue
			}
			return fail("Unknown route: %s", ref)
		}
		enabled, err := q.RouteEnabled(ref)
		if err != nil {
			return err
		}
		if !enabled {
			return fail("Route is disabled: %s", ref)
		}
	}
	return nil
}

// CheckGraph rejects cycles and nesting deeper than MaxNesting across the whole
// route table (lg_routes:check_graph_tx/0). edges maps a route to the routes its
// targets point at.
func CheckGraph(edges map[string][]string) error {
	memo := map[string]int{}
	var walk func(name string, path []string) (int, error)
	walk = func(name string, path []string) (int, error) {
		for _, p := range path {
			if p == name {
				cycle := append(append([]string{}, path...), name)
				return 0, &Error{Msg: "{route_cycle," + formatPath(cycle) + "}"}
			}
		}
		if d, ok := memo[name]; ok {
			return d, nil
		}
		depth := 0
		for _, child := range edges[name] {
			d, err := walk(child, append(path, name))
			if err != nil {
				return 0, err
			}
			if d+1 > depth {
				depth = d + 1
			}
		}
		if depth > MaxNesting {
			return 0, fail("Invalid field: nesting_too_deep")
		}
		memo[name] = depth
		return depth, nil
	}
	for name := range edges {
		if _, err := walk(name, nil); err != nil {
			return err
		}
	}
	return nil
}

func formatPath(path []string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = `<<"` + p + `">>`
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// IsWildcard reports whether the route name is the catch-all "*" or ends with
// one (lg_routes:is_wildcard/1).
func IsWildcard(name string) bool {
	return name == "*" || (name != "" && strings.HasSuffix(name, "*"))
}

// ValidName implements lg_routes:check_name/1: non-empty, no whitespace, at most
// 128 bytes, at most one trailing "*".
func ValidName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	if strings.ContainsFunc(name, unicode.IsSpace) {
		return false
	}
	stars := strings.Count(name, "*")
	if stars == 0 {
		return true
	}
	return stars == 1 && strings.HasSuffix(name, "*")
}

func positiveInt(v any, def int64, field string) (int64, error) {
	if v == nil {
		return def, nil
	}
	n, ok := toInt(v)
	if !ok || n <= 0 {
		return 0, fail("Invalid field: %s", field)
	}
	return n, nil
}

func nonNegativeInt(v any, def int64, field string) (int64, error) {
	if v == nil {
		return def, nil
	}
	n, ok := toInt(v)
	if !ok || n < 0 {
		return 0, fail("Invalid field: %s", field)
	}
	return n, nil
}

func toInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if x != float64(int64(x)) {
			return 0, false
		}
		return int64(x), true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	default:
		return 0, false
	}
}

func dedupe(list []string) []string {
	out := list[:0]
	for i, v := range list {
		if i == 0 || v != list[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// Map renders one target in the management API shape (lg_routes:target_out/1).
// model_ref is always present and null when unset.
func (t Target) Map() map[string]any {
	if t.Route != "" {
		return map[string]any{
			"route":    t.Route,
			"weight":   t.Weight,
			"priority": t.Priority,
			"enabled":  t.Enabled,
		}
	}
	var ref any
	if t.ModelRef != nil {
		ref = t.ModelRef
	}
	return map[string]any{
		"credential":     t.Credential,
		"upstream_model": t.UpstreamModel,
		"model_ref":      ref,
		"weight":         t.Weight,
		"priority":       t.Priority,
		"enabled":        t.Enabled,
	}
}

// WireTargets renders targets in the stored / exported shape.
func WireTargets(targets []Target) []map[string]any {
	out := make([]map[string]any, 0, len(targets))
	for _, t := range targets {
		out = append(out, t.Map())
	}
	return out
}

// ToMap renders a route for the management API (lg_routes:to_map/1).
func ToMap(r Route) map[string]any {
	targets := WireTargets(r.Targets)
	access := r.Access
	if access == nil {
		access = "all"
	}
	options := r.Options
	if options == nil {
		options = map[string]any{}
	}
	aliases := r.Aliases
	if aliases == nil {
		aliases = []string{}
	}
	fallbacks := r.Fallbacks
	if fallbacks == nil {
		fallbacks = []string{}
	}
	return map[string]any{
		"name":       r.Name,
		"targets":    targets,
		"fallbacks":  fallbacks,
		"access":     access,
		"options":    options,
		"aliases":    aliases,
		"enabled":    r.Enabled,
		"created_at": r.CreatedAt,
		"updated_at": r.UpdatedAt,
	}
}

// DecodeAccess parses the stored access column: "all" or a JSON array.
func DecodeAccess(raw []byte) any {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "all"
	}
	switch v := value.(type) {
	case string:
		if v == "all" {
			return "all"
		}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return "all"
}
