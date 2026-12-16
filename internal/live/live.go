// Package live keeps the in-flight request registry and the short-window
// counters behind the console's live view (lg_live.erl).
package live

import (
	"sort"
	"sync"
	"time"
)

const (
	bucketMS = 10000
	windowMS = 300000
	keepMS   = 1800000
	// maxBacklog caps a subscriber's queue; further events are dropped and
	// counted (lg_live:?MAX_BACKLOG).
	maxBacklog = 1000
)

// Event is one published live event.
type Event struct {
	Type string
	TS   int64
	Data map[string]any
}

type statKey struct {
	Route   string
	Client  string
	KeyName string
	Bucket  int64
}

type statValue struct {
	Requests int
	Reroutes int
	Errors   int
}

// Hub tracks active requests, per-bucket counters and subscribers.
type Hub struct {
	mu      sync.RWMutex
	active  map[string]map[string]any
	stats   map[statKey]*statValue
	last    map[string]map[string]any
	subs    map[chan Event]*int
	targets func(route string) []map[string]any
	now     func() int64
}

// New builds an empty hub.
func New() *Hub {
	return &Hub{
		active: map[string]map[string]any{},
		stats:  map[statKey]*statValue{},
		last:   map[string]map[string]any{},
		subs:   map[chan Event]*int{},
		now:    func() int64 { return time.Now().UnixMilli() },
	}
}

// SetTargets installs the callback that renders per-target live state.
func (h *Hub) SetTargets(fn func(route string) []map[string]any) {
	h.mu.Lock()
	h.targets = fn
	h.mu.Unlock()
}

// RequestStart registers an in-flight request.
func (h *Hub) RequestStart(id string, info map[string]any) {
	if id == "" {
		return
	}
	now := h.now()
	h.mu.Lock()
	entry := clone(info)
	entry["request_id"] = id
	entry["started_at"] = now
	entry["state"] = "waiting"
	h.active[id] = entry
	h.mu.Unlock()
	// Publish a copy: the registered entry is mutated in place by Decision and
	// AttemptStart while subscribers marshal the event.
	h.publish("request_start", clone(entry))
}

// Decision records the resolved route and plan trace.
func (h *Hub) Decision(id string, info map[string]any) {
	if id == "" {
		return
	}
	h.update(id, map[string]any{"route": info["route"]})
	h.publish("decision", withID(info, id))
}

// AttemptStart records the upstream being tried.
func (h *Hub) AttemptStart(id string, info map[string]any) {
	if id == "" {
		return
	}
	h.update(id, map[string]any{
		"credential": info["credential"], "upstream_model": info["upstream_model"], "state": "attempting",
	})
	h.publish("attempt_start", withID(info, id))
}

// AttemptEnd records the outcome of one attempt.
func (h *Hub) AttemptEnd(id string, info map[string]any) {
	if id == "" {
		return
	}
	if ok, _ := info["ok"].(bool); !ok {
		h.update(id, map[string]any{"state": "waiting"})
	}
	h.publish("attempt_end", withID(info, id))
}

// RequestEnd retires the request and folds it into the counters.
func (h *Hub) RequestEnd(id string, info map[string]any) {
	if id == "" {
		return
	}
	h.mu.Lock()
	active := h.active[id]
	delete(h.active, id)
	route := str(info, "route")
	if route == "" {
		route = str(active, "route")
	}
	client := strOrNull(info, "client")
	if client == nil {
		client = strOrNull(active, "client")
	}
	keyName := strOrNull(info, "key_name")
	if keyName == nil {
		keyName = strOrNull(active, "key_name")
	}
	bucket := h.now() / bucketMS
	k := statKey{route, valueOrEmpty(client), valueOrEmpty(keyName), bucket}
	v := h.stats[k]
	if v == nil {
		v = &statValue{}
		h.stats[k] = v
	}
	v.Requests++
	if attempts, ok := numeric(info["attempts"]); ok && attempts > 1 {
		v.Reroutes++
	}
	if status, ok := numeric(info["status"]); ok && status >= 400 {
		v.Errors++
	}
	if narr, ok := info["narrative"].([]map[string]any); ok && route != "" {
		h.last[route] = map[string]any{
			"route": route, "narrative": narr, "ts": h.now(),
		}
	} else if narr, ok := info["narrative"].([]any); ok && route != "" {
		h.last[route] = map[string]any{
			"route": route, "narrative": narr, "ts": h.now(),
		}
	}
	h.mu.Unlock()
	h.publish("request_end", withID(map[string]any{
		"route": route, "client": client, "key_name": keyName,
	}, id))
}

// Answering counts the in-flight requests currently answering on one upstream
// target (lg_live:targets/2).
func (h *Hub) Answering(credential, model string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for _, a := range h.active {
		if str(a, "state") != "attempting" {
			continue
		}
		if str(a, "credential") == credential && str(a, "upstream_model") == model {
			n++
		}
	}
	return n
}

