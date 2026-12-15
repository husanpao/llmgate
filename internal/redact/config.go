// Package redact implements the redaction centre configuration and engine
// (lg_redact_cfg / lg_redact): the built-in type catalogue, structured config
// validation, custom types and words, and the mask / warn / block actions with
// placeholder replacement and restoration.
package redact

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/husanpao/llmgate/internal/config"
)

//go:embed catalog.json
var catalogJSON []byte

// Groups are the four group switches.
var Groups = []string{"secret", "pii", "network", "custom"}

// Actions are the accepted per-type actions.
var Actions = []string{"mask", "warn", "block"}

// Scopes are the accepted redaction scopes.
var Scopes = []string{"off", "opt_in", "all"}

// Shapeable lists the types that may keep their format.
var Shapeable = []string{
	"API_KEY", "JWT", "SECRET", "PASSWORD", "CRYPTO", "PRIVATE_KEY",
	"BANK_CARD", "ID_NUMBER", "IBAN",
}

// ValueShapes are the accepted cue value shapes.
var ValueShapes = []string{"digits", "alnum", "word", "until_punct", "regex"}

// MaxCustomTypes caps custom type definitions.
const MaxCustomTypes = 64

const (
	maxRegex = 8
	maxWords = 2000
	maxNever = 2000
)

// CatalogEntry is one built-in type.
type CatalogEntry struct {
	Kind     string            `json:"kind"`
	Group    string            `json:"group"`
	Default  bool              `json:"default"`
	Detector string            `json:"detector"`
	Name     map[string]string `json:"name"`
	Desc     map[string]string `json:"desc"`
	Example  string            `json:"example"`
}

var catalogData []CatalogEntry

func init() {
	if err := json.Unmarshal(catalogJSON, &catalogData); err != nil {
		panic("redact: invalid catalog: " + err.Error())
	}
}

// Catalog returns the built-in type catalogue.
func Catalog() []CatalogEntry { return catalogData }

func builtinKinds() map[string]bool {
	out := map[string]bool{}
	for _, e := range catalogData {
		out[e.Kind] = true
	}
	return out
}

// Config wraps a normalized configuration document.
type Config struct {
	Data map[string]any
}

// Service resolves configuration from the setting store.
type Service struct {
	cfg *config.Resolver

	mu     sync.Mutex
	key    string
	engine *Engine
}

// New builds the service.
func New(cfg *config.Resolver) *Service { return &Service{cfg: cfg} }

// Engine compiles (and caches) the engine for the current settings.
func (s *Service) Engine() *Engine {
	key := s.cfg.Str("redact_config") + "\x00" + s.cfg.Str("redact_pii") + "\x00" +
		s.cfg.Str("redact_rules") + "\x00" + s.cfg.Str("redact_ner") + "\x00" +
		s.cfg.Str("redact_ner_timeout_ms") + "\x00" + s.cfg.Str("redact_ner_on_fail")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.engine != nil && s.key == key {
		return s.engine
	}
	_, cfg := s.Get()
	s.engine = Build(cfg)
	s.key = key
	return s.engine
}

// Get returns (source, config): "saved" when redact_config parses, otherwise
// "legacy" derived from the old settings.
func (s *Service) Get() (string, map[string]any) {
	raw := strings.TrimSpace(s.cfg.Str("redact_config"))
	if raw != "" {
		var doc any
		if json.Unmarshal([]byte(raw), &doc) == nil {
			if m, ok := doc.(map[string]any); ok {
				if normalized, err := Validate(m); err == nil {
					return "saved", normalized
				}
			}
		}
	}
	return "legacy", s.Legacy()
}

// Save validates and stores the configuration, returning the normalized form.
func (s *Service) Save(in map[string]any) (map[string]any, error) {
	normalized, err := Validate(in)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(normalized)
	if err != nil {
		return nil, err
	}
	if err := s.cfg.Set("redact_config", string(data)); err != nil {
		return nil, err
	}
	return normalized, nil
}

// Default is the empty (all defaults) configuration.
func Default() map[string]any {
	groups := map[string]any{}
	for _, g := range Groups {
		groups[g] = true
	}
	return map[string]any{
		"scope":        "opt_in",
		"record":       true,
		"groups":       groups,
		"types":        map[string]any{},
		"model":        map[string]any{"enabled": true, "timeout_ms": int64(3000), "on_fail": "rules"},
		"words":        []any{},
		"never":        []any{},
		"custom_types": []any{},
	}
}

