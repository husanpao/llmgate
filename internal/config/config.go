// Package config implements the layered configuration model.
//
// Priority (highest first), matching the Erlang implementation:
//  1. runtime settings persisted in the store (editable from the console)
//  2. environment variables LITEGATE_<KEY>, parsed according to the default's type
//  3. the config file (--config, the equivalent of sys.config)
//  4. built-in defaults
//
// Only keys declared in Specs can be read or written.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// Source names where the effective value came from.
type Source string

const (
	SourceRuntime Source = "runtime"
	SourceEnv     Source = "env"
	SourceApp     Source = "app"
	SourceDefault Source = "default"
)

// Entry is one row of the console settings table.
type Entry struct {
	Key    string
	Value  any
	Source Source
}

// SettingsStore is the runtime layer (the equivalent of the lg_setting table).
type SettingsStore interface {
	Setting(key string) (json.RawMessage, bool, error)
	SetSetting(key string, value json.RawMessage) error
	DeleteSetting(key string) error
}

// Resolver resolves configuration values. It is safe for concurrent use.
type Resolver struct {
	specs  map[string]*Spec
	order  []string
	env    func(string) (string, bool)
	app    map[string]any
	store  SettingsStore
	logger func(format string, args ...any)

	mu    sync.RWMutex
	cache map[string]cached
}

type cached struct {
	value  any
	source Source
}

// Option customises a Resolver.
type Option func(*Resolver)

// WithEnvLookup replaces the process environment lookup (used by tests).
func WithEnvLookup(fn func(string) (string, bool)) Option {
	return func(r *Resolver) {
		if fn != nil {
			r.env = fn
		}
	}
}

// WithLogger replaces the warning sink.
func WithLogger(fn func(format string, args ...any)) Option {
	return func(r *Resolver) {
		if fn != nil {
			r.logger = fn
		}
	}
}

