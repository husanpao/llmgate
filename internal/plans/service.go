// Package plans caches subscription quota state for credentials that declare
// options.plan. It mirrors the Erlang lg_plan service: polling, on-demand
// refresh, request-path hints and the normal/reserve/exhausted state machine.
package plans

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// Window is one quota window of a plan.
type Window struct {
	Name     string  `json:"name"`
	UsedPct  float64 `json:"used_pct"`
	ResetsAt *int64  `json:"resets_at"`
}

// Quota is the result of one upstream query.
type Quota struct {
	Level   *string  `json:"level"`
	Windows []Window `json:"windows"`
}

// State is the routing view of a credential's quota.
type State struct {
	Kind    string `json:"kind"`
	ResetAt *int64 `json:"reset_at"`
}

const (
	kindNormal    = "normal"
	kindReserve   = "reserve"
	kindExhausted = "exhausted"

	touchedGap   = time.Minute
	errorGap     = 10 * time.Second
	exhaustedGap = 2 * time.Second
	idleCheck    = time.Minute
)

// refreshGrace is the extra wait granted to Refresh beyond the upstream
// timeout; a variable so tests can shorten it.
var refreshGrace = 5 * time.Second

// Service owns the quota cache.
type Service struct {
	db      *sqlite.DB
	keyring *secret.Keyring
	cfg     *config.Resolver
	log     *slog.Logger
	client  *http.Client

	mu       sync.Mutex
	statuses map[string]*entry
	inflight map[string]*flight

	cbMu        sync.RWMutex
	onRecovered func(credID string)
	onStatus    func(credID, name string, windows []map[string]any)
}

type entry struct {
	kind       string
	reservePct float64
	windowCaps map[string]any
	windows    []Window
	level      *string
	fetchedAt  *int64
	err        *string
	checkedAt  *int64
	state      State
}

type flight struct {
	done chan struct{}
}

type credPlan struct {
	cred store.Credential
	plan map[string]any
}

// New builds a plan service.
func New(db *sqlite.DB, keyring *secret.Keyring, cfg *config.Resolver, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		db:       db,
		keyring:  keyring,
		cfg:      cfg,
		log:      log,
		client:   &http.Client{},
		statuses: map[string]*entry{},
		inflight: map[string]*flight{},
	}
}