// Legacy derives an equivalent configuration from redact_pii, redact_rules and
// the redact_ner* settings.
func (s *Service) Legacy() map[string]any {
	out := Default()
	pii := map[string]bool{}
	for _, part := range strings.Split(s.cfg.Str("redact_pii"), ",") {
		if v := strings.TrimSpace(part); v != "" {
			pii[v] = true
		}
	}
	types := map[string]any{}
	for _, pair := range [][2]string{{"id_card", "ID_NUMBER"}, {"bank_card", "BANK_CARD"}, {"phone", "PHONE"}} {
		types[pair[1]] = map[string]any{"enabled": pii[pair[0]], "action": "mask"}
	}
	out["types"] = types
	out["model"] = map[string]any{
		"enabled":    s.cfg.Bool("redact_ner"),
		"timeout_ms": s.cfg.Int("redact_ner_timeout_ms"),
		"on_fail":    s.cfg.Str("redact_ner_on_fail"),
	}
	customs := []any{}
	var rules []any
	if json.Unmarshal([]byte(s.cfg.Str("redact_rules")), &rules) == nil {
		index := 0
		for _, item := range rules {
			rule, ok := item.(map[string]any)
			if !ok {
				continue
			}
			pattern, ok := rule["pattern"].(string)
			if !ok || pattern == "" {
				continue
			}
			if _, err := regexp.Compile(pattern); err != nil {
				continue
			}
			index++
			code := fmt.Sprintf("CUSTOM_%d", index)
			name := code
			if v, ok := rule["name"].(string); ok && v != "" {
				name = v
			}
			customs = append(customs, map[string]any{
				"code": code, "name": name, "enabled": true, "action": "mask",
				"regex": []any{map[string]any{"pattern": pattern, "group": int64(0)}},
				"cues":  nil, "words": []any{}, "samples": []any{},
			})
			if len(customs) >= MaxCustomTypes {
				break
			}
		}
	}
	out["custom_types"] = customs
	return out
}

// Validate normalizes an input document.
func Validate(in map[string]any) (map[string]any, error) {
	if in == nil {
		return nil, errors.New("redaction config must be a JSON object")
	}
	defaults := Default()
	customs, err := validateCustomTypes(in["custom_types"])
	if err != nil {
		return nil, err
	}
	known := builtinKinds()
	codes := map[string]bool{}
	for _, item := range customs {
		code := item.(map[string]any)["code"].(string)
		known[code] = true
		codes[code] = true
	}
	out := map[string]any{
		"scope":  oneOf("scope", orDefault(in["scope"], defaults["scope"]), Scopes),
		"record": boolField("record", orDefault(in["record"], true)),
	}
	if out["scope"] == nil || out["record"] == nil {
		return nil, errors.New("invalid redaction config")
	}
	groups, err := validateGroups(in["groups"])
	if err != nil {
		return nil, err
	}
	types, err := validateTypes(in["types"], known)
	if err != nil {
		return nil, err
	}
	model, err := validateModel(orDefault(in["model"], defaults["model"]))
	if err != nil {
		return nil, err
	}
	words, err := validateWords(in["words"], known)
	if err != nil {
		return nil, err
	}
	never, err := validateNever(in["never"])
	if err != nil {
		return nil, err
	}
	out["groups"] = groups
	out["types"] = types
	out["model"] = model
	out["words"] = words
	out["never"] = never
	out["custom_types"] = customs
	// Every custom regex must compile and words must not match the empty string.
	for _, item := range customs {
		for _, raw := range item.(map[string]any)["regex"].([]any) {
			pattern := raw.(map[string]any)["pattern"].(string)
			re, err := regexp.Compile(pattern)
			if err != nil {
				return nil, fmt.Errorf("%s: regex %s is invalid", item.(map[string]any)["code"], pattern)
			}
			if re.MatchString("") {
				return nil, fmt.Errorf("%s: regex %s matches the empty string", item.(map[string]any)["code"], pattern)
			}
		}
	}
	return out, nil
}

func orDefault(v any, def any) any {
	if v == nil {
		return def
	}
	return v
}