// New builds a resolver over the built-in specs.
func New(opts ...Option) *Resolver {
	r := &Resolver{
		specs:  make(map[string]*Spec, len(Specs)),
		order:  make([]string, 0, len(Specs)),
		env:    os.LookupEnv,
		app:    map[string]any{},
		logger: func(string, ...any) {},
		cache:  map[string]cached{},
	}
	for i := range Specs {
		s := &Specs[i]
		r.specs[s.Key] = s
		r.order = append(r.order, s.Key)
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Spec returns the definition of a key.
func (r *Resolver) Spec(key string) (*Spec, bool) {
	s, ok := r.specs[key]
	return s, ok
}

// Keys returns every known key in sorted order.
func (r *Resolver) Keys() []string {
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// AttachStore installs the runtime layer. Call before serving requests.
func (r *Resolver) AttachStore(s SettingsStore) {
	r.mu.Lock()
	r.store = s
	r.cache = map[string]cached{}
	r.mu.Unlock()
}

// LoadFile loads the "app" layer from a JSON object file. Unknown keys and
// values of the wrong type are reported and ignored, mirroring the Erlang
// behaviour for sys.config entries.
func (r *Resolver) LoadFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var obj map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	app := make(map[string]any, len(obj))
	for k, v := range obj {
		key := normaliseKey(k)
		if _, ok := r.specs[key]; !ok {
			r.logger("ignoring unknown config key %q in %s", k, path)
			continue
		}
		cv, err := r.Coerce(key, v)
		if err != nil {
			r.logger("ignoring invalid value for %q in %s: %v", k, path, err)
			continue
		}
		app[key] = cv
	}
	r.mu.Lock()
	r.app = app
	r.cache = map[string]cached{}
	r.mu.Unlock()
	return nil
}

func normaliseKey(k string) string {
	return strings.ToLower(strings.TrimSpace(k))
}

// Get returns the effective value of key. It panics on unknown keys: every call
// site uses a literal key, so an unknown one is a programming error, exactly as
// in the Erlang implementation.
func (r *Resolver) Get(key string) any {
	v, _ := r.resolve(key)
	return v
}

// Lookup is Get plus the source of the value.
func (r *Resolver) Lookup(key string) (any, Source) {
	return r.resolve(key)
}

// Int returns the value of an integer key.
func (r *Resolver) Int(key string) int64 {
	v, _ := r.resolve(key)
	if n, ok := toInt64(v); ok {
		return n
	}
	return r.defaultInt(key)
}

// Float returns the value of a float key.
func (r *Resolver) Float(key string) float64 {
	v, _ := r.resolve(key)
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	}
	if s, ok := r.specs[key]; ok {
		if f, ok := s.Default.(float64); ok {
			return f
		}
	}
	return 0
}

// Bool returns the value of a boolean key.
func (r *Resolver) Bool(key string) bool {
	v, _ := r.resolve(key)
	if b, ok := v.(bool); ok {
		return b
	}
	if s, ok := r.specs[key]; ok {
		if b, ok := s.Default.(bool); ok {
			return b
		}
	}
	return false
}

// Str returns the value of a string key.
func (r *Resolver) Str(key string) string {
	v, _ := r.resolve(key)
	if s, ok := v.(string); ok {
		return s
	}
	if s, ok := r.specs[key]; ok {
		if d, ok := s.Default.(string); ok {
			return d
		}
	}
	return ""
}

func (r *Resolver) defaultInt(key string) int64 {
	if s, ok := r.specs[key]; ok {
		if n, ok := s.Default.(int64); ok {
			return n
		}
	}
	return 0
}

func (r *Resolver) resolve(key string) (any, Source) {
	if _, ok := r.specs[key]; !ok {
		panic(fmt.Sprintf("unknown config key %q", key))
	}
	r.mu.RLock()
	if c, ok := r.cache[key]; ok {
		r.mu.RUnlock()
		return c.value, c.source
	}
	store := r.store
	app := r.app
	env := r.env
	logger := r.logger
	r.mu.RUnlock()

	spec := r.specs[key]
	var value any
	var source Source

	if store != nil {
		if raw, ok, err := store.Setting(key); err != nil {
			logger("reading runtime setting %q failed: %v", key, err)
		} else if ok {
			v, err := decodeValue(raw)
			if err == nil {
				value, source = v, SourceRuntime
			} else {
				logger("ignoring corrupt runtime setting %q: %v", key, err)
			}
		}
	}

	if source == "" {
		if raw, ok := env("LITEGATE_" + strings.ToUpper(key)); ok && raw != "" {
			if v, err := parseEnv(spec, raw); err == nil {
				value, source = v, SourceEnv
			} else {
				logger("ignoring invalid environment variable LITEGATE_%s=%q: expected %s; falling back (%v)",
					strings.ToUpper(key), raw, expected(spec), err)
			}
		}
	}

	if source == "" {
		if v, ok := app[key]; ok {
			value, source = v, SourceApp
		}
	}

	if source == "" {
		value, source = spec.Default, SourceDefault
	}

	r.mu.Lock()
	r.cache[key] = cached{value: value, source: source}
	r.mu.Unlock()
	return value, source
}

// All returns every key with its effective value and source, sorted by key
// (the order of Specs).
func (r *Resolver) All() []Entry {
	out := make([]Entry, 0, len(r.order))
	for _, k := range r.order {
		v, src := r.resolve(k)
		out = append(out, Entry{Key: k, Value: v, Source: src})
	}
	return out
}

// SetCoerced validates and stores a runtime value.
func (r *Resolver) Set(key string, value any) error {
	if _, ok := r.specs[key]; !ok {
		return fmt.Errorf("unknown config key %q", key)
	}
	cv, err := r.Coerce(key, value)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(cv)
	if err != nil {
		return err
	}
	r.mu.Lock()
	store := r.store
	r.mu.Unlock()
	if store == nil {
		return fmt.Errorf("runtime settings store is not available")
	}
	if err := store.SetSetting(key, raw); err != nil {
		return err
	}
	r.invalidate(key)
	return nil
}

// Unset removes the runtime value so the key falls back to lower layers.
func (r *Resolver) Unset(key string) error {
	if _, ok := r.specs[key]; !ok {
		return fmt.Errorf("unknown config key %q", key)
	}
	r.mu.Lock()
	store := r.store
	r.mu.Unlock()
	if store == nil {
		return fmt.Errorf("runtime settings store is not available")
	}
	if err := store.DeleteSetting(key); err != nil {
		return err
	}
	r.invalidate(key)
	return nil
}

// InvalidateAll drops the resolved cache (used after external writes).
func (r *Resolver) InvalidateAll() {
	r.mu.Lock()
	r.cache = map[string]cached{}
	r.mu.Unlock()
}

func (r *Resolver) invalidate(key string) {
	r.mu.Lock()
	delete(r.cache, key)
	r.mu.Unlock()
}

// DataDir is resolved before the store is open and therefore only consults the
// environment, the config file and the default, matching lg_config:data_dir/0.
func (r *Resolver) DataDir() string {
	if raw, ok := r.env("LITEGATE_DATA_DIR"); ok && raw != "" {
		if v, err := parseEnv(r.specs["data_dir"], raw); err == nil {
			return v.(string)
		}
	}
	r.mu.RLock()
	app, ok := r.app["data_dir"]
	r.mu.RUnlock()
	if ok {
		if s, ok := app.(string); ok {
			return s
		}
	}
	return r.specs["data_dir"].Default.(string)
}

// Coerce converts an externally supplied value (JSON body, config file) to the
// type of the key. It mirrors lg_config:coerce/2: integers only accept integers
// (JSON 5.0 is rejected), floats accept any number, booleans only booleans,
// strings only strings, and choice keys only their allowed values.
func (r *Resolver) Coerce(key string, v any) (any, error) {
	spec, ok := r.specs[key]
	if !ok {
		return nil, fmt.Errorf("unknown config key %q", key)
	}
	if v == nil {
		return nil, fmt.Errorf("null is not a valid value for %q", key)
	}
	switch spec.Kind {
	case KindInt:
		if n, ok := toInt64(v); ok {
			return n, nil
		}
		return nil, fmt.Errorf("%q expects an integer", key)
	case KindFloat:
		switch n := v.(type) {
		case float64:
			return n, nil
		case float32:
			return float64(n), nil
		case int64:
			return float64(n), nil
		case int:
			return float64(n), nil
		case json.Number:
			if f, err := n.Float64(); err == nil {
				return f, nil
			}
		}
		return nil, fmt.Errorf("%q expects a number", key)
	case KindBool:
		if b, ok := v.(bool); ok {
			return b, nil
		}
		return nil, fmt.Errorf("%q expects a boolean", key)
	case KindString:
		if s, ok := v.(string); ok {
			return s, nil
		}
		return nil, fmt.Errorf("%q expects a string", key)
	case KindEnum:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%q expects one of %v", key, spec.Choices)
		}
		for _, c := range spec.Choices {
			if s == c {
				return s, nil
			}
		}
		return nil, fmt.Errorf("%q expects one of %v", key, spec.Choices)
	}
	return nil, fmt.Errorf("%q has an unsupported type", key)
}

