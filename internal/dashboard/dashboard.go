// Package dashboard keeps an in-memory, per-second view of gateway traffic for
// the console dashboard. Frames are served over WebSocket or SSE; nothing is
// read from SQLite on the one-second path.
package dashboard

import (
	"context"
	"encoding/json"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// rateWindow is the short window used for QPS / tokens / error rate.
	rateWindow = 1 * time.Second
	// trendWindow feeds percentiles, top routes and top models.
	trendWindow = 5 * time.Minute
	// costWindow is the cost-per-minute card.
	costWindow = 1 * time.Minute

	snapshotEvery  = 30
	heartbeatEvery = 15
	queueSize      = 64
	maxConns       = 100
	maxPerUser     = 10
	maxRecent      = 20
	keepRecent     = 200

	// chartWindowS is the one-second chart window carried by snapshots; delta
	// frames only carry the current second plus the previous chartDeltaS
	// seconds (merged by ts).
	chartWindowS = 60
	chartDeltaS  = 5
)

// MaxConnections is the global dashboard connection budget.
const MaxConnections = maxConns

// ErrTooMany is returned when the connection budget is exhausted.
var ErrTooMany = &LimitError{Message: "too many dashboard connections"}

// LimitError reports a rejected subscription.
type LimitError struct{ Message string }

func (e *LimitError) Error() string { return e.Message }

// latency bounds in milliseconds, matching the request log histogram.
var latBounds = []int64{250, 500, 1000, 2000, 5000, 10000, 30000, 60000, 120000}

// Request is one completed gateway request.
type Request struct {
	ID            string
	UserID        string
	Route         string
	Model         string
	UpstreamModel string
	Key           string
	Status        int
	Stream        bool
	DurationMs    int64
	Input         int
	Output        int
	CacheRead     int
	CacheWrite    int
	CacheHit      bool
	TTFTMs        int64
	Cost          float64
	At            int64 // milliseconds
}

type activeRequest struct {
	UserID        string
	Stream        bool
	Started       int64
	Model         string
	Route         string
	Key           string
	UpstreamModel string
}

// Active describes an in-flight request for the dashboard's session snapshot
// and active-stream card.
type Active struct {
	ID            string
	UserID        string
	Model         string
	Route         string
	Key           string
	UpstreamModel string
	Stream        bool
}

type recentRequest struct {
	ID         string  `json:"id"`
	TS         int64   `json:"ts"`
	Route      string  `json:"route"`
	Model      string  `json:"model"`
	Status     int     `json:"status"`
	DurationMs int64   `json:"duration_ms"`
	Stream     bool    `json:"stream"`
	CostUSD    float64 `json:"cost_usd"`
	UserID     string  `json:"-"`
}

type seriesKey struct {
	User  string
	Route string
	Model string
}

type series struct {
	Requests   int64
	Errors     int64
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
	CacheHits  int64
	Cost       float64
	Lat        [10]int64
	TTFT       [10]int64
}

func (s *series) add(o *series) {
	s.Requests += o.Requests
	s.Errors += o.Errors
	s.Input += o.Input
	s.Output += o.Output
	s.CacheRead += o.CacheRead
	s.CacheWrite += o.CacheWrite
	s.CacheHits += o.CacheHits
	s.Cost += o.Cost
	for i := range s.Lat {
		s.Lat[i] += o.Lat[i]
		s.TTFT[i] += o.TTFT[i]
	}
}

type keyKey struct {
	User string
	Key  string
}

type statusKey struct {
	User   string
	Status int
}

type bucket struct {
	series   map[seriesKey]*series
	keys     map[keyKey]*series
	statuses map[statusKey]*series
}

func (b *bucket) scopeSeries(k seriesKey) *series {
	s := b.series[k]
	if s == nil {
		s = &series{}
		b.series[k] = s
	}
	return s
}

func (b *bucket) keySeries(user, name string) *series {
	if b.keys == nil {
		b.keys = map[keyKey]*series{}
	}
	k := keyKey{User: user, Key: name}
	s := b.keys[k]
	if s == nil {
		s = &series{}
		b.keys[k] = s
	}
	return s
}

