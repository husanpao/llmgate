package middleware

import (
	"strings"
	"time"
)

// Context is what a hook sees about the request.
type Context struct {
	Route   string
	Model   string
	Format  string
	Stream  bool
	Client  string
	KeyName string
	Session string
	Tags    []string
	State   any
}

type entry struct {
	id      string
	name    string
	impl    string
	options map[string]any
	hooks   []string
}

// Run is one request's middleware execution state.
type Run struct {
	entries []entry
	ctx     Context
	states  map[string]any
}

// RequestResult is the outcome of the on_request chain.
type RequestResult struct {
	Body          map[string]any
	Changed       bool
	State         any
	RejectStatus  int
	RejectMessage string
	BadReturn     string
}

func (s *Service) chain(route string) []entry {
	s.mu.RLock()
	items := append([]Item(nil), s.items...)
	s.mu.RUnlock()
	out := make([]entry, 0, len(items))
	for _, it := range items {
		if !it.Enabled {
			continue
		}
		if !routeSelected(it.Routes, route) {
			continue
		}
		spec, ok := builtins[it.Impl]
		if !ok {
			continue
		}
		hooks := spec.hooks
		if spec.hooksFor != nil {
			hooks = spec.hooksFor(it.Options)
		}
		out = append(out, entry{id: it.ID, name: it.Name, impl: it.Impl, options: it.Options, hooks: hooks})
	}
	return out
}

func routeSelected(routes any, route string) bool {
	switch v := routes.(type) {
	case string:
		return v == "all" || v == route
	case []string:
		for _, name := range v {
			if name == route {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if item == route {
				return true
			}
		}
	}
	return false
}

// BeginRun builds the chain for a route; nil means no middleware.
func (s *Service) BeginRun(route string, ctx Context) *Run {
	entries := s.chain(route)
	if len(entries) == 0 {
		return nil
	}
	return &Run{entries: entries, ctx: ctx, states: map[string]any{}}
}

// Has reports whether the run has a hook implementation.
func (s *Service) Has(run *Run, hook string) bool {
	if run == nil {
		return false
	}
	for _, e := range run.entries {
		for _, h := range e.hooks {
			if h == hook {
				return true
			}
		}
	}
	return false
}

// Request runs the on_request chain.
func (s *Service) Request(run *Run, body map[string]any) RequestResult {
	if run == nil {
		return RequestResult{Body: body}
	}
	out := body
	changed := false
	var state any
	for _, e := range run.entries {
		if !hasHook(e.hooks, "on_request") {
			continue
		}
		spec := builtins[e.impl]
		if spec == nil || spec.onReq == nil {
			continue
		}
		e := e
		started := time.Now()
		ctx := run.ctx
		ctx.State = run.states[e.id]
		res := safeRequest(spec.onReq, out, ctx, e.options)
		s.count(e.id, time.Since(started).Microseconds(), time.Since(started) > 250*time.Millisecond)
		if res.bad != "" {
			s.failed(e.id, "on_request", res.bad)
			continue
		}
		if res.reject {
			return RequestResult{Body: out, Changed: changed, RejectStatus: res.status,
				RejectMessage: res.message, State: state}
		}
		if res.state != nil {
			run.states[e.id] = res.state
			state = res.state
		}
		if res.body != nil {
			out = res.body
			changed = true
		}
	}
	return RequestResult{Body: out, Changed: changed, State: state}
}

func safeRequest(fn func(map[string]any, Context, map[string]any) hookResult,
	body map[string]any, ctx Context, options map[string]any) (res hookResult) {
	defer func() {
		if r := recover(); r != nil {
			res = hookResult{bad: panicText(r)}
		}
	}()
	return fn(body, ctx, options)
}

func safeEvent(fn func(map[string]any, Context, map[string]any) hookResult,
	ev map[string]any, ctx Context, options map[string]any) (res hookResult) {
	defer func() {
		if r := recover(); r != nil {
			res = hookResult{bad: panicText(r)}
		}
	}()
	return fn(ev, ctx, options)
}

func safeResponse(fn func(map[string]any, Context, map[string]any) hookResult,
	body map[string]any, ctx Context, options map[string]any) (res hookResult) {
	defer func() {
		if r := recover(); r != nil {
			res = hookResult{bad: panicText(r)}
		}
	}()
	return fn(body, ctx, options)
}

func panicText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case error:
		return x.Error()
	default:
		return "middleware hook panicked"
	}
}

// Event runs the on_event chain; keep=false drops the frame.
func (s *Service) Event(run *Run, ev map[string]any) (map[string]any, bool) {
	if run == nil {
		return ev, true
	}
	out := ev
	for _, e := range run.entries {
		if !hasHook(e.hooks, "on_event") {
			continue
		}
		spec := builtins[e.impl]
		if spec == nil || spec.onEvent == nil {
			continue
		}
		started := time.Now()
		ctx := run.ctx
		ctx.State = run.states[e.id]
		res := safeEvent(spec.onEvent, out, ctx, e.options)
		s.count(e.id, time.Since(started).Microseconds(), time.Since(started) > 50*time.Millisecond)
		if res.bad != "" {
			s.failed(e.id, "on_event", res.bad)
			continue
		}
		if res.drop {
			return out, false
		}
		if res.event != nil {
			out = res.event
		}
	}
	return out, true
}

// Response runs the on_response chain on a non-streaming JSON reply.
func (s *Service) Response(run *Run, body map[string]any) map[string]any {
	if run == nil {
		return body
	}
	out := body
	for _, e := range run.entries {
		if !hasHook(e.hooks, "on_response") {
			continue
		}
		spec := builtins[e.impl]
		if spec == nil || spec.onResp == nil {
			continue
		}
		started := time.Now()
		ctx := run.ctx
		ctx.State = run.states[e.id]
		res := safeResponse(spec.onResp, out, ctx, e.options)
		s.count(e.id, time.Since(started).Microseconds(), time.Since(started) > 250*time.Millisecond)
		if res.bad != "" {
			s.failed(e.id, "on_response", res.bad)
			continue
		}
		if res.body != nil {
			out = res.body
		}
	}
	return out
}

func hasHook(hooks []string, want string) bool {
	for _, h := range hooks {
		if h == want {
			return true
		}
	}
	return false
}

// responseTexts is used by the gateway for logging when middleware rewrote the
// reply (mirrors lg_mw:response_text/2).
func responseText(body map[string]any, format string) string {
	switch format {
	case "anthropic":
		return contentText(body["content"])
	case "responses":
		output, _ := body["output"].([]any)
		var parts []string
		for _, item := range output {
			o, ok := item.(map[string]any)
			if !ok || o["type"] != "message" {
				continue
			}
			parts = append(parts, contentText(o["content"]))
		}
		return strings.Join(parts, "\n")
	default:
		choices, _ := body["choices"].([]any)
		if len(choices) == 0 {
			return ""
		}
		first, _ := choices[0].(map[string]any)
		message, _ := first["message"].(map[string]any)
		text, _ := message["content"].(string)
		return text
	}
}