// CheckEnv parses every LITEGATE_<KEY> variable once so that invalid values are
// reported at startup. Invalid values are ignored on read (the lower layer
// wins), which is what the returned list describes.
func (r *Resolver) CheckEnv() []string {
	var issues []string
	for _, key := range r.order {
		name := "LITEGATE_" + strings.ToUpper(key)
		raw, ok := r.env(name)
		if !ok || raw == "" {
			continue
		}
		if _, err := parseEnv(r.specs[key], raw); err != nil {
			msg := fmt.Sprintf("ignoring invalid environment variable %s=%q: expected %s; falling back to config file / default",
				name, raw, expected(r.specs[key]))
			issues = append(issues, msg)
			r.logger("%s", msg)
		}
	}
	return issues
}

// toInt64 reports whether v is an integer value. JSON numbers keep their text
// form (json.Number) so that 5 is accepted and 5.0 / 5e0 are rejected.
func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
	}
	return 0, false
}

// decodeValue turns a stored JSON value back into a Go value with the same
// number handling as Coerce (integers stay integers).
func decodeValue(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, nil
		}
		f, err := n.Float64()
		if err != nil {
			return nil, err
		}
		return f, nil
	}
	return v, nil
}

func parseEnv(spec *Spec, raw string) (any, error) {
	s := strings.TrimSpace(raw)
	switch spec.Kind {
	case KindInt:
		i, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, err
		}
		return i, nil
	case KindFloat:
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, nil
		}
		i, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, err
		}
		return float64(i), nil
	case KindBool:
		switch strings.ToLower(s) {
		case "1", "true", "yes", "on":
			return true, nil
		case "0", "false", "no", "off":
			return false, nil
		}
		return nil, fmt.Errorf("not a boolean")
	case KindString:
		return s, nil
	case KindEnum:
		for _, c := range spec.Choices {
			if s == c {
				return s, nil
			}
		}
		return nil, fmt.Errorf("not one of %v", spec.Choices)
	}
	return nil, fmt.Errorf("unsupported type")
}

func expected(spec *Spec) string {
	switch spec.Kind {
	case KindInt:
		return "an integer"
	case KindFloat:
		return "a number"
	case KindBool:
		return "a boolean (1/true/yes/on or 0/false/no/off)"
	case KindString:
		return "a string"
	case KindEnum:
		return "one of " + strings.Join(spec.Choices, ", ")
	}
	return "a value"
}