func (b *bucket) statusSeries(user string, code int) *series {
	if b.statuses == nil {
		b.statuses = map[statusKey]*series{}
	}
	k := statusKey{User: user, Status: code}
	s := b.statuses[k]
	if s == nil {
		s = &series{}
		b.statuses[k] = s
	}
	return s
}

// ScopeData is one generated view for an admin or a user.
type ScopeData struct {
	Cards       map[string]any   `json:"cards"`
	TopRoutes   []map[string]any `json:"top_routes,omitempty"`
	TopModels   []map[string]any `json:"top_models,omitempty"`
	TopKeys     []map[string]any `json:"top_keys,omitempty"`
	TopStatuses []map[string]any `json:"top_statuses,omitempty"`
	Charts      *Charts          `json:"charts,omitempty"`
	Recent      []map[string]any `json:"recent_requests,omitempty"`
	Health      []map[string]any `json:"provider_health,omitempty"`
	Requests24  int64            `json:"-"`
	Cost24      float64          `json:"-"`
}

// Frame is one WebSocket/SSE message.
type Frame struct {
	Type           string           `json:"type"`
	TS             int64            `json:"ts"`
	Seq            int64            `json:"seq"`
	Scope          string           `json:"scope,omitempty"`
	Dropped        int64            `json:"dropped,omitempty"`
	SessionDropped int64            `json:"session_dropped,omitempty"`
	Cards          map[string]any   `json:"cards,omitempty"`
	TopRoutes      []map[string]any `json:"top_routes,omitempty"`
	TopModels      []map[string]any `json:"top_models,omitempty"`
	TopKeys        []map[string]any `json:"top_keys,omitempty"`
	TopStatuses    []map[string]any `json:"top_statuses,omitempty"`
	Charts         *Charts          `json:"charts,omitempty"`
	Recent         []map[string]any `json:"recent_requests,omitempty"`
	ProviderHealth []map[string]any `json:"provider_health,omitempty"`
	Requests24     int64            `json:"requests_24h,omitempty"`
	CostUSD24      float64          `json:"cost_usd_24h,omitempty"`
	Sessions       []map[string]any `json:"sessions,omitempty"`
	Session        *SessionFrame    `json:"session,omitempty"`
	Level          string           `json:"level,omitempty"`
	Code           string           `json:"code,omitempty"`
	Message        string           `json:"message,omitempty"`
	Data           map[string]any   `json:"data,omitempty"`
}

// Subscriber is one dashboard connection.
type Subscriber struct {
	id     string
	userID string
	role   string
	ch     chan []byte
	once   sync.Once
	hub    *Hub

	// Guarded by hub.mu.
	dropped        int64
	stuck          int
	sessionSec     int64
	sessionCount   int
	sessionDropped int64
}

// Frames is the outbound frame channel.
func (s *Subscriber) Frames() <-chan []byte { return s.ch }

// Role reports the subscriber role.
func (s *Subscriber) Role() string { return s.role }

// Close releases the subscriber.
func (s *Subscriber) Close() {
	s.once.Do(func() {
		s.hub.mu.Lock()
		if _, ok := s.hub.subs[s.id]; ok {
			delete(s.hub.subs, s.id)
			close(s.ch)
			s.hub.subsN.Add(-1)
		}
		s.hub.mu.Unlock()
	})
}

// Options are dashboard data sources.
type Options struct {
	// Summary24h returns the last 24h request count and cost.
	Summary24h func() (int64, float64)
	// Health returns the provider health snapshot (admin only).
	Health func() []map[string]any
	// HideUserText reports whether generated text must be dropped from session
	// frames sent to non-admin connections (live_text_for_users=false); admins
	// always receive it. Read per event so runtime settings apply.
	HideUserText func() bool
	Now          func() time.Time
}

type Hub struct {
	mu           sync.Mutex
	now          func() time.Time
	summary      func() (int64, float64)
	health       func() []map[string]any
	hideUserText func() bool

	buckets map[int64]*bucket
	active  map[string]activeRequest
	conns   map[int64]map[string]connSample
	recent  []recentRequest
	subs    map[string]*Subscriber
	seq     int64

	subsN      atomic.Int64
	requests24 atomic.Int64
	cost24     atomic.Uint64 // math.Float64bits
	healthSnap atomic.Value  // []map[string]any

	nextID atomic.Uint64
}

