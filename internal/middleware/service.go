// Package middleware implements the gateway middleware catalogue, store and
// runtime (lg_middleware / lg_middlewares): model mapping, parameter override,
// system prompt, sensitive-word guard and the remote-node stub, applied at the
// on_request / on_event / on_response hook points.
package middleware

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/platform/id"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// Item is one stored middleware entry.
type Item struct {
	ID        string
	Name      string
	Impl      string
	Options   map[string]any
	Routes    any // "all" or []string
	Position  int64
	Enabled   bool
	CreatedAt int64
	UpdatedAt int64
}

// Error is a validation failure rendered as 400.
type Error struct {
	Missing string
	Invalid string
	Message string
}

func (e *Error) Error() string {
	if e.Missing != "" {
		return "Missing field: " + e.Missing
	}
	if e.Invalid != "" {
		return "Invalid field: " + e.Invalid
	}
	return e.Message
}

// ErrNotFound reports a missing middleware entry.
var ErrNotFound = errors.New("not_found")

// Stat is one entry's runtime counters.
type Stat struct {
	Calls    int64
	Failures int64
	Slow     int64
	TotalUs  int64
	LastErr  map[string]any
}

// Service stores middleware entries and runs them.
type Service struct {
	db  *sqlite.DB
	cfg *config.Resolver
	log *slog.Logger

	mu    sync.RWMutex
	items []Item
	stats map[string]*Stat
}

// New builds the service and loads the stored entries.
func New(db *sqlite.DB, cfg *config.Resolver, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{db: db, cfg: cfg, log: log, stats: map[string]*Stat{}}
	_, _ = s.Reload()
	return s
}

// Reload refreshes the in-memory chain from the store.
func (s *Service) Reload() ([]Item, error) {
	items, err := s.List()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.items = items
	s.mu.Unlock()
	return items, nil
}