// Start polls quotas in the background. A poll interval of 0 means quotas are
// only queried after requests and on manual refresh; the loop then just waits.
func (s *Service) Start(ctx context.Context) {
	go func() {
		for {
			n := s.cfg.Int("plan_poll_interval_ms")
			wait := idleCheck
			if n > 0 {
				wait = time.Duration(n) * time.Millisecond
				s.poll()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}()
}

// Validate reports whether a plan option map is well formed.
func (s *Service) Validate(plan map[string]any) bool {
	kind, ok := plan["kind"].(string)
	if !ok || !validKind(kind) {
		return false
	}
	for key := range plan {
		switch key {
		case "kind", "reserve_pct", "window_caps":
		default:
			return false
		}
	}
	if v, ok := plan["reserve_pct"]; ok {
		if n, ok := integer(v); !ok || n < 0 || n > 100 {
			return false
		}
	}
	if v, ok := plan["window_caps"]; ok {
		caps, ok := v.(map[string]any)
		if !ok {
			return false
		}
		for _, cv := range caps {
			if n, ok := integer(cv); !ok || n < 0 || n > 100 {
				return false
			}
		}
	}
	return true
}

// Kind returns the plan option of a credential when it declares a kind.
func (s *Service) Kind(cred store.Credential) (map[string]any, bool) {
	plan, ok := optionMap(cred.Options, "plan")
	if !ok {
		return nil, false
	}
	if _, ok := plan["kind"]; !ok {
		return nil, false
	}
	return plan, true
}

// Status returns the cached status map of a credential.
func (s *Service) Status(credID string) (map[string]any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.statuses[credID]
	if e == nil {
		return nil, false
	}
	return e.statusMap(), true
}

// All lists every credential with a plan, including ones never queried.
func (s *Service) All() []map[string]any {
	creds, err := s.db.ListCredentials()
	if err != nil {
		s.log.Error("plans: list credentials", "err", err)
		return []map[string]any{}
	}
	out := make([]map[string]any, 0, len(creds))
	for _, cred := range creds {
		plan, ok := s.Kind(cred)
		if !ok {
			continue
		}
		s.mu.Lock()
		e := s.statuses[cred.ID]
		refreshing := s.inflight[cred.ID] != nil
		var base map[string]any
		state := kindNormal
		if e != nil {
			base = e.statusMap()
			state = e.state.Kind
		} else {
			base = emptyStatusMap()
		}
		s.mu.Unlock()

		base["credential"] = cred.ID
		base["credential_name"] = cred.Name
		base["kind"] = planKind(plan)
		base["reserve_pct"] = reservePct(plan)
		base["state"] = state
		base["refreshing"] = refreshing
		out = append(out, base)
	}
	return out
}

// State computes the routing state from the cache.
func (s *Service) State(credID string) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.statuses[credID]; e != nil {
		return e.state
	}
	return State{Kind: kindNormal}
}

// WindowFull reports whether any quota window of the credential is at least 98%
// used and has not reset yet (lg_affinity:window_full/1).
func (s *Service) WindowFull(credID string) bool {
	now := time.Now().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.statuses[credID]
	if e == nil {
		return false
	}
	for _, w := range e.windows {
		if w.UsedPct >= 98 && (w.ResetsAt == nil || *w.ResetsAt > now) {
			return true
		}
	}
	return false
}

// Refresh queries the given credentials (nil means all) and blocks until done.
// If the deadline passes it returns with the affected entries still marked
// refreshing; their results are written when the queries finish.
func (s *Service) Refresh(which []string) {
	targets := s.targets(which)
	timeout := time.Duration(s.cfg.Int("upstream_connect_timeout_ms"))*time.Millisecond + refreshGrace
	deadline := time.Now().Add(timeout)
	pending := make([]<-chan struct{}, 0, len(targets))
	for _, cp := range targets {
		pending = append(pending, s.forceRefresh(cp))
	}
	for _, done := range pending {
		wait := time.Until(deadline)
		if wait <= 0 {
			return
		}
		timer := time.NewTimer(wait)
		select {
		case <-done:
			timer.Stop()
		case <-timer.C:
			return
		}
	}
}

// Touched refreshes in the background when the last check is older than a
// minute; the request path calls it after a successful request.
func (s *Service) Touched(credID string) { s.refreshAfter(credID, touchedGap) }

// QuotaError refreshes after an upstream throttling response.
func (s *Service) QuotaError(credID string) { s.refreshAfter(credID, errorGap) }

// Exhausted refreshes after an upstream "quota exhausted" response.
func (s *Service) Exhausted(credID string) { s.refreshAfter(credID, exhaustedGap) }

// OnRecovered registers a callback invoked when a plan is not exhausted after
// a check. It may be nil.
func (s *Service) OnRecovered(f func(credID string)) {
	s.cbMu.Lock()
	s.onRecovered = f
	s.cbMu.Unlock()
}

// OnStatus registers a callback receiving the windows of every successful
// quota query (the plan_quota alert hook). It may be nil.
func (s *Service) OnStatus(f func(credID, name string, windows []map[string]any)) {
	s.cbMu.Lock()
	s.onStatus = f
	s.cbMu.Unlock()
}

func (s *Service) poll() {
	creds, err := s.db.ListCredentials()
	if err != nil {
		s.log.Error("plans: list credentials", "err", err)
		return
	}
	known := map[string]bool{}
	for _, cred := range creds {
		if _, ok := s.Kind(cred); ok {
			known[cred.ID] = true
		}
	}
	s.mu.Lock()
	for id := range s.statuses {
		if !known[id] {
			delete(s.statuses, id)
		}
	}
	s.mu.Unlock()
	for _, cred := range creds {
		plan, ok := s.Kind(cred)
		if !ok || !cred.Enabled {
			continue
		}
		s.startPlain(credPlan{cred: cred, plan: plan})
	}
}

func (s *Service) targets(which []string) []credPlan {
	creds, err := s.db.ListCredentials()
	if err != nil {
		s.log.Error("plans: list credentials", "err", err)
		return nil
	}
	wanted := map[string]bool{}
	for _, id := range which {
		wanted[id] = true
	}
	var out []credPlan
	for _, cred := range creds {
		plan, ok := s.Kind(cred)
		if !ok || !cred.Enabled {
			continue
		}
		if which != nil && !wanted[cred.ID] {
			continue
		}
		out = append(out, credPlan{cred: cred, plan: plan})
	}
	return out
}

// startPlain starts a query unless the credential is already being queried.
func (s *Service) startPlain(cp credPlan) {
	s.mu.Lock()
	if s.inflight[cp.cred.ID] != nil {
		s.mu.Unlock()
		return
	}
	fl := &flight{done: make(chan struct{})}
	s.inflight[cp.cred.ID] = fl
	s.mu.Unlock()

	go func() {
		s.fetchAndStore(cp)
		s.mu.Lock()
		delete(s.inflight, cp.cred.ID)
		s.mu.Unlock()
		close(fl.done)
	}()
}

// forceRefresh waits for an in-flight query and then runs one more, returning
// a channel closed when that fresh query is stored.
func (s *Service) forceRefresh(cp credPlan) <-chan struct{} {
	out := make(chan struct{})
	go func() {
		for {
			s.mu.Lock()
			fl := s.inflight[cp.cred.ID]
			if fl == nil {
				fl = &flight{done: make(chan struct{})}
				s.inflight[cp.cred.ID] = fl
				s.mu.Unlock()
				s.fetchAndStore(cp)
				s.mu.Lock()
				delete(s.inflight, cp.cred.ID)
				s.mu.Unlock()
				close(fl.done)
				close(out)
				return
			}
			s.mu.Unlock()
			<-fl.done
		}
	}()
	return out
}

func (s *Service) refreshAfter(credID string, gap time.Duration) {
	s.mu.Lock()
	e := s.statuses[credID]
	if e == nil || e.checkedAt == nil || nowMs()-*e.checkedAt <= gap.Milliseconds() {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	creds, err := s.db.ListCredentials()
	if err != nil {
		s.log.Error("plans: list credentials", "err", err)
		return
	}
	for _, cred := range creds {
		if cred.ID != credID {
			continue
		}
		plan, ok := s.Kind(cred)
		if !ok || !cred.Enabled {
			return
		}
		s.startPlain(credPlan{cred: cred, plan: plan})
		return
	}
}

func (s *Service) fetchAndStore(cp credPlan) {
	now := nowMs()
	quota, err := s.fetchQuota(context.Background(), planKind(cp.plan), cp.cred)

	s.mu.Lock()
	prev := s.statuses[cp.cred.ID]
	e := &entry{
		kind:       planKind(cp.plan),
		reservePct: reservePct(cp.plan),
		windowCaps: windowCaps(cp.plan),
		checkedAt:  &now,
	}
	if prev != nil {
		e.windows = prev.windows
		e.level = prev.level
		e.fetchedAt = prev.fetchedAt
	}
	if err != nil {
		msg := err.Error()
		e.err = &msg
	} else {
		e.windows = quota.Windows
		e.level = quota.Level
		e.fetchedAt = &now
	}
	e.state = computeState(e.windows, e.reservePct, e.windowCaps)
	s.statuses[cp.cred.ID] = e
	s.mu.Unlock()

	if e.state.Kind != kindExhausted {
		s.cbMu.RLock()
		cb := s.onRecovered
		s.cbMu.RUnlock()
		if cb != nil {
			cb(cp.cred.ID)
		}
	}
	if err == nil {
		s.cbMu.RLock()
		cb := s.onStatus
		s.cbMu.RUnlock()
		if cb != nil {
			cb(cp.cred.ID, cp.cred.Name, windowMaps(e.windows))
		}
	}
}

// windowMaps renders quota windows for the alert hook.
func windowMaps(windows []Window) []map[string]any {
	out := make([]map[string]any, 0, len(windows))
	for _, w := range windows {
		item := map[string]any{"name": w.Name, "used_pct": w.UsedPct}
		if w.ResetsAt != nil {
			item["resets_at"] = *w.ResetsAt
		}
		out = append(out, item)
	}
	return out
}

func (e *entry) statusMap() map[string]any {
	windows := e.windows
	if windows == nil {
		windows = []Window{}
	}
	caps := e.windowCaps
	if caps == nil {
		caps = map[string]any{}
	}
	return map[string]any{
		"kind":        e.kind,
		"reserve_pct": e.reservePct,
		"window_caps": caps,
		"windows":     windows,
		"level":       derefString(e.level),
		"fetched_at":  derefInt(e.fetchedAt),
		"error":       derefString(e.err),
		"checked_at":  derefInt(e.checkedAt),
		"state":       e.state.Kind,
	}
}

func derefString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func derefInt(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func emptyStatusMap() map[string]any {
	return map[string]any{
		"kind":        nil,
		"reserve_pct": float64(0),
		"window_caps": map[string]any{},
		"windows":     []Window{},
		"level":       nil,
		"fetched_at":  nil,
		"error":       nil,
		"checked_at":  nil,
		"state":       kindNormal,
	}
}

func computeState(windows []Window, reserve float64, caps map[string]any) State {
	now := nowMs()
	live := make([]Window, 0, len(windows))
	for _, w := range windows {
		if w.ResetsAt == nil || *w.ResetsAt > now {
			live = append(live, w)
		}
	}
	var reset *int64
	exhausted := false
	for _, w := range live {
		if w.UsedPct >= 100 {
			exhausted = true
			if w.ResetsAt != nil && (reset == nil || *w.ResetsAt > *reset) {
				reset = w.ResetsAt
			}
		}
	}
	if exhausted {
		return State{Kind: kindExhausted, ResetAt: reset}
	}
	for _, w := range live {
		if reserve > 0 && w.UsedPct >= 100-reserve {
			return State{Kind: kindReserve}
		}
		if cap, ok := caps[w.Name]; ok {
			if n, ok := number(cap); ok && w.UsedPct >= n {
				return State{Kind: kindReserve}
			}
		}
	}
	return State{Kind: kindNormal}
}

func planKind(plan map[string]any) string {
	kind, _ := plan["kind"].(string)
	return kind
}

func reservePct(plan map[string]any) float64 {
	if n, ok := number(plan["reserve_pct"]); ok {
		return n
	}
	return 0
}

func windowCaps(plan map[string]any) map[string]any {
	if caps, ok := plan["window_caps"].(map[string]any); ok {
		return caps
	}
	return map[string]any{}
}

func optionMap(options map[string]any, key string) (map[string]any, bool) {
	if options == nil {
		return nil, false
	}
	m, ok := options[key].(map[string]any)
	return m, ok
}

func validKind(kind string) bool {
	switch kind {
	case "minimax", "glm", "kimi":
		return true
	}
	return false
}

func nowMs() int64 { return time.Now().UnixMilli() }

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	}
	return 0, false
}

func integer(v any) (int64, bool) {
	f, ok := number(v)
	if !ok || math.Trunc(f) != f {
		return 0, false
	}
	return int64(f), true
}