// New builds a hub.
func New(opts Options) *Hub {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	h := &Hub{
		now:          now,
		summary:      opts.Summary24h,
		health:       opts.Health,
		hideUserText: opts.HideUserText,
		buckets:      map[int64]*bucket{},
		active:       map[string]activeRequest{},
		conns:        map[int64]map[string]connSample{},
		subs:         map[string]*Subscriber{},
	}
	h.healthSnap.Store([]map[string]any{})
	return h
}

// Start runs the one-second ticker and the low-frequency summary refresh.
func (h *Hub) Start(ctx context.Context) {
	go h.refreshLoop(ctx)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.tick()
			}
		}
	}()
}

func (h *Hub) refreshLoop(ctx context.Context) {
	refresh := func() {
		if h.summary != nil {
			requests, cost := h.summary()
			h.requests24.Store(requests)
			h.cost24.Store(math.Float64bits(cost))
		}
		if h.health != nil {
			h.healthSnap.Store(trimHealth(h.health()))
		}
	}
	refresh()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			refresh()
		}
	}
}

// Begin registers an in-flight request for the active-stream card and the
// reconnect session snapshot.
func (h *Hub) Begin(req Active) {
	if h == nil || req.ID == "" {
		return
	}
	h.mu.Lock()
	h.active[req.ID] = activeRequest{
		UserID: req.UserID, Stream: req.Stream, Started: h.now().UnixMilli(),
		Model: req.Model, Route: req.Route, Key: req.Key, UpstreamModel: req.UpstreamModel,
	}
	h.mu.Unlock()
}

// Observe records one completed request and clears its active marker.
func (h *Hub) Observe(req Request) {
	if h == nil {
		return
	}
	if req.At == 0 {
		req.At = h.now().UnixMilli()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.active, req.ID)

	sec := req.At / 1000
	b := h.buckets[sec]
	if b == nil {
		b = &bucket{series: map[seriesKey]*series{}}
		h.buckets[sec] = b
	}
	// Top models show the upstream model that answered, so they do not repeat
	// the client-facing route name.
	model := req.UpstreamModel
	if model == "" {
		model = req.Model
	}
	k := seriesKey{User: req.UserID, Route: req.Route, Model: model}
	s := b.scopeSeries(k)
	s.Requests++
	if req.Status >= 400 {
		s.Errors++
	}
	s.Input += int64(req.Input)
	s.Output += int64(req.Output)
	s.CacheRead += int64(req.CacheRead)
	s.CacheWrite += int64(req.CacheWrite)
	if req.CacheHit {
		s.CacheHits++
	}
	s.Cost += req.Cost
	s.Lat[latIndex(req.DurationMs)]++
	if req.TTFTMs > 0 {
		s.TTFT[latIndex(req.TTFTMs)]++
	}

	key := req.Key
	if key == "" {
		key = "unknown"
	}
	ks := b.keySeries(req.UserID, key)
	ks.Requests++
	if req.Status >= 400 {
		ks.Errors++
	}
	ks.Input += int64(req.Input)
	ks.Output += int64(req.Output)
	ks.Cost += req.Cost

	ss := b.statusSeries(req.UserID, req.Status)
	ss.Requests++
	if req.Status >= 400 {
		ss.Errors++
	}
	ss.Cost += req.Cost

	h.recent = append(h.recent, recentRequest{
		ID: req.ID, TS: req.At, Route: req.Route, Model: req.Model,
		Status: req.Status, DurationMs: req.DurationMs, Stream: req.Stream,
		CostUSD: req.Cost, UserID: req.UserID,
	})
	if len(h.recent) > keepRecent {
		h.recent = h.recent[len(h.recent)-keepRecent:]
	}
}

func latIndex(ms int64) int {
	for i, bound := range latBounds {
		if ms <= bound {
			return i
		}
	}
	return len(latBounds)
}