// Subscribe registers an SSE subscriber. cancel must be called on disconnect.
func (h *Hub) Subscribe() (<-chan Event, func() int, func()) {
	ch := make(chan Event, maxBacklog)
	dropped := 0
	h.mu.Lock()
	h.subs[ch] = &dropped
	h.mu.Unlock()
	cancel := func() {
		h.mu.Lock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
	take := func() int {
		h.mu.Lock()
		defer h.mu.Unlock()
		n := dropped
		dropped = 0
		return n
	}
	return ch, take, cancel
}

// State renders the snapshot the console opens with.
func (h *Hub) State(route string) map[string]any {
	now := h.now()
	from := (now - windowMS) / bucketMS
	h.mu.Lock()
	type clientAgg struct {
		Client  any
		KeyName any
		Count   int
	}
	type routeAgg struct {
		Requests int
		Reroutes int
		Errors   int
		Clients  map[string]*clientAgg
	}
	byRoute := map[string]*routeAgg{}
	get := func(name string) *routeAgg {
		r := byRoute[name]
		if r == nil {
			r = &routeAgg{Clients: map[string]*clientAgg{}}
			byRoute[name] = r
		}
		return r
	}
	for k, v := range h.stats {
		if k.Bucket < from {
			continue
		}
		r := get(k.Route)
		r.Requests += v.Requests
		r.Reroutes += v.Reroutes
		r.Errors += v.Errors
		ck := k.Client + "\x00" + k.KeyName
		c := r.Clients[ck]
		if c == nil {
			c = &clientAgg{Client: nullIfEmpty(k.Client), KeyName: nullIfEmpty(k.KeyName)}
			r.Clients[ck] = c
		}
		c.Count += v.Requests
	}
	active := make([]map[string]any, 0, len(h.active))
	activeByRoute := map[string]int{}
	for _, a := range h.active {
		cp := clone(a)
		active = append(active, cp)
		if r := str(cp, "route"); r != "" {
			activeByRoute[r]++
		}
	}
	sort.Slice(active, func(i, j int) bool {
		return numericLess(active[i]["started_at"], active[j]["started_at"])
	})
	names := make([]string, 0, len(byRoute))
	for name := range byRoute {
		names = append(names, name)
	}
	for name := range activeByRoute {
		if _, ok := byRoute[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := byRoute[names[i]], byRoute[names[j]]
		ra, rb := 0, 0
		if a != nil {
			ra = a.Requests
		}
		if b != nil {
			rb = b.Requests
		}
		if ra != rb {
			return ra > rb
		}
		return names[i] < names[j]
	})
	routes := make([]map[string]any, 0, len(names))
	for _, name := range names {
		r := byRoute[name]
		if r == nil {
			r = &routeAgg{Clients: map[string]*clientAgg{}}
		}
		clients := make([]map[string]any, 0, len(r.Clients))
		for _, c := range r.Clients {
			clients = append(clients, map[string]any{
				"client": c.Client, "key_name": c.KeyName, "requests": c.Count,
				"active": countActive(h.active, name, c.Client, c.KeyName),
			})
		}
		routes = append(routes, map[string]any{
			"route": name, "requests": r.Requests, "reroutes": r.Reroutes, "errors": r.Errors,
			"clients": clients, "active": activeByRoute[name],
		})
	}
	selected := route
	if selected == "" {
		if len(routes) > 0 {
			selected = str(routes[0], "route")
		}
	}
	targetsFn := h.targets
	last := map[string]any(nil)
	if entry := h.last[selected]; entry != nil {
		last = clone(entry)
	}
	h.mu.Unlock()

	var targets []map[string]any
	if selected != "" && targetsFn != nil {
		targets = targetsFn(selected)
	}
	if targets == nil {
		targets = []map[string]any{}
	}
	return map[string]any{
		"routes": routes, "active": active, "selected": nullIfEmpty(selected),
		"targets": targets, "last": last, "window_ms": windowMS,
	}
}

// Prune drops stale counters and abandoned requests.
func (h *Hub) Prune(upstreamTimeoutMS int64) {
	now := h.now()
	old := (now - keepMS) / bucketMS
	stale := now - upstreamTimeoutMS - 60000
	h.mu.Lock()
	for k := range h.stats {
		if k.Bucket < old {
			delete(h.stats, k)
		}
	}
	for id, a := range h.active {
		if started, ok := numeric(a["started_at"]); ok && started < stale {
			delete(h.active, id)
		}
	}
	for name, last := range h.last {
		if ts, ok := numeric(last["ts"]); ok && ts < now-24*3600000 {
			delete(h.last, name)
		}
	}
	h.mu.Unlock()
}

func (h *Hub) update(id string, patch map[string]any) {
	h.mu.Lock()
	if a, ok := h.active[id]; ok {
		for k, v := range patch {
			a[k] = v
		}
	}
	h.mu.Unlock()
}

func (h *Hub) publish(kind string, data map[string]any) {
	ev := Event{Type: kind, TS: h.now(), Data: data}
	h.mu.Lock()
	subs := make([]chan Event, 0, len(h.subs))
	for ch := range h.subs {
		subs = append(subs, ch)
	}
	for ch, dropped := range h.subs {
		select {
		case ch <- ev:
		default:
			*dropped++
		}
	}
	h.mu.Unlock()
}

func countActive(active map[string]map[string]any, route string, client, keyName any) int {
	n := 0
	for _, a := range active {
		if str(a, "route") != route {
			continue
		}
		if sameValue(a["client"], client) && sameValue(a["key_name"], keyName) {
			n++
		}
	}
	return n
}

func sameValue(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a == b
}

func clone(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+3)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func withID(info map[string]any, id string) map[string]any {
	out := clone(info)
	out["request_id"] = id
	return out
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func strOrNull(m map[string]any, key string) any {
	s, ok := m[key].(string)
	if !ok || s == "" {
		return nil
	}
	return s
}

func valueOrEmpty(v any) string {
	s, _ := v.(string)
	return s
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func numeric(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), true
	}
	return 0, false
}

func numericLess(a, b any) bool {
	ai, _ := numeric(a)
	bi, _ := numeric(b)
	return ai < bi
}
