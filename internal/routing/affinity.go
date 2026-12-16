package routing

import (
	"sync"
	"time"
)

// Session affinity keeps a conversation on the upstream target that answered it
// last, so the upstream prompt cache keeps hitting (lg_affinity.erl).
const (
	affinityIdleMS     = 30 * 60000
	affinityCacheWorth = 1024
	affinityCacheCold  = 5 * 60000
)

// AffinityEntry is the last successful target of one {route, session}.
type AffinityEntry struct {
	Credential string
	Model      string
	LastAt     int64
	CacheRead  int64
}

type affinityKey struct {
	Route   string
	Session string
}

type affinityTable struct {
	mu      sync.Mutex
	entries map[affinityKey]AffinityEntry
	now     func() int64
}

func newAffinityTable() *affinityTable {
	return &affinityTable{
		entries: map[affinityKey]AffinityEntry{},
		now:     func() int64 { return time.Now().UnixMilli() },
	}
}

func (a *affinityTable) get(route, session string) (AffinityEntry, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := affinityKey{route, session}
	e, ok := a.entries[k]
	if !ok {
		return AffinityEntry{}, false
	}
	// The reference sweeps idle entries once a minute; expiring lazily keeps the
	// same 30 minute horizon without a background goroutine.
	if a.now()-e.LastAt >= affinityIdleMS {
		delete(a.entries, k)
		return AffinityEntry{}, false
	}
	return e, true
}

func (a *affinityTable) put(route, session, credential, model string, cacheRead int64) {
	if session == "" {
		return
	}
	a.mu.Lock()
	a.entries[affinityKey{route, session}] = AffinityEntry{
		Credential: credential, Model: model, LastAt: a.now(), CacheRead: cacheRead,
	}
	a.mu.Unlock()
}

// Sticky reorders candidates so the session's previous target is tried first
// (lg_affinity:choose/5). It returns the new order, the affinity status
// ("hit" | "miss" | "broken:<reason>" | "off") and the previous entry, if any.
func (t *Table) Sticky(route, session, mode string, newTurn bool, cands []Candidate) ([]Candidate, string, *AffinityEntry) {
	if mode == "" {
		mode = "auto"
	}
	if mode == "off" {
		return cands, "off", nil
	}
	if session == "" {
		return cands, "miss", nil
	}
	entry, ok := t.aff.get(route, session)
	if !ok {
		return cands, "miss", nil
	}
	prev := entry
	idx := -1
	for i, c := range cands {
		if c.Credential.ID == entry.Credential && c.UpstreamModel == entry.Model {
			idx = i
			break
		}
	}
	if idx < 0 {
		return cands, "broken:target_gone", &prev
	}
	keep := mode == "session" || !newTurn ||
		(entry.CacheRead >= affinityCacheWorth && t.aff.now()-entry.LastAt < affinityCacheCold)
	reason := t.affinityUnusable(cands[idx])
	if keep && reason == "" {
		reordered := make([]Candidate, 0, len(cands))
		reordered = append(reordered, cands[idx])
		reordered = append(reordered, cands[:idx]...)
		reordered = append(reordered, cands[idx+1:]...)
		return reordered, "hit", &prev
	}
	if mode == "auto" && newTurn {
		if reason == "" {
			return cands, "broken:cache_cold", &prev
		}
		return cands, "broken:" + reason, &prev
	}
	return cands, "broken:" + reason, &prev
}

// SetAffinityUsable installs the "can this sticky target serve now" hook; it
// returns "" when usable or the broken reason (cooling / plan_window_full /
// concurrency_full). Cooldown is always checked before the hook.
func (t *Table) SetAffinityUsable(fn func(Candidate) string) {
	t.mu.Lock()
	t.affUsable = fn
	t.mu.Unlock()
}

func (t *Table) affinityUnusable(cand Candidate) string {
	if t.cd.Cooling(cand.Credential.ID, cand.UpstreamModel) {
		return "cooling"
	}
	t.mu.Lock()
	fn := t.affUsable
	t.mu.Unlock()
	if fn != nil {
		return fn(cand)
	}
	return ""
}

// AffinityPut records the target that answered a request successfully.
func (t *Table) AffinityPut(route, session, credential, model string, cacheRead int64) {
	t.aff.put(route, session, credential, model, cacheRead)
}
