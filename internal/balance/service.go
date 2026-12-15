// Package balance caches pay-as-you-go balance state for credentials that
// declare options.balance. It mirrors the Erlang lg_balance service: polling,
// on-demand refresh and empty/recovered notifications.
package balance

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// Detail is one currency entry of a balance response.
type Detail struct {
	Currency string  `json:"currency"`
	Amount   float64 `json:"amount"`
}

// Status is the cached balance of a credential.
type Status struct {
	Amount    *float64 `json:"amount"`
	Currency  *string  `json:"currency"`
	Details   []Detail `json:"details"`
	FetchedAt *int64   `json:"fetched_at"`
	Error     *string  `json:"error"`
	CheckedAt *int64   `json:"checked_at"`
}

const (
	touchedGap   = 10 * time.Minute
	exhaustedGap = 2 * time.Second
	idleCheck    = time.Minute
)

// refreshGrace is the extra wait granted to Refresh beyond the upstream
// timeout; a variable so tests can shorten it.
var refreshGrace = 5 * time.Second

// Service owns the balance cache.
type Service struct {
	db      *sqlite.DB
	keyring *secret.Keyring
	cfg     *config.Resolver
	log     *slog.Logger
	client  *http.Client

	mu       sync.Mutex
	statuses map[string]*Status
	inflight map[string]*flight

	cbMu        sync.RWMutex
	onEmpty     func(credID string)
	onRecovered func(credID string)
	onStatus    func(credID, name string, amount float64, currency string, alertBelow float64)
}

type flight struct {
	done chan struct{}
}

type credBalance struct {
	cred store.Credential
	opt  map[string]any
}

// New builds a balance service.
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
		statuses: map[string]*Status{},
		inflight: map[string]*flight{},
	}
}

