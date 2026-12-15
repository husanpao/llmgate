package route

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
)

// Validator checks one option value (lg_options:valid/2).
type Validator func(v any) bool

// RouteSpec, CredentialSpec and KeySpec mirror lg_options' specs: the JSON key
// is validated by type. The nested rule / strategy / classifier / plan and
// balance shapes are validated as deep as the reference does on save.
var (
	RouteSpec = map[string]Validator{
		"cache_ttl_s":    NonNegInt,
		"loop_guard":     Bool,
		"redact":         Bool,
		"strategy":       Strategy,
		"rules":          Rules,
		"classifier":     NonEmptyString,
		"intent_engine":  Enum("llm", "laya", "slm", "systemone"),
		"decision_route": NonEmptyString,
		"decision_style": Enum("noul", "choice"),
		"affinity":       Enum("auto", "session", "off"),
	}
	CredentialSpec = map[string]Validator{
		"responses_api":      Bool,
		"responses_base_url": HTTPURL,
		"max_concurrency":    NonNegInt,
		"max_rpm":            NonNegInt,
		"structured_output":  Enum("native", "tool"),
		"plan":               Plan,
		"balance":            Balance,
		"extra_body":         IsMap,
		"think_tags":         Enum("split"),
		"prompt_cache":       Enum("auto"),
		"media_api":          Enum("openai", "minimax"),
	}
	KeySpec = map[string]Validator{
		"redact": Bool,
	}
)

// Bool accepts JSON booleans.
func Bool(v any) bool { _, ok := v.(bool); return ok }

// NonNegInt accepts integers >= 0.
func NonNegInt(v any) bool {
	n, ok := toInt(v)
	return ok && n >= 0
}

// IsMap accepts JSON objects.
func IsMap(v any) bool { _, ok := v.(map[string]any); return ok }

// NonEmptyString accepts the classifier route references.
func NonEmptyString(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

// HTTPURL accepts absolute http(s) URLs with a host.
func HTTPURL(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// Enum accepts one of the listed strings.
func Enum(values ...string) Validator {
	return func(v any) bool {
		s, ok := v.(string)
		if !ok {
			return false
		}
		for _, want := range values {
			if s == want {
				return true
			}
		}
		return false
	}
}

// Strategy validates options.strategy (lg_strategy:valid/1).
func Strategy(v any) bool {
	return Enum("weighted", "order", "rotate", "usage", "smart", "pace")(v)
}

// ---------------------------------------------------------------- rules ----

// maxRules is lg_rules' ?MAX_RULES.
const maxRules = 16

// Rules validates options.rules: an ordered list of at most 16 rule objects.
func Rules(v any) bool {
	list, ok := v.([]any)
	if !ok || len(list) > maxRules {
		return false
	}
	for _, item := range list {
		if !validRule(item) {
			return false
		}
	}
	return true
}

func validRule(v any) bool {
	rule, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for key := range rule {
		switch key {
		case "when", "use", "skip":
		default:
			return false
		}
	}
	// The action is exactly one of use / skip.
	use, hasUse := rule["use"]
	skip, hasSkip := rule["skip"]
	switch {
	case hasUse && hasSkip:
		return false
	case hasUse:
		u, ok := use.(string)
		if !ok || u == "" {
			return false
		}
	case hasSkip:
		list, ok := skip.([]any)
		if !ok || len(list) == 0 {
			return false
		}
		for _, item := range list {
			if _, ok := item.(string); !ok {
				return false
			}
		}
	default:
		return false
	}
	when, ok := rule["when"]
	if !ok {
		return true
	}
	return validWhen(when)
}

func validWhen(v any) bool {
	when, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for key, value := range when {
		if !validCondition(key, value) {
			return false
		}
	}
	return true
}

func validCondition(key string, value any) bool {
	switch key {
	case "min_tokens", "max_tokens":
		n, ok := toInt(value)
		return ok && n >= 0
	case "images", "thinking":
		return Bool(value)
	case "client":
		list, ok := value.([]any)
		if !ok || len(list) == 0 {
			return false
		}
		for _, item := range list {
			s, ok := item.(string)
			if !ok || (s != "openai" && s != "anthropic" && s != "responses") {
				return false
			}
		}
		return true
	case "tool":
		list, ok := value.([]any)
		if !ok || len(list) == 0 {
			return false
		}
		for _, item := range list {
			s, ok := item.(string)
			if !ok || !validClientName(s) {
				return false
			}
		}
		return true
	case "tags":
		list, ok := value.([]any)
		if !ok || len(list) == 0 {
			return false
		}
		for _, item := range list {
			if _, ok := item.(string); !ok {
				return false
			}
		}
		return true
	case "hours":
		_, ok := parseHours(value)
		return ok
	case "intent":
		s, ok := value.(string)
		return ok && len(s) > 0 && len(s) <= 500
	default:
		return false
	}
}

// validClientName is lg_client:valid/1: [A-Za-z0-9_.-]{1,32}.
func validClientName(s string) bool {
	if len(s) == 0 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '_' || c == '.' || c == '-':
		default:
			return false
		}
	}
	return true
}

