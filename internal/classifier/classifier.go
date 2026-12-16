// Package classifier answers the intent conditions of route rules
// (lg_rules:ask/5): it calls the route's classifier, the local Laya / small
// model services or the decision_route engine, parses the 1-based answer and
// never fails the request when classification is unavailable or times out.
package classifier

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// intentTTL is how long one {judge, intents, message} answer stays cached
	// (lg_rules ?INTENT_TTL_MS).
	intentTTL = 10 * time.Minute
	// breakerFails / breakerOpenMs open the judge circuit after repeated errors.
	breakerFails  = 3
	breakerOpenMs = 30 * time.Second
	// maxText is how much of the user message the classifier prompt includes.
	maxText = 4096
	// maxResponse bounds one judge HTTP reply.
	maxResponse = 4 << 20
)

// Route call kinds.
const (
	RouteChat      = "chat"
	RouteSystemOne = "systemone"
)

// RouteFunc calls one route by name and returns the raw upstream reply. Chat
// calls receive an OpenAI chat body; systemone calls receive a System One body.
type RouteFunc func(ctx context.Context, kind, route string, body map[string]any, timeout time.Duration) (string, error)

// Settings is the subset of config.Resolver the classifier reads at call time.
type Settings interface {
	Int(key string) int64
	Float(key string) float64
	Bool(key string) bool
	Str(key string) string
}

// Result is one classification outcome. Answer is 1-based, 0 meaning "none of
// them" or that the judge failed; Error is set when the judge did not answer.
type Result struct {
	Answer     int
	MS         int64
	Reply      string
	Error      string
	Cached     bool
	Shared     bool
	Classifier string
	LocalError string
	LocalBy    string
}

// Service classifies one message against an ordered intent list.
type Service struct {
	settings Settings
	route    RouteFunc
	client   *http.Client
	now      func() time.Time

	mu       sync.Mutex
	cache    map[string]cacheEntry
	flights  map[string]*flight
	breakers map[string]*breaker
}

type cacheEntry struct {
	result  Result
	expires time.Time
}

type flight struct {
	done   chan struct{}
	result Result
}

type breaker struct {
	fails     int
	openUntil time.Time
	probing   bool
}

// New builds a classifier. route may be nil when only the local services are
// used; client may be nil for the default HTTP client.
func New(settings Settings, route RouteFunc, client *http.Client) *Service {
	if client == nil {
		client = &http.Client{}
	}
	return &Service{
		settings: settings,
		route:    route,
		client:   client,
		now:      time.Now,
		cache:    map[string]cacheEntry{},
		flights:  map[string]*flight{},
		breakers: map[string]*breaker{},
	}
}

// Classify evaluates the route options for one user message. intents must be
// non-empty; the caller only invokes it when some rule needs a classification.
func (s *Service) Classify(ctx context.Context, opts map[string]any, text string, intents []string) Result {
	if len(intents) == 0 {
		return Result{}
	}
	engine := "llm"
	if v, ok := opts["intent_engine"].(string); ok && v != "" {
		engine = v
	}
	classifier := stringOption(opts, "classifier")
	decisionRoute := stringOption(opts, "decision_route")
	style := decisionStyle(stringOption(opts, "decision_style"))

	switch {
	case engine == "systemone" && decisionRoute != "":
		return s.askSystemOne(ctx, decisionRoute, style, classifier, intents, text)
	case engine == "laya":
		return s.askLaya(ctx, classifier, intents, text)
	case engine == "slm":
		return s.askSLM(ctx, classifier, intents, text)
	case classifier == "":
		return Result{Error: "no classifier"}
	default:
		return s.askLLM(ctx, classifier, intents, text)
	}
}

// ---------------------------------------------------------------- judges ----

func (s *Service) askLLM(ctx context.Context, classifier string, intents []string, text string) Result {
	timeout := s.timeout("intent_timeout_ms")
	key := cacheKey("llm", classifier, "", intents, text)
	if result, ok := s.cached(key); ok {
		return result
	}
	return s.shared(ctx, key, classifier, timeout, func() Result {
		system, user := Prompt(intents, text)
		body := map[string]any{
			"model":       classifier,
			"stream":      false,
			"max_tokens":  1024,
			"temperature": 0,
			"messages": []any{
				map[string]any{"role": "system", "content": system},
				map[string]any{"role": "user", "content": user},
			},
		}
		started := s.now()
		callCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		reply, err := s.guarded(classifier, func() (string, error) {
			if s.route == nil {
				return "", errors.New("classifier route not found")
			}
			return s.route(callCtx, RouteChat, classifier, body, timeout)
		})
		if callCtx.Err() == context.DeadlineExceeded {
			err = errors.New("timeout")
		}
		elapsed := s.now().Sub(started).Milliseconds()
		if err != nil {
			return Result{Error: err.Error(), MS: elapsed, Classifier: classifier}
		}
		result := Result{
			Answer:     ParseAnswer(reply, len(intents)),
			MS:         elapsed,
			Reply:      replySummary(reply),
			Classifier: classifier,
		}
		s.store(key, result)
		return result
	})
}

