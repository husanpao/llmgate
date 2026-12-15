// Package tags normalises request tags: the attribution labels used by usage
// reporting and budgets.
package tags

import "strings"

// Limits from lg_tags.
const (
	MaxTags = 8
	MaxLen  = 64
)

// Normalize drops invalid tags, removes duplicates keeping the first occurrence,
// and caps the list at MaxTags, exactly like lg_tags:normalize/1.
func Normalize(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if !valid(v) || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
		if len(out) == MaxTags {
			break
		}
	}
	return out
}

// valid accepts non-empty tags of at most 64 bytes made of [A-Za-z0-9_.:/-].
func valid(t string) bool {
	if t == "" || len(t) > MaxLen {
		return false
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '_' || c == '.' || c == ':' || c == '/' || c == '-':
		default:
			return false
		}
	}
	return true
}

// FromHeader splits an X-LiteGate-Tags header value.
func FromHeader(value string) []string {
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return Normalize(parts)
}

// Merge appends several sources and normalises the result.
func Merge(lists ...[]string) []string {
	var all []string
	for _, list := range lists {
		all = append(all, list...)
	}
	return Normalize(all)
}