// PublishAlert pushes an alert frame to administrators and keeps a small ring
// for future snapshots.
func (h *Hub) PublishAlert(level, code, message string, data map[string]any) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	frame := Frame{
		Type: "alert", TS: h.now().UnixMilli(), Seq: h.seq,
		Scope: "admin", Level: level, Code: code, Message: message, Data: data,
	}
	for _, s := range h.subs {
		if s.role == "admin" {
			h.enqueueLocked(s, frame)
		}
	}
}

func (h *Hub) sequenceLocked() int64 {
	h.seq++
	return h.seq
}

// Subscribe registers a connection and queues its first snapshot.
func (h *Hub) Subscribe(userID, role string) (*Subscriber, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.subs) >= maxConns {
		return nil, ErrTooMany
	}
	perUser := 0
	for _, s := range h.subs {
		if s.userID == userID {
			perUser++
		}
	}
	if perUser >= maxPerUser {
		return nil, &LimitError{Message: "too many dashboard connections for this user"}
	}
	s := &Subscriber{
		id:     "dashboard-" + itoa(h.nextID.Add(1)),
		userID: userID,
		role:   role,
		ch:     make(chan []byte, queueSize),
		hub:    h,
	}
	h.subs[s.id] = s
	h.subsN.Add(1)
	h.enqueueLocked(s, h.snapshotLocked(s))
	return s, nil
}

// Resync queues a fresh snapshot for a subscriber.
func (h *Hub) Resync(s *Subscriber) {
	if h == nil || s == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[s.id]; !ok {
		return
	}
	h.enqueueLocked(s, h.snapshotLocked(s))
}

func (h *Hub) tick() {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	nowMS := now.UnixMilli()
	h.evictLocked(now)
	h.sampleConcurrencyLocked(now.Unix())

	seq := h.sequenceLocked()
	needSnapshot := seq%snapshotEvery == 0
	heartbeat := seq%heartbeatEvery == 0
	chartFrom := nowMS - chartDeltaS*1000
	if needSnapshot {
		chartFrom = nowMS - chartWindowS*1000
	}

	var all *ScopeData
	users := map[string]*ScopeData{}
	for _, s := range h.subs {
		if all == nil {
			all = h.scopeLocked("", true, nowMS, nowMS-1000, chartFrom)
		}
		if s.role != "admin" {
			if _, ok := users[s.userID]; !ok {
				users[s.userID] = h.scopeLocked(s.userID, false, nowMS, nowMS-1000, chartFrom)
			}
		}
	}

	for _, s := range h.subs {
		data := all
		if s.role != "admin" {
			data = users[s.userID]
		}
		frame := Frame{
			Type: "delta", TS: nowMS, Seq: seq, Scope: s.role,
			Cards:       data.Cards,
			TopRoutes:   data.TopRoutes,
			TopModels:   data.TopModels,
			TopKeys:     data.TopKeys,
			TopStatuses: data.TopStatuses,
			Charts:      data.Charts,
			Recent:      data.Recent,
		}
		if needSnapshot {
			frame.Type = "snapshot"
			frame.ProviderHealth = data.Health
			frame.Requests24 = data.Requests24
			frame.CostUSD24 = data.Cost24
			// Recent in a snapshot covers the last 30 seconds.
			frame.Recent = h.recentLocked(s, nowMS-30000, maxRecent)
			frame.Sessions = h.activeSessionsLocked(s.userID, s.role == "admin", nowMS)
		}
		h.enqueueLocked(s, frame)
		if heartbeat {
			h.enqueueLocked(s, Frame{Type: "heartbeat", TS: nowMS, Seq: seq, Scope: s.role})
		}
	}
}

func (h *Hub) snapshotLocked(s *Subscriber) Frame {
	now := h.now().UnixMilli()
	chartFrom := now - chartWindowS*1000
	data := h.scopeLocked("", true, now, now-30000, chartFrom)
	if s.role != "admin" {
		data = h.scopeLocked(s.userID, false, now, now-30000, chartFrom)
	}
	return Frame{
		Type: "snapshot", TS: now, Seq: h.sequenceLocked(), Scope: s.role,
		Cards: data.Cards, TopRoutes: data.TopRoutes, TopModels: data.TopModels,
		TopKeys: data.TopKeys, TopStatuses: data.TopStatuses, Charts: data.Charts,
		Recent: data.Recent, ProviderHealth: data.Health,
		Requests24: data.Requests24, CostUSD24: data.Cost24,
		Sessions: h.activeSessionsLocked(s.userID, s.role == "admin", now),
	}
}