// List returns the entries ordered by position then name.
func (s *Service) List() ([]Item, error) {
	rows, err := s.db.SQLDB().Query(`SELECT id, name, impl, options, routes, position, enabled,
		created_at, updated_at FROM middleware`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Item{}
	for rows.Next() {
		var it Item
		var options, routes string
		var enabled int
		if err := rows.Scan(&it.ID, &it.Name, &it.Impl, &options, &routes, &it.Position, &enabled,
			&it.CreatedAt, &it.UpdatedAt); err != nil {
			return nil, err
		}
		it.Enabled = enabled != 0
		it.Options = map[string]any{}
		_ = json.Unmarshal([]byte(options), &it.Options)
		var routeList any
		if json.Unmarshal([]byte(routes), &routeList) == nil {
			it.Routes = routeList
		} else {
			it.Routes = "all"
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Position != out[j].Position {
			return out[i].Position < out[j].Position
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ToMap renders one entry for the API.
func ToMap(it Item) map[string]any {
	options := it.Options
	if options == nil {
		options = map[string]any{}
	}
	routes := it.Routes
	if routes == nil {
		routes = "all"
	}
	return map[string]any{
		"id":         it.ID,
		"name":       it.Name,
		"impl":       it.Impl,
		"options":    options,
		"routes":     routes,
		"position":   it.Position,
		"enabled":    it.Enabled,
		"created_at": it.CreatedAt,
		"updated_at": it.UpdatedAt,
	}
}

// HooksFor lists the hooks an entry actually runs.
func HooksFor(impl string, options map[string]any) []string {
	spec, ok := builtins[impl]
	if !ok {
		return []string{}
	}
	if spec.hooksFor != nil {
		return spec.hooksFor(options)
	}
	return spec.hooks
}

// Exists reports whether an implementation is registered.
func Exists(impl string) bool {
	_, ok := builtins[impl]
	return ok
}

// Create validates and stores an entry.
func (s *Service) Create(in map[string]any) (Item, error) {
	now := time.Now().UnixMilli()
	it := Item{ID: id.New("mw"), Routes: "all", Enabled: true, CreatedAt: now, UpdatedAt: now,
		Options: map[string]any{}}
	if err := s.apply(&it, in, true); err != nil {
		return Item{}, err
	}
	if err := s.save(it); err != nil {
		return Item{}, err
	}
	_, _ = s.Reload()
	return it, nil
}

// Update applies a partial update; impl cannot change.
func (s *Service) Update(mid string, in map[string]any) (Item, error) {
	it, err := s.get(mid)
	if err != nil {
		return Item{}, err
	}
	delete(in, "impl")
	if err := s.apply(&it, in, false); err != nil {
		return Item{}, err
	}
	it.UpdatedAt = time.Now().UnixMilli()
	if err := s.save(it); err != nil {
		return Item{}, err
	}
	_, _ = s.Reload()
	return it, nil
}

// Delete removes an entry.
func (s *Service) Delete(mid string) error {
	if _, err := s.get(mid); err != nil {
		return err
	}
	if _, err := s.db.SQLDB().Exec(`DELETE FROM middleware WHERE id = ?`, mid); err != nil {
		return err
	}
	_, _ = s.Reload()
	return nil
}

func (s *Service) get(mid string) (Item, error) {
	items, err := s.List()
	if err != nil {
		return Item{}, err
	}
	for _, it := range items {
		if it.ID == mid {
			return it, nil
		}
	}
	return Item{}, ErrNotFound
}

var (
	namePattern  = regexp.MustCompile(`^.{1,64}$`)
	routePattern = regexp.MustCompile(`^[^/]+$`)
)

func (s *Service) apply(it *Item, in map[string]any, create bool) error {
	if raw, ok := in["name"]; ok {
		name, ok := raw.(string)
		if !ok || name == "" || !namePattern.MatchString(name) {
			return &Error{Invalid: "name"}
		}
		it.Name = name
	} else if create {
		return &Error{Missing: "name"}
	}
	if raw, ok := in["impl"]; ok {
		impl, ok := raw.(string)
		if !ok {
			return &Error{Invalid: "impl"}
		}
		if _, found := builtins[impl]; !found {
			return &Error{Invalid: "impl"}
		}
		it.Impl = impl
	} else if create {
		return &Error{Missing: "impl"}
	}
	if raw, ok := in["options"]; ok {
		options, ok := raw.(map[string]any)
		if !ok {
			return &Error{Invalid: "options"}
		}
		it.Options = options
	}
	if err := validateOptions(it.Impl, it.Options); err != nil {
		return err
	}
	if raw, ok := in["routes"]; ok {
		switch v := raw.(type) {
		case string:
			if v != "all" {
				return &Error{Invalid: "routes"}
			}
			it.Routes = "all"
		case []any:
			out := make([]string, 0, len(v))
			for _, item := range v {
				name, ok := item.(string)
				if !ok || !routePattern.MatchString(name) {
					return &Error{Invalid: "routes"}
				}
				out = append(out, name)
			}
			sort.Strings(out)
			it.Routes = dedupe(out)
		default:
			return &Error{Invalid: "routes"}
		}
	}
	if raw, ok := in["position"]; ok {
		if n, ok := toInt(raw); ok {
			it.Position = n
		} else {
			return &Error{Invalid: "position"}
		}
	}
	if raw, ok := in["enabled"]; ok {
		v, ok := raw.(bool)
		if !ok {
			return &Error{Invalid: "enabled"}
		}
		it.Enabled = v
	}
	return nil
}

func (s *Service) save(it Item) error {
	options, _ := json.Marshal(it.Options)
	routes, _ := json.Marshal(it.Routes)
	_, err := s.db.SQLDB().Exec(`INSERT INTO middleware
		(id, name, impl, options, routes, position, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, impl = excluded.impl,
		  options = excluded.options, routes = excluded.routes, position = excluded.position,
		  enabled = excluded.enabled, updated_at = excluded.updated_at`,
		it.ID, it.Name, it.Impl, string(options), string(routes), it.Position, it.Enabled,
		it.CreatedAt, it.UpdatedAt)
	return err
}

// Describe renders a validation error for the API envelope.
func Describe(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Error()
	}
	if errors.Is(err, ErrNotFound) {
		return "Not found"
	}
	return strings.TrimSpace(err.Error())
}

// PluginDir is the plugin directory (middleware_plugin_dir or <data_dir>/plugins).
func (s *Service) PluginDir() string {
	if d := strings.TrimSpace(s.cfg.Str("middleware_plugin_dir")); d != "" {
		return d
	}
	return filepath.Join(s.cfg.DataDir(), "plugins")
}

// Rescan lists the plugin directory. Erlang BEAM plugins cannot be loaded by the
// Go build, so every beam is reported as an unsupported file.
func (s *Service) Rescan() map[string]any {
	dir := s.PluginDir()
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	files := []map[string]any{}
	matches, _ := filepath.Glob(filepath.Join(dir, "*.beam"))
	nested, _ := filepath.Glob(filepath.Join(dir, "*", "ebin", "*.beam"))
	for _, path := range append(matches, nested...) {
		name := strings.TrimSuffix(filepath.Base(path), ".beam")
		files = append(files, map[string]any{
			"module": name,
			"file":   path,
			"result": map[string]any{
				"status":  "error",
				"message": "Erlang middleware plugins are not supported by the Go build",
			},
		})
	}
	sort.Slice(files, func(i, j int) bool { return files[i]["file"].(string) < files[j]["file"].(string) })
	return map[string]any{"dir": abs, "files": files}
}

// Stats renders per-entry counters.
func (s *Service) Stats() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string]any{}
	for id, st := range s.stats {
		avg := int64(0)
		if st.Calls > 0 {
			avg = st.TotalUs / st.Calls
		}
		out[id] = map[string]any{
			"calls": st.Calls, "failures": st.Failures, "slow": st.Slow,
			"avg_us": avg, "last_error": st.LastErr,
		}
	}
	return out
}

func (s *Service) count(id string, us int64, slow bool) {
	s.mu.Lock()
	if s.stats == nil {
		s.stats = map[string]*Stat{}
	}
	st := s.stats[id]
	if st == nil {
		st = &Stat{}
		s.stats[id] = st
	}
	st.Calls++
	st.TotalUs += us
	if slow {
		st.Slow++
	}
	s.mu.Unlock()
}

func (s *Service) failed(id, hook string, why string) {
	s.mu.Lock()
	if s.stats == nil {
		s.stats = map[string]*Stat{}
	}
	st := s.stats[id]
	if st == nil {
		st = &Stat{}
		s.stats[id] = st
	}
	st.Failures++
	st.LastErr = map[string]any{"at": time.Now().UnixMilli(), "hook": hook, "message": why}
	s.mu.Unlock()
	s.log.Warn("middleware hook failed (passed through)", "middleware", id, "hook", hook, "error", why)
}

// Test runs on_request once for an implementation and options.
func (s *Service) Test(impl string, options, body map[string]any, format string) (map[string]any, error) {
	spec, ok := builtins[impl]
	if !ok {
		return nil, &Error{Invalid: "impl"}
	}
	if options == nil {
		options = map[string]any{}
	}
	if err := validateOptions(impl, options); err != nil {
		return nil, err
	}
	ctx := Context{Route: "test", Model: asString(body["model"]), Format: format, Stream: false}
	hooks := spec.hooks
	if spec.hooksFor != nil {
		hooks = spec.hooksFor(options)
	}
	containsOnRequest := false
	for _, h := range hooks {
		if h == "on_request" {
			containsOnRequest = true
		}
	}
	if !containsOnRequest {
		return map[string]any{"result": map[string]any{"kind": "no_hook"}, "us": 0}, nil
	}
	started := time.Now()
	runner := &Run{entries: []entry{{id: "test", name: "test", impl: impl, options: options, hooks: hooks}}, ctx: ctx, states: map[string]any{}}
	result := s.Request(runner, body)
	us := time.Since(started).Microseconds()
	return map[string]any{"result": testResult(result), "us": us, "timeout_ms": 250}, nil
}

func testResult(r RequestResult) map[string]any {
	switch {
	case r.BadReturn != "":
		return map[string]any{"kind": "bad_return", "message": r.BadReturn}
	case r.RejectStatus != 0:
		return map[string]any{"kind": "reject", "status": r.RejectStatus, "message": r.RejectMessage}
	case r.Changed:
		out := map[string]any{"kind": "ok", "body": r.Body}
		if r.State != nil {
			out["state"] = r.State
		}
		return out
	default:
		return map[string]any{"kind": "continue"}
	}
}

// ImplInfo describes the built-in implementations, localized.
func ImplInfo(lang string) []map[string]any {
	names := make([]string, 0, len(builtins))
	for name := range builtins {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		spec := builtins[name]
		text := spec.zh
		if lang == "en" {
			text = spec.en
		}
		out = append(out, map[string]any{
			"impl":            name,
			"title":           text.title,
			"description":     text.description,
			"options_example": spec.example,
			"hooks":           spec.hooks,
			"source":          "builtin",
			"file":            nil,
		})
	}
	return out
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, s := range list {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func toInt(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case int:
		return int64(x), true
	case int64:
		return x, true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	default:
		return 0, false
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

// ensure the plugin directory exists so the console can show a stable path
func (s *Service) ensurePluginDir() {
	if err := os.MkdirAll(s.PluginDir(), 0o755); err != nil {
		s.log.Debug("creating the middleware plugin directory failed", "error", err)
	}
}