func oneOf(_ string, v any, allowed []string) any {
	s, ok := v.(string)
	if !ok || !contains(allowed, s) {
		return nil
	}
	return s
}

func boolField(_ string, v any) any {
	b, ok := v.(bool)
	if !ok {
		return nil
	}
	return b
}

func validateGroups(raw any) (map[string]any, error) {
	m, ok := raw.(map[string]any)
	if raw != nil && !ok {
		return nil, errors.New("groups must be an object")
	}
	out := map[string]any{}
	for _, g := range Groups {
		value := true
		if m != nil {
			if v, present := m[g]; present {
				b, ok := v.(bool)
				if !ok {
					return nil, fmt.Errorf("groups.%s must be true or false", g)
				}
				value = b
			}
		}
		out[g] = value
	}
	return out, nil
}

func validateTypes(raw any, known map[string]bool) (map[string]any, error) {
	if raw == nil {
		return map[string]any{}, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("types must be an object")
	}
	out := map[string]any{}
	for kind, value := range m {
		if !known[kind] {
			return nil, fmt.Errorf("unknown type %s", kind)
		}
		entry, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("types.%s must be an object", kind)
		}
		enabled := true
		if v, present := entry["enabled"]; present {
			b, ok := v.(bool)
			if !ok {
				return nil, fmt.Errorf("types.%s.enabled must be true or false", kind)
			}
			enabled = b
		}
		action := "mask"
		if v, present := entry["action"]; present {
			s, ok := v.(string)
			if !ok || !contains(Actions, s) {
				return nil, fmt.Errorf("types.%s.action must be one of mask, warn, block", kind)
			}
			action = s
		}
		format := "placeholder"
		if v, present := entry["format"]; present {
			s, ok := v.(string)
			if !ok || (s != "placeholder" && s != "shape") {
				return nil, fmt.Errorf("types.%s.format must be placeholder or shape", kind)
			}
			if s == "shape" && !contains(Shapeable, kind) {
				return nil, fmt.Errorf("types.%s.format: shape is not allowed for this type", kind)
			}
			format = s
		}
		out[kind] = map[string]any{"enabled": enabled, "action": action, "format": format}
	}
	return out, nil
}

func validateModel(raw any) (map[string]any, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("model must be an object")
	}
	enabled := true
	if v, present := m["enabled"]; present {
		b, ok := v.(bool)
		if !ok {
			return nil, errors.New("model.enabled must be true or false")
		}
		enabled = b
	}
	timeout := int64(3000)
	if v, present := m["timeout_ms"]; present {
		n, ok := toInt(v)
		if !ok || n < 100 || n > 60000 {
			return nil, errors.New("model.timeout_ms must be an integer between 100 and 60000")
		}
		timeout = n
	}
	onFail := "rules"
	if v, present := m["on_fail"]; present {
		s, ok := v.(string)
		if !ok || (s != "rules" && s != "block") {
			return nil, errors.New("model.on_fail must be one of rules, block")
		}
		onFail = s
	}
	return map[string]any{"enabled": enabled, "timeout_ms": timeout, "on_fail": onFail}, nil
}

func validateWords(raw any, known map[string]bool) ([]any, error) {
	if raw == nil {
		return []any{}, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("words must be an array")
	}
	if len(list) > maxWords {
		return nil, fmt.Errorf("words: at most %d entries", maxWords)
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		w, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("words[] must be objects")
		}
		typ := "WORD"
		if v, present := w["type"]; present {
			s, ok := v.(string)
			if !ok || !known[s] {
				return nil, fmt.Errorf("words: unknown type %v", v)
			}
			typ = s
		}
		text, err := requiredString("words[].text", w["text"], 200)
		if err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"text": text, "type": typ,
			"ignore_case": boolOr(w["ignore_case"], false),
			"whole_word":  boolOr(w["whole_word"], false),
		})
	}
	return out, nil
}

