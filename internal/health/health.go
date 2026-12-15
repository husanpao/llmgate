// Package health tracks per-target upstream attempt outcomes (lg_health).
//
// Success and failure counters are bucketed per minute over the last five
// minutes; the latest success and error per {credential, upstream model} are
// kept for a day. Probes (optional active checks) are stored per credential.
package health

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/husanpao/llmgate/internal/routing"
)

const (
	windowMinutes = 5
	lastTTLms     = 24 * 3600 * 1000
)

// Target identifies one upstream attempt target.
type Target struct {
	Credential string
	Model      string
}

// CredentialInfo is the part of a credential the snapshot needs.
type CredentialInfo struct {
	ID             string
	Name           string
	Protocol       string
	MaxConcurrency int
}

// ProbeFunc performs one active probe and returns (result, message, latencyMs);
// result is "ok" or an error kind. It must honour ctx.
type ProbeFunc func(ctx context.Context, credID string) (string, string, int64)

// Options wires the service.
type Options struct {
	Now         func() int64
	Targets     func() []Target
	Credentials func() []CredentialInfo
	Cooldown    *routing.Cooldown
	// PlanState reports normal | reserve | exhausted for plan credentials and
	// nil for plain ones.
	PlanState func(credID string) any
	Inflight  func(credID string) int
	Queued    func(credID string) int
	Probe     ProbeFunc
}

// Service is the in-memory health table.
type Service struct {
	now         func() int64
	targets     func() []Target
	credentials func() []CredentialInfo
	cooldown    *routing.Cooldown
	planState   func(string) any
	inflight    func(string) int
	queued      func(string) int
	probe       ProbeFunc

	mu     sync.RWMutex
	win    map[winKey]*window
	lastOK map[Target]int64
	lastEr map[Target]lastError
	probes map[string]Probe
}

type winKey struct {
	target Target
	minute int64
}

type window struct {
	ok     int64
	err    int64
	sumMs  int64
	byKind map[string]int64
}

type lastError struct {
	at      int64
	kind    string
	message string
}

// Probe is one stored probe result.
type Probe struct {
	Credential string
	At         int64
	Result     string
	Message    string
	LatencyMs  int64
}

// New builds the service.
func New(o Options) *Service {
	now := o.Now
	if now == nil {
		now = func() int64 { return time.Now().UnixMilli() }
	}
	return &Service{
		now:         now,
		targets:     o.Targets,
		credentials: o.Credentials,
		cooldown:    o.Cooldown,
		planState:   o.PlanState,
		inflight:    o.Inflight,
		queued:      o.Queued,
		probe:       o.Probe,
		win:         map[winKey]*window{},
		lastOK:      map[Target]int64{},
		lastEr:      map[Target]lastError{},
		probes:      map[string]Probe{},
	}
}

// Record stores one upstream attempt. outcome is "ok" or an error kind.
func (s *Service) Record(t Target, outcome string, durationMs int64, message string) {
	now := s.now()
	key := winKey{target: t, minute: now / 60000}
	s.mu.Lock()
	w := s.win[key]
	if w == nil {
		w = &window{byKind: map[string]int64{}}
		s.win[key] = w
	}
	w.sumMs += durationMs
	if outcome == "ok" {
		w.ok++
		s.lastOK[t] = now
	} else {
		w.err++
		w.byKind[outcome]++
		s.lastEr[t] = lastError{at: now, kind: outcome, message: message}
	}
	s.mu.Unlock()
}