// activeSessionsLocked renders the in-flight requests a reconnecting client
// missed, filtered like session frames. Callers must hold h.mu.
func (h *Hub) activeSessionsLocked(user string, admin bool, nowMS int64) []map[string]any {
	out := make([]map[string]any, 0, len(h.active))
	for id, a := range h.active {
		if !admin && a.UserID != user {
			continue
		}
		out = append(out, map[string]any{
			"request_id": id, "model": a.Model, "route": a.Route, "key": a.Key,
			"upstream_model": a.UpstreamModel, "user": a.UserID, "stream": a.Stream,
			"started_at": a.Started, "elapsed_ms": nowMS - a.Started,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["started_at"].(int64) < out[j]["started_at"].(int64)
	})
	return out
}

func (h *Hub) enqueueLocked(s *Subscriber, frame Frame) {
	frame.Dropped = s.dropped
	frame.SessionDropped = s.sessionDropped
	body, err := json.Marshal(frame)
	if err != nil {
		return
	}
	select {
	case s.ch <- body:
		s.dropped = 0
		s.stuck = 0
	default:
		s.dropped++
		s.stuck++
		if s.stuck >= 5 {
			delete(h.subs, s.id)
			s.once.Do(func() { close(s.ch) })
			h.subsN.Add(-1)
		}
	}
}

func (h *Hub) evictLocked(now time.Time) {
	cutoff := now.Unix() - int64(trendWindow/time.Second) - 1
	for sec := range h.buckets {
		if sec < cutoff {
			delete(h.buckets, sec)
		}
	}
	for sec := range h.conns {
		if sec < cutoff {
			delete(h.conns, sec)
		}
	}
	for id, a := range h.active {
		if now.UnixMilli()-a.Started > 10*60*1000 {
			delete(h.active, id)
		}
	}
}

// scopeLocked aggregates one view. recentSince filters recent requests in
// milliseconds, chartFromMS bounds the per-second chart series. Callers must
// hold h.mu.
func (h *Hub) scopeLocked(user string, admin bool, nowMS int64, recentSince, chartFromMS int64) *ScopeData {
	nowSec := nowMS / 1000
	rateFrom := nowSec - 1
	trendFrom := nowSec - int64(trendWindow/time.Second)
	costFrom := nowSec - int64(costWindow/time.Second)

	var rate, trend, cost series
	routes := map[string]*series{}
	models := map[string]*series{}
	keys := map[string]*series{}
	statuses := map[int]*series{}

	for sec, b := range h.buckets {
		if sec < trendFrom {
			continue
		}
		for k, s := range b.series {
			if !admin && k.User != user {
				continue
			}
			trend.add(s)
			if sec >= rateFrom {
				rate.add(s)
			}
			if sec >= costFrom {
				cost.Cost += s.Cost
			}
			r := routes[k.Route]
			if r == nil {
				r = &series{}
				routes[k.Route] = r
			}
			r.add(s)
			m := models[k.Model]
			if m == nil {
				m = &series{}
				models[k.Model] = m
			}
			m.add(s)
		}
		for k, s := range b.keys {
			if !admin && k.User != user {
				continue
			}
			agg := keys[k.Key]
			if agg == nil {
				agg = &series{}
				keys[k.Key] = agg
			}
			agg.add(s)
		}
		for k, s := range b.statuses {
			if !admin && k.User != user {
				continue
			}
			agg := statuses[k.Status]
			if agg == nil {
				agg = &series{}
				statuses[k.Status] = agg
			}
			agg.add(s)
		}
	}

	cards := map[string]any{
		"qps":              float64(rate.Requests),
		"tokens_per_s":     float64(rate.Input + rate.Output),
		"error_rate":       ratio(rate.Errors, rate.Requests),
		"cost_usd_per_min": cost.Cost,
		"p50_ms":           quantile(&trend, 0.50),
		"p95_ms":           quantile(&trend, 0.95),
		"p99_ms":           quantile(&trend, 0.99),
		"active_streams":   h.activeStreamsLocked(user, admin),
	}
	if admin {
		cards["requests_24h"] = h.requests24.Load()
		cards["cost_usd_24h"] = math.Float64frombits(h.cost24.Load())
	}

	out := &ScopeData{
		Cards:       cards,
		TopRoutes:   topRoutes(routes),
		TopModels:   topModels(models),
		TopKeys:     topKeys(keys),
		TopStatuses: topStatuses(statuses),
		Charts:      h.chartsLocked(user, admin, nowMS, chartFromMS, &trend),
		Recent:      h.recentLockedBy(user, admin, recentSince, maxRecent),
	}
	if admin {
		if hs, ok := h.healthSnap.Load().([]map[string]any); ok {
			out.Health = hs
		}
		out.Requests24 = h.requests24.Load()
		out.Cost24 = math.Float64frombits(h.cost24.Load())
	}
	return out
}

func (h *Hub) activeStreamsLocked(user string, admin bool) int64 {
	var n int64
	for _, a := range h.active {
		if a.Stream && (admin || a.UserID == user) {
			n++
		}
	}
	return n
}

func (h *Hub) recentLocked(s *Subscriber, since int64, limit int) []map[string]any {
	return h.recentLockedBy(s.userID, s.role == "admin", since, limit)
}

func (h *Hub) recentLockedBy(user string, admin bool, since int64, limit int) []map[string]any {
	out := make([]map[string]any, 0, limit)
	for i := len(h.recent) - 1; i >= 0 && len(out) < limit; i-- {
		r := h.recent[i]
		if r.TS < since {
			break
		}
		if !admin && r.UserID != user {
			continue
		}
		out = append(out, map[string]any{
			"id": r.ID, "ts": r.TS, "route": r.Route, "model": r.Model,
			"status": r.Status, "duration_ms": r.DurationMs, "stream": r.Stream,
			"cost_usd": r.CostUSD,
		})
	}
	return out
}

func topRoutes(routes map[string]*series) []map[string]any {
	type item struct {
		name string
		s    *series
	}
	items := make([]item, 0, len(routes))
	for name, s := range routes {
		if name == "" {
			continue
		}
		items = append(items, item{name, s})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].s.Requests > items[j].s.Requests })
	if len(items) > 5 {
		items = items[:5]
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{
			"route": it.name, "requests": it.s.Requests, "errors": it.s.Errors,
			"p95_ms": quantile(it.s, 0.95),
		})
	}
	return out
}