func validateNever(raw any) ([]any, error) {
	if raw == nil {
		return []any{}, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("never must be an array")
	}
	if len(list) > maxNever {
		return nil, fmt.Errorf("never: at most %d entries", maxNever)
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		s, err := requiredString("never[]", item, 200)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

var customCodePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,15}$`)

// ValidCustomKind checks a custom type code.
func ValidCustomKind(code string) bool {
	return customCodePattern.MatchString(code) && !builtinKinds()[code]
}

func validateCustomTypes(raw any) ([]any, error) {
	if raw == nil {
		return []any{}, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("custom_types must be an array")
	}
	if len(list) > MaxCustomTypes {
		return nil, fmt.Errorf("custom_types: at most %d entries", MaxCustomTypes)
	}
	out := make([]any, 0, len(list))
	seen := map[string]bool{}
	for _, item := range list {
		c, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("custom_types[] must be objects")
		}
		code, _ := c["code"].(string)
		if !ValidCustomKind(code) {
			return nil, errors.New("custom type code must be 2–16 of A–Z, 0–9, _ starting with a letter, and not a built-in type")
		}
		if seen[code] {
			return nil, errors.New("custom type codes must be unique")
		}
		seen[code] = true
		name, err := requiredString(code+".name", orDefault(c["name"], code), 32)
		if err != nil {
			return nil, err
		}
		enabled := boolOr(c["enabled"], true)
		action := "mask"
		if v, present := c["action"]; present {
			s, ok := v.(string)
			if !ok || !contains(Actions, s) {
				return nil, fmt.Errorf("%s.action must be one of mask, warn, block", code)
			}
			action = s
		}
		format := "placeholder"
		if v, present := c["format"]; present {
			s, ok := v.(string)
			if !ok || (s != "placeholder" && s != "shape") {
				return nil, fmt.Errorf("%s.format must be placeholder or shape", code)
			}
			format = s
		}
		regexes, err := validateCustomRegex(code, c["regex"])
		if err != nil {
			return nil, err
		}
		cues, err := validateCues(code, c["cues"])
		if err != nil {
			return nil, err
		}
		words, err := validateCustomWords(code, c["words"])
		if err != nil {
			return nil, err
		}
		samples, err := validateSamples(code, c["samples"])
		if err != nil {
			return nil, err
		}
		if len(regexes) == 0 && cues == nil && len(words) == 0 {
			return nil, fmt.Errorf("%s: needs at least one of regex, cues, words", code)
		}
		out = append(out, map[string]any{
			"code": code, "name": name, "enabled": enabled, "action": action, "format": format,
			"regex": regexes, "cues": cues, "words": words, "samples": samples,
		})
	}
	return out, nil
}

func validateCustomRegex(code string, raw any) ([]any, error) {
	if raw == nil {
		return []any{}, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s.regex must be an array", code)
	}
	if len(list) > maxRegex {
		return nil, fmt.Errorf("%s.regex: at most %d entries", code, maxRegex)
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		r, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s.regex[] must be objects", code)
		}
		pattern, _ := r["pattern"].(string)
		if pattern == "" || len(pattern) > 500 {
			return nil, fmt.Errorf("%s: regex pattern must be a non-empty string of at most 500 bytes", code)
		}
		check := "none"
		if v, present := r["check"]; present {
			s, ok := v.(string)
			if !ok || (s != "none" && s != "luhn" && s != "length") {
				return nil, fmt.Errorf("%s.regex[].check must be one of none, luhn, length", code)
			}
			check = s
		}
		min := int64(1)
		if v, present := r["min"]; present {
			n, ok := toInt(v)
			if !ok || n < 1 || n > 500 {
				return nil, fmt.Errorf("%s.regex[].min must be an integer between 1 and 500", code)
			}
			min = n
		}
		max := int64(500)
		if v, present := r["max"]; present {
			n, ok := toInt(v)
			if !ok || n < min || n > 500 {
				return nil, fmt.Errorf("%s.regex[].max must be an integer between %d and 500", code, min)
			}
			max = n
		}
		group := int64(0)
		if v, present := r["group"]; present {
			n, ok := toInt(v)
			if !ok || n < 0 || n > 99 {
				return nil, fmt.Errorf("%s.regex[].group must be an integer between 0 and 99", code)
			}
			group = n
		}
		out = append(out, map[string]any{
			"pattern": pattern, "group": group, "check": check, "min": min, "max": max,
		})
	}
	return out, nil
}

func validateCues(code string, raw any) (any, error) {
	if raw == nil {
		return nil, nil
	}
	c, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s.cues must be an object or null", code)
	}
	wordsRaw, _ := c["words"].([]any)
	words := make([]any, 0, len(wordsRaw))
	for _, item := range wordsRaw {
		s, err := requiredString(code+".cues.words[]", item, 40)
		if err != nil {
			return nil, err
		}
		words = append(words, s)
	}
	if len(words) == 0 {
		return nil, fmt.Errorf("%s: cue words required", code)
	}
	value := "word"
	if v, present := c["value"]; present {
		s, ok := v.(string)
		if !ok || !contains(ValueShapes, s) {
			return nil, fmt.Errorf("%s.cues.value must be one of digits, alnum, word, until_punct, regex", code)
		}
		value = s
	}
	min := int64(2)
	if v, present := c["min"]; present {
		n, ok := toInt(v)
		if !ok || n < 1 || n > 200 {
			return nil, fmt.Errorf("%s.cues.min must be an integer between 1 and 200", code)
		}
		min = n
	}
	max := int64(64)
	if v, present := c["max"]; present {
		n, ok := toInt(v)
		if !ok || n < min || n > 200 {
			return nil, fmt.Errorf("%s.cues.max must be an integer between %d and 200", code, min)
		}
		max = n
	}
	var pattern any
	if value == "regex" {
		p, _ := c["pattern"].(string)
		if p == "" {
			return nil, fmt.Errorf("%s: regex pattern must be a non-empty string of at most 500 bytes", code)
		}
		pattern = p
	}
	return map[string]any{"words": words, "value": value, "min": min, "max": max, "pattern": pattern}, nil
}

func validateCustomWords(code string, raw any) ([]any, error) {
	if raw == nil {
		return []any{}, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s.words must be an array", code)
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		w, ok := item.(map[string]any)
		if !ok {
			continue
		}
		text, err := requiredString(code+".words[].text", w["text"], 200)
		if err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"text": text, "ignore_case": boolOr(w["ignore_case"], false),
			"whole_word": boolOr(w["whole_word"], false),
		})
	}
	return out, nil
}

func validateSamples(code string, raw any) ([]any, error) {
	if raw == nil {
		return []any{}, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s.samples must be an array", code)
	}
	if len(list) > 10 {
		return nil, fmt.Errorf("%s.samples: at most 10 entries", code)
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		s, err := requiredString(code+".samples[]", item, 500)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// Types renders the catalogue with the effective switches for one config.
func Types(cfg map[string]any) []map[string]any {
	types, _ := cfg["types"].(map[string]any)
	groups, _ := cfg["groups"].(map[string]any)
	out := make([]map[string]any, 0, len(catalogData)+4)
	for _, e := range catalogData {
		enabled := e.Default
		action := "mask"
		format := "placeholder"
		if t, ok := types[e.Kind].(map[string]any); ok {
			if v, ok := t["enabled"].(bool); ok {
				enabled = v
			}
			if v, ok := t["action"].(string); ok {
				action = v
			}
			if v, ok := t["format"].(string); ok {
				format = v
			}
		}
		effective := groupOn(groups, e.Group) && enabled
		out = append(out, map[string]any{
			"kind": e.Kind, "group": e.Group, "default": e.Default, "detector": e.Detector,
			"name": e.Name, "desc": e.Desc, "example": e.Example,
			"custom": false, "enabled": enabled, "effective": effective,
			"action": action, "format": format, "shape": contains(Shapeable, e.Kind),
		})
	}
	for _, item := range asList(cfg["custom_types"]) {
		ct, ok := item.(map[string]any)
		if !ok {
			continue
		}
		code, _ := ct["code"].(string)
		name, _ := ct["name"].(string)
		enabled := boolOr(ct["enabled"], true)
		action, _ := ct["action"].(string)
		format, _ := ct["format"].(string)
		if action == "" {
			action = "mask"
		}
		if format == "" {
			format = "placeholder"
		}
		out = append(out, map[string]any{
			"kind": code, "group": "custom", "default": true, "detector": "custom",
			"name":    map[string]any{"zh": name, "en": name},
			"desc":    map[string]any{"zh": "", "en": ""},
			"example": "", "custom": true, "enabled": enabled,
			"effective": groupOn(groups, "custom") && enabled,
			"action":    action, "format": format, "shape": true,
		})
	}
	return out
}

func groupOn(groups map[string]any, group string) bool {
	if v, ok := groups[group].(bool); ok {
		return v
	}
	return true
}

// ShapeableFor reports whether a type may keep its format.
func ShapeableFor(kind string) bool { return contains(Shapeable, kind) }

// Engine compiles a configuration into lookup structures.
type Engine struct {
	Scope    string
	Record   bool
	Enabled  map[string]bool
	Actions  map[string]string
	Formats  map[string]string
	Groups   map[string]string
	Words    []Word
	Never    []string
	Customs  []map[string]any
	Model    ModelConfig
	CustomOK map[string]bool
}

// ModelConfig is the small-model detection configuration.
type ModelConfig struct {
	Enabled   bool
	TimeoutMs int64
	OnFail    string
}

// Word is one redaction word.
type Word struct {
	Text       string
	Kind       string
	IgnoreCase bool
	WholeWord  bool
}

// Build compiles a normalized config.
func Build(cfg map[string]any) *Engine {
	types := Types(cfg)
	enabled := map[string]bool{}
	actions := map[string]string{}
	formats := map[string]string{}
	groups := map[string]string{}
	customOK := map[string]bool{}
	for _, t := range types {
		kind := t["kind"].(string)
		eff, _ := t["effective"].(bool)
		enabled[kind] = eff
		actions[kind] = t["action"].(string)
		formats[kind] = t["format"].(string)
		groups[kind] = t["group"].(string)
		if custom, _ := t["custom"].(bool); custom {
			customOK[kind] = true
		}
	}
	eng := &Engine{
		Enabled: enabled, Actions: actions, Formats: formats, Groups: groups,
		CustomOK: customOK, Record: boolOr(cfg["record"], true),
	}
	if scope, ok := cfg["scope"].(string); ok {
		eng.Scope = scope
	} else {
		eng.Scope = "opt_in"
	}
	for _, item := range asList(cfg["words"]) {
		w, ok := item.(map[string]any)
		if !ok {
			continue
		}
		kind, _ := w["type"].(string)
		if !enabled[kind] {
			continue
		}
		eng.Words = append(eng.Words, Word{
			Text: asString(w["text"]), Kind: kind,
			IgnoreCase: boolOr(w["ignore_case"], false), WholeWord: boolOr(w["whole_word"], false),
		})
	}
	for _, item := range asList(cfg["never"]) {
		if s, ok := item.(string); ok {
			eng.Never = append(eng.Never, s)
		}
	}
	for _, item := range asList(cfg["custom_types"]) {
		ct, ok := item.(map[string]any)
		if !ok {
			continue
		}
		code, _ := ct["code"].(string)
		if !enabled[code] {
			continue
		}
		eng.Customs = append(eng.Customs, ct)
		for _, w := range asList(ct["words"]) {
			wm, _ := w.(map[string]any)
			if wm == nil {
				continue
			}
			eng.Words = append(eng.Words, Word{
				Text: asString(wm["text"]), Kind: code,
				IgnoreCase: boolOr(wm["ignore_case"], false), WholeWord: boolOr(wm["whole_word"], false),
			})
		}
	}
	if m, ok := cfg["model"].(map[string]any); ok {
		eng.Model = ModelConfig{
			Enabled: boolOr(m["enabled"], true), TimeoutMs: int64OrDefault(m["timeout_ms"], 3000),
			OnFail: asString(m["on_fail"]),
		}
		if eng.Model.OnFail == "" {
			eng.Model.OnFail = "rules"
		}
	}
	return eng
}

// ---------------------------------------------------------------- helpers ---

func requiredString(field string, raw any, max int) (string, error) {
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", field)
	}
	s = strings.TrimSpace(s)
	if s == "" || len([]rune(s)) > max {
		return "", fmt.Errorf("%s must be a non-empty string of at most %d characters", field, max)
	}
	return s, nil
}

func boolOr(v any, def bool) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func int64OrDefault(v any, def int64) int64 {
	if n, ok := toInt(v); ok {
		return n
	}
	return def
}

func asList(v any) []any {
	list, _ := v.([]any)
	return list
}

func asString(v any) string {
	s, _ := v.(string)
	return s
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

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// SortKeys is a small deterministic helper for tests.
func SortKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