var hoursPattern = regexp.MustCompile(`^(\d{1,2}):(\d{2})-(\d{1,2}):(\d{2})$`)

// parseHours implements lg_rules:parse_hours/1: "09:00-18:00" in local minutes.
// The end bound may be 24:00 (exclusive); the start bound may not.
func parseHours(v any) (int, bool) {
	s, ok := v.(string)
	if !ok {
		return 0, false
	}
	m := hoursPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	nums := make([]int, 4)
	for i := 0; i < 4; i++ {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return 0, false
		}
		nums[i] = n
	}
	h1, m1, h2, m2 := nums[0], nums[1], nums[2], nums[3]
	if h1 >= 24 || h2 > 24 || m1 >= 60 || m2 >= 60 {
		return 0, false
	}
	if h2 == 24 && m2 != 0 {
		return 0, false
	}
	return h1*60 + m1, true
}

// ----------------------------------------------------------------- plan ----

var (
	planKinds = []string{"minimax", "glm", "kimi"}

	balanceKinds = []string{"deepseek", "moonshot", "openrouter", "newapi"}
)

// Plan validates options.plan (lg_plan:validate/1):
// {kind: minimax|glm|kimi, reserve_pct?: 0..100, window_caps?: {name: 0..100}}.
func Plan(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	kind, ok := m["kind"].(string)
	if !ok {
		return false
	}
	if !contains(planKinds, kind) {
		return false
	}
	for key := range m {
		switch key {
		case "kind", "reserve_pct", "window_caps":
		default:
			return false
		}
	}
	if raw, present := m["reserve_pct"]; present && !pct(raw) {
		return false
	}
	if raw, present := m["window_caps"]; present {
		caps, ok := raw.(map[string]any)
		if !ok {
			return false
		}
		for name, value := range caps {
			if name == "" || !pct(value) {
				return false
			}
		}
	}
	return true
}

// Balance validates options.balance (lg_balance:validate/1):
// {kind: deepseek|moonshot|openrouter|newapi, alert_below?: number >= 0}.
func Balance(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	kind, ok := m["kind"].(string)
	if !ok {
		return false
	}
	if !contains(balanceKinds, kind) {
		return false
	}
	for key := range m {
		switch key {
		case "kind", "alert_below":
		default:
			return false
		}
	}
	if raw, present := m["alert_below"]; present {
		n, ok := toNumber(raw)
		if !ok || n < 0 {
			return false
		}
	}
	return true
}

func pct(v any) bool {
	n, ok := toInt(v)
	return ok && n >= 0 && n <= 100
}

func toNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case json.Number:
		n, err := x.Float64()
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

// MergeOptions validates input against spec and merges it onto existing. A null
// value removes the option and an unknown key is rejected, exactly like
// lg_options:merge/3.
func MergeOptions(spec map[string]Validator, input, existing map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(existing)+len(input))
	for key, value := range existing {
		out[key] = value
	}
	for key, value := range input {
		check, ok := spec[key]
		if !ok {
			return nil, fail("Invalid field: options.%s", key)
		}
		if value == nil {
			delete(out, key)
			continue
		}
		if !check(value) {
			return nil, fail("Invalid field: options.%s", key)
		}
		out[key] = value
	}
	return out, nil
}
