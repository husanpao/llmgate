package route

import "net/url"

// Validator checks one option value (lg_options:valid/2).
type Validator func(v any) bool

// RouteSpec, CredentialSpec and KeySpec mirror lg_options' specs: the JSON key
// is validated by type. Rules, strategy, classifier, plan and balance carry
// nested structures that later milestones validate in depth; for now they only
// have to be objects or strings of the expected shape.
var (
	RouteSpec = map[string]Validator{
		"cache_ttl_s":    NonNegInt,
		"loop_guard":     Bool,
		"redact":         Bool,
		"strategy":       IsMap,
		"rules":          IsMap,
		"classifier":     StringOrMap,
		"intent_engine":  Enum("llm", "laya", "slm", "systemone"),
		"decision_route": StringOrMap,
		"decision_style": Enum("noul", "choice"),
		"affinity":       Enum("auto", "session", "off"),
	}
	CredentialSpec = map[string]Validator{
		"responses_api":      Bool,
		"responses_base_url": HTTPURL,
		"max_concurrency":    NonNegInt,
		"max_rpm":            NonNegInt,
		"structured_output":  Enum("native", "tool"),
		"plan":               IsMap,
		"balance":            IsMap,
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

// StringOrMap accepts the shapes the classifier references use.
func StringOrMap(v any) bool {
	switch v.(type) {
	case string, map[string]any:
		return true
	default:
		return false
	}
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

// MergeOptions validates input against spec. A null value removes the option and
// an unknown key is rejected, exactly like lg_options:merge/3.
func MergeOptions(spec map[string]Validator, input map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(input))
	for key, value := range input {
		check, ok := spec[key]
		if !ok {
			return nil, fail("Invalid field: options.%s", key)
		}
		if value == nil {
			continue
		}
		if !check(value) {
			return nil, fail("Invalid field: options.%s", key)
		}
		out[key] = value
	}
	return out, nil
}