func topModels(models map[string]*series) []map[string]any {
	type item struct {
		name string
		s    *series
	}
	items := make([]item, 0, len(models))
	for name, s := range models {
		if name == "" {
			continue
		}
		items = append(items, item{name, s})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].s.Requests > items[j].s.Requests })
	if len(items) > 5 {
		items = items[:5]
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{
			"model": it.name, "requests": it.s.Requests,
			"tokens": it.s.Input + it.s.Output,
		})
	}
	return out
}

func quantile(s *series, q float64) int64 {
	return quantileHist(&s.Lat, q)
}

func quantileHist(hist *[10]int64, q float64) int64 {
	var total int64
	for _, n := range hist {
		total += n
	}
	if total == 0 {
		return 0
	}
	target := int64(float64(total)*q + 0.999999)
	var seen int64
	for i, n := range hist {
		seen += n
		if seen >= target {
			if i < len(latBounds) {
				return latBounds[i]
			}
			return latBounds[len(latBounds)-1]
		}
	}
	return latBounds[len(latBounds)-1]
}

func ratio(a, b int64) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

// trimHealth keeps the dashboard snapshot small: at most 20 targets and only
// the fields the provider-health card renders.
func trimHealth(rows []map[string]any) []map[string]any {
	n := len(rows)
	if n > 20 {
		n = 20
	}
	out := make([]map[string]any, 0, n)
	for _, row := range rows[:n] {
		trimmed := map[string]any{}
		for _, key := range []string{
			"credential", "credential_name", "upstream_model", "ok", "errors",
			"success_rate", "avg_ms", "cooldown_ms",
		} {
			if v, ok := row[key]; ok {
				trimmed[key] = v
			}
		}
		out = append(out, trimmed)
	}
	return out
}

func itoa(n uint64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