func (s *Service) askLaya(ctx context.Context, classifier string, intents []string, text string) Result {
	if !s.settings.Bool("laya_enabled") {
		if classifier != "" {
			return s.askLLM(ctx, classifier, intents, text)
		}
		return Result{Error: "laya disabled", Classifier: "laya"}
	}
	key := cacheKey("laya", "", "", intents, text)
	if result, ok := s.cached(key); ok {
		return result
	}
	timeout := s.timeout("laya_timeout_ms")
	started := s.now()
	body := decisionRequest(styleNoul, intents, text, 800)
	url := s.settings.Str("laya_url")
	var raw []byte
	var err error
	if url == "" {
		err = errors.New("laya_url not set")
	} else {
		raw, err = s.postJSON(ctx, endpoint(url, "/v1/systemone"), body, timeout)
	}
	var answer decisionAnswer
	if err == nil {
		answer, err = parseDecision(styleNoul, intents, raw, s.settings.Float("laya_min_prob"))
	}
	elapsed := s.now().Sub(started).Milliseconds()
	if err != nil {
		return s.localFallback(ctx, classifier, "laya", err.Error(), intents, text, elapsed, false)
	}
	result := Result{Answer: answer.answer, MS: elapsed, Reply: answer.reply, Classifier: "laya"}
	s.store(key, result)
	return result
}

func (s *Service) askSLM(ctx context.Context, classifier string, intents []string, text string) Result {
	if !s.settings.Bool("slm_enabled") || s.settings.Str("slm_url") == "" {
		if classifier != "" {
			return s.askLLM(ctx, classifier, intents, text)
		}
		return Result{Error: "local small model disabled", Classifier: "slm"}
	}
	if len(intents) > slmMaxIntents {
		return s.localFallback(ctx, classifier, "slm",
			fmt.Sprintf("too many intents for the small model (max %d)", slmMaxIntents), intents, text, 0, false)
	}
	key := cacheKey("slm", "", "", intents, text)
	if result, ok := s.cached(key); ok {
		return result
	}
	timeout := s.timeout("slm_timeout_ms")
	body := map[string]any{
		"messages":             slmPrompt(intents, text),
		"temperature":          0,
		"stream":               false,
		"max_tokens":           1,
		"logprobs":             true,
		"top_logprobs":         20,
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
	}
	if model := s.settings.Str("slm_model"); model != "" {
		body["model"] = model
	}
	started := s.now()
	raw, err := s.postJSON(ctx, endpoint(s.settings.Str("slm_url"), "/v1/chat/completions"), body, timeout)
	var answer decisionAnswer
	if err == nil {
		answer, err = parseSLM(intents, raw, s.settings.Float("slm_min_prob"))
	}
	elapsed := s.now().Sub(started).Milliseconds()
	if err != nil {
		return s.localFallback(ctx, classifier, "slm", err.Error(), intents, text, elapsed, false)
	}
	result := Result{Answer: answer.answer, MS: elapsed, Reply: answer.reply, Classifier: "slm"}
	s.store(key, result)
	return result
}

func (s *Service) askSystemOne(ctx context.Context, route, style, classifier string, intents []string, text string) Result {
	timeout := s.timeout("decision_timeout_ms")
	wait := timeout
	if classifier != "" {
		wait += s.timeout("intent_timeout_ms")
	}
	key := cacheKey("systemone", route, style, intents, text)
	if result, ok := s.cached(key); ok {
		return result
	}
	return s.shared(ctx, key, route, wait, func() Result {
		body := decisionRequest(style, intents, text, maxText)
		body["model"] = route
		started := s.now()
		callCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		raw, err := s.guarded(route, func() (string, error) {
			if s.route == nil {
				return "", errors.New("classifier route not found")
			}
			return s.route(callCtx, RouteSystemOne, route, body, timeout)
		})
		if callCtx.Err() == context.DeadlineExceeded {
			err = errors.New("timeout")
		}
		var answer decisionAnswer
		if err == nil {
			answer, err = parseDecision(style, intents, []byte(raw), s.settings.Float("decision_min_prob"))
		}
		elapsed := s.now().Sub(started).Milliseconds()
		if err != nil {
			return s.localFallback(ctx, classifier, route, err.Error(), intents, text, elapsed, true)
		}
		result := Result{Answer: answer.answer, MS: elapsed, Reply: answer.reply, Classifier: route}
		s.store(key, result)
		return result
	})
}