// Snapshot renders every configured or recently observed target.
func (s *Service) Snapshot() []map[string]any {
	now := s.now()
	from := now/60000 - windowMinutes + 1
	creds := map[string]CredentialInfo{}
	if s.credentials != nil {
		for _, c := range s.credentials() {
			creds[c.ID] = c
		}
	}

	s.mu.Lock()
	type row struct {
		key winKey
		win window
	}
	var rows []row
	for k, w := range s.win {
		if k.minute < from {
			delete(s.win, k)
			continue
		}
		copied := window{ok: w.ok, err: w.err, sumMs: w.sumMs, byKind: make(map[string]int64, len(w.byKind))}
		for kind, n := range w.byKind {
			copied.byKind[kind] = n
		}
		rows = append(rows, row{key: k, win: copied})
	}
	for t, at := range s.lastOK {
		if at < now-lastTTLms {
			delete(s.lastOK, t)
		}
	}
	for t, e := range s.lastEr {
		if e.at < now-lastTTLms {
			delete(s.lastEr, t)
		}
	}
	seen := map[Target]bool{}
	for _, r := range rows {
		seen[r.key.target] = true
	}
	for t := range s.lastOK {
		seen[t] = true
	}
	for t := range s.lastEr {
		seen[t] = true
	}
	lastOK := make(map[Target]int64, len(s.lastOK))
	for t, at := range s.lastOK {
		lastOK[t] = at
	}
	lastEr := make(map[Target]lastError, len(s.lastEr))
	for t, e := range s.lastEr {
		lastEr[t] = e
	}
	s.mu.Unlock()

	if s.targets != nil {
		for _, t := range s.targets() {
			seen[t] = true
		}
	}
	list := make([]Target, 0, len(seen))
	for t := range seen {
		list = append(list, t)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Credential != list[j].Credential {
			return list[i].Credential < list[j].Credential
		}
		return list[i].Model < list[j].Model
	})

	byTarget := map[Target][]row{}
	for _, r := range rows {
		byTarget[r.key.target] = append(byTarget[r.key.target], r)
	}

	out := make([]map[string]any, 0, len(list))
	for _, t := range list {
		cred, ok := creds[t.Credential]
		if !ok {
			continue
		}
		var okN, errN, sumMs int64
		kinds := map[string]int64{}
		for _, r := range byTarget[t] {
			okN += r.win.ok
			errN += r.win.err
			sumMs += r.win.sumMs
			for kind, n := range r.win.byKind {
				kinds[kind] += n
			}
		}
		row := map[string]any{
			"credential":      t.Credential,
			"credential_name": cred.Name,
			"protocol":        cred.Protocol,
			"upstream_model":  t.Model,
			"ok":              okN,
			"errors":          errN,
			"error_kinds":     kinds,
			"cooldown_ms":     int64(0),
			"cooldown":        nil,
			"concurrency":     nil,
			"plan_state":      nil,
		}
		if total := okN + errN; total > 0 {
			row["success_rate"] = float64(okN) / float64(total)
			row["avg_ms"] = (sumMs + total/2) / total
		} else {
			row["success_rate"] = nil
			row["avg_ms"] = nil
		}
		if s.cooldown != nil {
			if info := s.cooldown.Info(t.Credential, t.Model); info != nil {
				row["cooldown"] = info
				if v, ok := info["remaining_ms"].(int64); ok {
					row["cooldown_ms"] = v
				}
			}
		}
		if cred.MaxConcurrency > 0 {
			inflight, queued := 0, 0
			if s.inflight != nil {
				inflight = s.inflight(t.Credential)
			}
			if s.queued != nil {
				queued = s.queued(t.Credential)
			}
			row["concurrency"] = map[string]any{
				"inflight": inflight, "queued": queued, "max": cred.MaxConcurrency,
			}
		}
		if s.planState != nil {
			row["plan_state"] = s.planState(t.Credential)
		}
		if e, ok := lastEr[t]; ok {
			row["last_error"] = map[string]any{"at": e.at, "kind": e.kind, "message": e.message}
		} else {
			row["last_error"] = nil
		}
		if at, ok := lastOK[t]; ok {
			row["last_ok_at"] = at
		} else {
			row["last_ok_at"] = nil
		}
		out = append(out, row)
	}
	return out
}

// Probes lists the latest probe per credential.
func (s *Service) Probes() []map[string]any {
	s.mu.RLock()
	list := make([]Probe, 0, len(s.probes))
	for _, p := range s.probes {
		list = append(list, p)
	}
	s.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Credential < list[j].Credential })
	out := make([]map[string]any, 0, len(list))
	for _, p := range list {
		out = append(out, map[string]any{
			"credential": p.Credential,
			"at":         p.At,
			"result":     p.Result,
			"message":    p.Message,
			"latency_ms": p.LatencyMs,
		})
	}
	return out
}

// ProbeNow probes the given credentials (all when which is nil) and returns the
// stored results. Without a probe hook it only reports what is already known.
func (s *Service) ProbeNow(ctx context.Context, which []string) []map[string]any {
	if s.probe == nil {
		return s.Probes()
	}
	ids := which
	if len(ids) == 0 {
		ids = nil
		if s.credentials != nil {
			for _, c := range s.credentials() {
				ids = append(ids, c.ID)
			}
		}
	}
	var wg sync.WaitGroup
	for _, id := range ids {
		id := id
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, message, latency := s.probe(ctx, id)
			s.mu.Lock()
			s.probes[id] = Probe{Credential: id, At: s.now(), Result: result, Message: message, LatencyMs: latency}
			s.mu.Unlock()
		}()
	}
	wg.Wait()
	return s.Probes()
}
