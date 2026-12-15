// Package caps computes what a route's upstreams can do (context, output,
// images, reasoning) from the model catalog (lg_route_caps.erl).
package caps

import (
	"regexp"
	"strings"

	"github.com/husanpao/llmgate/internal/catalog"
	"github.com/husanpao/llmgate/internal/route"
	"github.com/husanpao/llmgate/internal/routing"
	"github.com/husanpao/llmgate/internal/store"
)

const maxDepth = 4

var lockedSampling = regexp.MustCompile(`^(kimi-for-coding|k3|kimi-k[3-9]|kimi-k2\.[5-9])`)

// Service resolves route capabilities.
type Service struct {
	routes  *routing.Table
	catalog *catalog.Service
}

// New builds the service.
func New(routes *routing.Table, cat *catalog.Service) *Service {
	return &Service{routes: routes, catalog: cat}
}

// Get returns {route, targets, summary} for a route, alias or wildcard name.
func (s *Service) Get(name string) (map[string]any, bool) {
	r, rest, ok := s.routes.Match(name)
	if !ok {
		return nil, false
	}
	entries := dedupe(s.walk(r, rest, nil, 0))
	targets := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		targets = append(targets, e.mapValue())
	}
	return map[string]any{
		"route": r.Name, "targets": targets, "summary": summary(entries),
	}, true
}

type entry struct {
	Credential     string   `json:"credential"`
	CredentialName string   `json:"credential_name"`
	UpstreamModel  string   `json:"upstream_model"`
	Via            []string `json:"via"`
	Known          bool     `json:"known"`
	Reasoning      *bool    `json:"reasoning"`
	Context        *int64   `json:"context"`
	Output         *int64   `json:"output"`
	Images         *bool    `json:"images"`
	LockedSampling bool     `json:"locked_sampling"`
}

func (e entry) mapValue() map[string]any {
	return map[string]any{
		"credential": e.Credential, "credential_name": e.CredentialName,
		"upstream_model": e.UpstreamModel, "via": e.Via, "known": e.Known,
		"reasoning": e.Reasoning, "context": e.Context, "output": e.Output,
		"images": e.Images, "locked_sampling": e.LockedSampling,
	}
}

func (s *Service) walk(r route.Route, rest string, via []string, depth int) []entry {
	if depth > maxDepth {
		return nil
	}
	for _, name := range via {
		if name == r.Name {
			return nil
		}
	}
	via = append(append([]string{}, via...), r.Name)
	var out []entry
	out = append(out, s.direct(r, rest, via)...)
	for _, tgt := range r.Targets {
		if !tgt.Enabled || tgt.Route == "" {
			continue
		}
		sub := via
		out = append(out, s.walkRoute(tgt.Route, sub, depth+1)...)
	}
	if rules, ok := r.Options["rules"].([]any); ok {
		for _, raw := range rules {
			rule, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if use, ok := rule["use"].(string); ok && use != "" {
				out = append(out, s.walkRoute(use, via, depth+1)...)
			}
		}
	}
	for _, fb := range r.Fallbacks {
		out = append(out, s.walkRoute(fb, via, depth+1)...)
	}
	return out
}

func (s *Service) walkRoute(name string, via []string, depth int) []entry {
	r, ok := s.routes.Route(name)
	if !ok || !r.Enabled {
		return nil
	}
	return s.walk(r, "", via, depth)
}

func (s *Service) direct(r route.Route, rest string, via []string) []entry {
	var out []entry
	for _, tgt := range r.Targets {
		if !tgt.Enabled || tgt.Credential == "" {
			continue
		}
		cred, ok := s.routes.Credential(tgt.Credential)
		if !ok || !cred.Enabled {
			continue
		}
		model := tgt.UpstreamModel
		if model == "*" {
			model = rest
		}
		if model == "" {
			continue
		}
		e := entry{
			Credential: cred.ID, CredentialName: cred.Name, UpstreamModel: model,
			Via: via, LockedSampling: lockedSampling.MatchString(strings.ToLower(model)),
		}
		if info, ok := s.info(tgt, cred, model); ok {
			applyInfo(&e, info)
		}
		out = append(out, e)
	}
	return out
}

func (s *Service) info(tgt route.Target, cred store.Credential, model string) (map[string]any, bool) {
	if len(tgt.ModelRef) == 2 && tgt.UpstreamModel != "*" {
		if m, ok, err := s.catalog.Model(tgt.ModelRef[0], tgt.ModelRef[1]); err == nil && ok {
			return m, true
		}
		return nil, false
	}
	if cred.Provider != nil && *cred.Provider != "" {
		if m, ok, err := s.catalog.Model(*cred.Provider, model); err == nil && ok {
			return m, true
		}
	}
	return nil, false
}

func applyInfo(e *entry, info map[string]any) {
	e.Known = true
	if v, ok := info["reasoning"].(bool); ok {
		e.Reasoning = &v
	}
	if limit, ok := info["limit"].(map[string]any); ok {
		if n, ok := positive(limit["context"]); ok {
			e.Context = &n
		}
		if n, ok := positive(limit["output"]); ok {
			e.Output = &n
		}
	}
	if modalities, ok := info["modalities"].(map[string]any); ok {
		if inputs, ok := modalities["input"].([]any); ok {
			has := false
			for _, in := range inputs {
				if in == "image" {
					has = true
				}
			}
			e.Images = &has
		}
	}
}

func positive(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return int64(n), true
		}
	case int64:
		if n > 0 {
			return n, true
		}
	case int:
		if n > 0 {
			return int64(n), true
		}
	}
	return 0, false
}

func summary(entries []entry) map[string]any {
	known := make([]entry, 0, len(entries))
	for _, e := range entries {
		if e.Known {
			known = append(known, e)
		}
	}
	tri := func(pick func(entry) *bool) string {
		seenTrue, seenFalse := false, false
		for _, e := range known {
			if v := pick(e); v != nil {
				if *v {
					seenTrue = true
				} else {
					seenFalse = true
				}
			}
		}
		switch {
		case seenTrue && seenFalse:
			return "some"
		case seenTrue:
			return "all"
		case seenFalse:
			return "none"
		default:
			return "unknown"
		}
	}
	minValue := func(pick func(entry) *int64) any {
		var best int64
		found := false
		for _, e := range known {
			if v := pick(e); v != nil && (!found || *v < best) {
				best, found = *v, true
			}
		}
		if !found {
			return nil
		}
		return best
	}
	locked := false
	for _, e := range entries {
		if e.LockedSampling {
			locked = true
		}
	}
	return map[string]any{
		"reasoning":       tri(func(e entry) *bool { return e.Reasoning }),
		"images":          tri(func(e entry) *bool { return e.Images }),
		"context":         minValue(func(e entry) *int64 { return e.Context }),
		"output":          minValue(func(e entry) *int64 { return e.Output }),
		"locked_sampling": locked,
		"unknown":         len(entries) - len(known),
	}
}

func dedupe(entries []entry) []entry {
	seen := map[string]bool{}
	out := make([]entry, 0, len(entries))
	for _, e := range entries {
		key := e.Credential + "\x00" + e.UpstreamModel
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	return out
}