// localFallback asks the configured classifier route when a local judge fails
// (lg_rules:ask_laya/4, ask_slm/4 and ask_systemone/5).
func (s *Service) localFallback(ctx context.Context, classifier, local string,
	reason string, intents []string, text string, elapsed int64, byLocal bool) Result {

	if classifier == "" {
		return Result{Error: reason, MS: elapsed, Classifier: local}
	}
	result := s.askLLM(ctx, classifier, intents, text)
	result.LocalError = reason
	if byLocal {
		result.LocalBy = local
	}
	result.MS = elapsed
	return result
}

// ------------------------------------------------------------- plumbing ----

func (s *Service) shared(ctx context.Context, key, classifier string, timeout time.Duration, ask func() Result) (result Result) {
	s.mu.Lock()
	if existing, ok := s.flights[key]; ok {
		s.mu.Unlock()
		return waitFlight(existing, classifier, timeout)
	}
	current := &flight{done: make(chan struct{})}
	s.flights[key] = current
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		current.result = result
		delete(s.flights, key)
		close(current.done)
		s.mu.Unlock()
	}()
	return ask()
}

func waitFlight(f *flight, classifier string, timeout time.Duration) Result {
	started := time.Now()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-f.done:
		result := f.result
		result.MS = time.Since(started).Milliseconds()
		result.Shared = true
		return result
	case <-timer.C:
		return Result{Error: "timeout", MS: time.Since(started).Milliseconds(), Shared: true, Classifier: classifier}
	}
}

func (s *Service) cached(key string) (Result, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.cache[key]
	if !ok {
		return Result{}, false
	}
	if s.now().After(entry.expires) {
		delete(s.cache, key)
		return Result{}, false
	}
	result := entry.result
	result.Cached = true
	result.MS = 0
	return result, true
}

func (s *Service) store(key string, result Result) {
	s.mu.Lock()
	now := s.now()
	if len(s.cache) >= 1024 {
		for k, entry := range s.cache {
			if now.After(entry.expires) {
				delete(s.cache, k)
			}
		}
	}
	s.cache[key] = cacheEntry{result: result, expires: now.Add(intentTTL)}
	s.mu.Unlock()
}

// breakerAllow reports whether judge name may be called now. Once the open
// window elapses a single trial request is let through.
func (s *Service) breakerAllow(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.breakers[name]
	if b == nil {
		return true
	}
	now := s.now()
	if now.Before(b.openUntil) {
		return false
	}
	if !b.openUntil.IsZero() {
		if b.probing {
			return false
		}
		b.probing = true
	}
	return true
}

func (s *Service) breakerResult(name string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.breakers[name]
	if b == nil {
		b = &breaker{}
		s.breakers[name] = b
	}
	if ok {
		b.fails = 0
		b.openUntil = time.Time{}
		b.probing = false
		return
	}
	if b.probing {
		// A failed half-open trial reopens the circuit.
		b.openUntil = s.now().Add(breakerOpenMs)
		b.probing = false
		return
	}
	b.fails++
	if b.fails >= breakerFails {
		b.openUntil = s.now().Add(breakerOpenMs)
	}
}

func (s *Service) guarded(name string, call func() (string, error)) (string, error) {
	if !s.breakerAllow(name) {
		return "", errors.New("classifier circuit open")
	}
	reply, err := call()
	s.breakerResult(name, err == nil)
	return reply, err
}

func (s *Service) timeout(key string) time.Duration {
	ms := s.settings.Int(key)
	if ms <= 0 {
		ms = 8000
	}
	return time.Duration(ms) * time.Millisecond
}

func (s *Service) postJSON(ctx context.Context, url string, body map[string]any, timeout time.Duration) ([]byte, error) {
	if url == "" {
		return nil, errors.New("url not set")
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, errors.New("request encoding failed")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, errors.New("timeout")
		}
		return nil, errors.New(err.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, errors.New(err.Error())
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, clipRunes(string(data), 200))
	}
	return data, nil
}

func endpoint(base, path string) string {
	base = strings.TrimSuffix(base, "/")
	if base == "" {
		return ""
	}
	return base + path
}

func stringOption(opts map[string]any, key string) string {
	if v, ok := opts[key].(string); ok {
		return v
	}
	return ""
}

func cacheKey(engine, route, style string, intents []string, text string) string {
	h := sha256.New()
	for _, part := range []string{engine, "\x00", route, "\x00", style, "\x00", strconv.Itoa(len(intents)), "\x00"} {
		_, _ = h.Write([]byte(part))
	}
	for _, intent := range intents {
		_, _ = h.Write([]byte(intent))
		_, _ = h.Write([]byte{0})
	}
	_, _ = h.Write([]byte(text))
	return hex.EncodeToString(h.Sum(nil))
}