// Start polls balances in the background. A poll interval of 0 means balances
// are only queried after requests and on manual refresh; the loop then just
// waits.
func (s *Service) Start(ctx context.Context) {
	go func() {
		for {
			n := s.cfg.Int("balance_poll_interval_ms")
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

// Validate reports whether a balance option map is well formed.
func (s *Service) Validate(b map[string]any) bool {
	kind, ok := b["kind"].(string)
	if !ok || !validKind(kind) {
		return false
	}
	for key := range b {
		switch key {
		case "kind", "alert_below":
		default:
			return false
		}
	}
	if v, ok := b["alert_below"]; ok {
		if f, ok := number(v); !ok || f < 0 {
			return false
		}
	}
	return true
}

// Kind returns the balance option of a credential when it declares a kind.
func (s *Service) Kind(cred store.Credential) (map[string]any, bool) {
	opt, ok := optionMap(cred.Options, "balance")
	if !ok {
		return nil, false
	}
	if _, ok := opt["kind"]; !ok {
		return nil, false
	}
	return opt, true
}

// Status returns the cached status map of a credential.
func (s *Service) Status(credID string) (map[string]any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.statuses[credID]
	if st == nil {
		return nil, false
	}
	return st.statusMap(), true
}

// All lists every credential with a balance option, including ones never
// queried.
func (s *Service) All() []map[string]any {
	creds, err := s.db.ListCredentials()
	if err != nil {
		s.log.Error("balance: list credentials", "err", err)
		return []map[string]any{}
	}
	out := make([]map[string]any, 0, len(creds))
	for _, cred := range creds {
		opt, ok := s.Kind(cred)
		if !ok {
			continue
		}
		s.mu.Lock()
		st := s.statuses[cred.ID]
		refreshing := s.inflight[cred.ID] != nil
		var base map[string]any
		if st != nil {
			base = st.statusMap()
		} else {
			base = emptyStatusMap()
		}
		s.mu.Unlock()

		base["credential"] = cred.ID
		base["credential_name"] = cred.Name
		base["kind"] = kindOf(opt)
		base["alert_below"] = alertBelow(opt)
		base["refreshing"] = refreshing
		out = append(out, base)
	}
	return out
}

// Refresh queries the given credentials (nil means all) and blocks until done.
// If the deadline passes it returns with the affected entries still marked
// refreshing; their results are written when the queries finish.
func (s *Service) Refresh(which []string) {
	targets := s.targets(which)
	timeout := time.Duration(s.cfg.Int("upstream_connect_timeout_ms"))*time.Millisecond + refreshGrace
	deadline := time.Now().Add(timeout)
	pending := make([]<-chan struct{}, 0, len(targets))
	for _, cb := range targets {
		pending = append(pending, s.forceRefresh(cb))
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

// Touched refreshes in the background when the last check is older than ten
// minutes; the request path calls it after a successful request.
func (s *Service) Touched(credID string) { s.refreshAfter(credID, touchedGap) }

// Exhausted refreshes after an upstream "insufficient balance" response.
func (s *Service) Exhausted(credID string) { s.refreshAfter(credID, exhaustedGap) }

// Suggest maps a base URL host to a balance kind; "" means none.
func (s *Service) Suggest(baseURL string) string {
	host := hostOf(baseURL)
	switch host {
	case "api.deepseek.com":
		return "deepseek"
	case "api.moonshot.cn", "api.moonshot.ai":
		return "moonshot"
	case "openrouter.ai":
		return "openrouter"
	}
	return ""
}

// OnEmpty registers a callback invoked when the balance is zero or below.
func (s *Service) OnEmpty(f func(credID string)) {
	s.cbMu.Lock()
	s.onEmpty = f
	s.cbMu.Unlock()
}

// OnRecovered registers a callback invoked when the balance is positive.
func (s *Service) OnRecovered(f func(credID string)) {
	s.cbMu.Lock()
	s.onRecovered = f
	s.cbMu.Unlock()
}

func (s *Service) poll() {
	creds, err := s.db.ListCredentials()
	if err != nil {
		s.log.Error("balance: list credentials", "err", err)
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
		opt, ok := s.Kind(cred)
		if !ok || !cred.Enabled {
			continue
		}
		s.startPlain(credBalance{cred: cred, opt: opt})
	}
}

func (s *Service) targets(which []string) []credBalance {
	creds, err := s.db.ListCredentials()
	if err != nil {
		s.log.Error("balance: list credentials", "err", err)
		return nil
	}
	wanted := map[string]bool{}
	for _, id := range which {
		wanted[id] = true
	}
	var out []credBalance
	for _, cred := range creds {
		opt, ok := s.Kind(cred)
		if !ok || !cred.Enabled {
			continue
		}
		if which != nil && !wanted[cred.ID] {
			continue
		}
		out = append(out, credBalance{cred: cred, opt: opt})
	}
	return out
}

// startPlain starts a query unless the credential is already being queried.
func (s *Service) startPlain(cb credBalance) {
	s.mu.Lock()
	if s.inflight[cb.cred.ID] != nil {
		s.mu.Unlock()
		return
	}
	fl := &flight{done: make(chan struct{})}
	s.inflight[cb.cred.ID] = fl
	s.mu.Unlock()

	go func() {
		s.fetchAndStore(cb)
		s.mu.Lock()
		delete(s.inflight, cb.cred.ID)
		s.mu.Unlock()
		close(fl.done)
	}()
}

// forceRefresh waits for an in-flight query and then runs one more, returning
// a channel closed when that fresh query is stored.
func (s *Service) forceRefresh(cb credBalance) <-chan struct{} {
	out := make(chan struct{})
	go func() {
		for {
			s.mu.Lock()
			fl := s.inflight[cb.cred.ID]
			if fl == nil {
				fl = &flight{done: make(chan struct{})}
				s.inflight[cb.cred.ID] = fl
				s.mu.Unlock()
				s.fetchAndStore(cb)
				s.mu.Lock()
				delete(s.inflight, cb.cred.ID)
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
	st := s.statuses[credID]
	if st == nil || st.CheckedAt == nil || nowMs()-*st.CheckedAt <= gap.Milliseconds() {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	creds, err := s.db.ListCredentials()
	if err != nil {
		s.log.Error("balance: list credentials", "err", err)
		return
	}
	for _, cred := range creds {
		if cred.ID != credID {
			continue
		}
		opt, ok := s.Kind(cred)
		if !ok || !cred.Enabled {
			return
		}
		s.startPlain(credBalance{cred: cred, opt: opt})
		return
	}
}

func (s *Service) fetchAndStore(cb credBalance) {
	now := nowMs()
	result, err := s.fetchBalance(context.Background(), kindOf(cb.opt), cb.cred)

	s.mu.Lock()
	prev := s.statuses[cb.cred.ID]
	st := &Status{CheckedAt: &now}
	if prev != nil {
		st.Amount = prev.Amount
		st.Currency = prev.Currency
		st.Details = prev.Details
		st.FetchedAt = prev.FetchedAt
	}
	if err != nil {
		msg := err.Error()
		st.Error = &msg
	} else {
		st.Amount = result.Amount
		st.Currency = result.Currency
		st.Details = result.Details
		st.FetchedAt = &now
	}
	s.statuses[cb.cred.ID] = st
	s.mu.Unlock()

	if st.Amount == nil {
		return
	}
	var onEmpty, onRecovered func(string)
	var onStatus func(string, string, float64, string, float64)
	s.cbMu.RLock()
	onEmpty, onRecovered, onStatus = s.onEmpty, s.onRecovered, s.onStatus
	s.cbMu.RUnlock()
	if *st.Amount <= 0 {
		if onEmpty != nil {
			onEmpty(cb.cred.ID)
		}
	} else if onRecovered != nil {
		onRecovered(cb.cred.ID)
	}
	if onStatus != nil {
		if below, ok := number(cb.opt["alert_below"]); ok {
			currency, _ := derefString(st.Currency).(string)
			onStatus(cb.cred.ID, cb.cred.Name, *st.Amount, currency, below)
		}
	}
}

// OnStatus registers a callback receiving every non-nil balance whose
// credential declares alert_below (the balance_low alert hook).
func (s *Service) OnStatus(f func(credID, name string, amount float64, currency string, alertBelow float64)) {
	s.cbMu.Lock()
	s.onStatus = f
	s.cbMu.Unlock()
}

func (st *Status) statusMap() map[string]any {
	details := st.Details
	if details == nil {
		details = []Detail{}
	}
	return map[string]any{
		"amount":     derefFloat(st.Amount),
		"currency":   derefString(st.Currency),
		"details":    details,
		"fetched_at": derefInt(st.FetchedAt),
		"error":      derefString(st.Error),
		"checked_at": derefInt(st.CheckedAt),
	}
}

func derefFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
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
		"amount":     nil,
		"currency":   nil,
		"details":    []Detail{},
		"fetched_at": nil,
		"error":      nil,
		"checked_at": nil,
	}
}

func kindOf(opt map[string]any) string {
	kind, _ := opt["kind"].(string)
	return kind
}

func alertBelow(opt map[string]any) any {
	if v, ok := opt["alert_below"]; ok {
		return v
	}
	return nil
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
	case "deepseek", "moonshot", "openrouter", "newapi":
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
