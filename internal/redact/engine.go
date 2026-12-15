package redact

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Span is one detected sensitive value.
type Span struct {
	Start  int
	End    int
	Kind   string
	Finder string
}

// Stats mirrors lg_redact's per-request counters.
type Stats struct {
	Types    map[string]int64
	Sources  map[string]int64
	Warned   map[string]int64
	Blocked  map[string]int64
	Shaped   map[string]int64
	Fallback int64
}

// NewStats builds empty counters.
func NewStats() Stats {
	return Stats{
		Types: map[string]int64{}, Sources: map[string]int64{}, Warned: map[string]int64{},
		Blocked: map[string]int64{}, Shaped: map[string]int64{},
	}
}

// Map renders the counters as the API document.
func (s Stats) Map() map[string]any {
	return map[string]any{
		"types": s.Types, "sources": s.Sources, "warned": s.Warned,
		"blocked": s.Blocked, "shaped": s.Shaped, "fallback": s.Fallback,
	}
}

// Empty reports whether nothing matched.
func (s Stats) Empty() bool {
	return len(s.Types) == 0 && len(s.Warned) == 0 && len(s.Blocked) == 0
}

// Summary renders the per-request log document, adding the group totals
// (lg_redact:summary/2). It returns nil when nothing matched.
func (s Stats) Summary(e *Engine) map[string]any {
	if s.Empty() {
		return nil
	}
	out := s.Map()
	groups := map[string]int64{}
	for kind, n := range s.Types {
		groups[e.Groups[kind]] += n
	}
	for kind, n := range s.Warned {
		groups[e.Groups[kind]] += n
	}
	out["groups"] = groups
	return out
}

// BlockedKinds lists the blocked types in ascending order.
func (s Stats) BlockedKinds() []string {
	if len(s.Blocked) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.Blocked))
	for kind := range s.Blocked {
		out = append(out, kind)
	}
	sort.Strings(out)
	return out
}

type detector struct {
	kind string
	re   *regexp.Regexp
}

var detectors = []detector{
	{"PRIVATE_KEY", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)},
	{"JWT", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\b`)},
	{"API_KEY", regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|sk-proj-[A-Za-z0-9_-]{16,}|ghp_[A-Za-z0-9]{30,}|gho_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{30,})\b`)},
	{"SECRET", regexp.MustCompile(`(?i)\b(?:api[_-]?key|secret|access[_-]?token|client[_-]?secret)\b\s*[:=]\s*["']?[A-Za-z0-9/+=_-]{8,}["']?`)},
	{"PASSWORD", regexp.MustCompile(`(?i)\b(?:password|passwd|pwd)\b\s*[:=]\s*["']?[^\s"',;]{3,}["']?`)},
	{"CRYPTO", regexp.MustCompile(`\b(?:bc1[a-zA-HJ-NP-Z0-9]{25,62}|[13][a-km-zA-HJ-NP-Z1-9]{25,34}|0x[a-fA-F0-9]{40})\b`)},
	{"MAC", regexp.MustCompile(`\b(?:[0-9A-Fa-f]{2}[:-]){5}[0-9A-Fa-f]{2}\b`)},
	{"IBAN", regexp.MustCompile(`\b[A-Z]{2}[0-9]{2}[A-Z0-9]{11,30}\b`)},
	{"EMAIL", regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)},
	{"BANK_CARD", regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`)},
	{"ID_NUMBER", regexp.MustCompile(`\b[1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[0-9Xx]\b`)},
	{"PHONE", regexp.MustCompile(`(?:\+?86[ -]?)?1[3-9]\d{9}\b|\+\d{1,3}[ -]?\d{6,14}\b`)},
	{"BIRTHDAY", regexp.MustCompile(`\b(?:19|20)\d{2}[-/.](?:0?[1-9]|1[0-2])[-/.](?:0?[1-9]|[12]\d|3[01])\b`)},
	{"SSN", regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)},
	{"PASSPORT", regexp.MustCompile(`\b[A-Z][0-9]{7,8}\b`)},
	{"IP", regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b|\b(?:[0-9A-Fa-f]{1,4}:){7}[0-9A-Fa-f]{1,4}\b`)},
	{"BUCKET", regexp.MustCompile(`\b(?:s3|oss|cos|gs)://[A-Za-z0-9._-]+`)},
	{"USER_HOST", regexp.MustCompile(`\b[A-Za-z0-9._-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)},
	{"HOME_USER", regexp.MustCompile(`(?:^|\s)/(?:home|Users)/[A-Za-z0-9._-]+`)},
}

var placeholderRE = regexp.MustCompile(`\[\[LG_[A-Z][A-Z0-9_]*_\d+\]\]`)

// Detect finds the enabled spans in text.
func (e *Engine) Detect(text string) []Span {
	var spans []Span
	skip := placeholderSpans(text)
	for _, d := range detectors {
		if !e.Enabled[d.kind] {
			continue
		}
		for _, loc := range d.re.FindAllStringIndex(text, -1) {
			if overlapsAny(loc[0], loc[1], skip) {
				continue
			}
			value := text[loc[0]:loc[1]]
			if !validValue(d.kind, value) {
				continue
			}
			spans = append(spans, Span{Start: loc[0], End: loc[1], Kind: d.kind, Finder: "builtin"})
		}
	}
	for _, w := range e.Words {
		if w.Text == "" {
			continue
		}
		pattern := regexp.QuoteMeta(w.Text)
		if w.WholeWord {
			pattern = `\b` + pattern + `\b`
		}
		if w.IgnoreCase {
			pattern = "(?i)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			continue
		}
		for _, loc := range re.FindAllStringIndex(text, -1) {
			if overlapsAny(loc[0], loc[1], skip) {
				continue
			}
			spans = append(spans, Span{Start: loc[0], End: loc[1], Kind: w.Kind, Finder: "user"})
		}
	}
	for _, ct := range e.Customs {
		code, _ := ct["code"].(string)
		for _, raw := range asList(ct["regex"]) {
			rule, _ := raw.(map[string]any)
			if rule == nil {
				continue
			}
			re, err := regexp.Compile(asString(rule["pattern"]))
			if err != nil {
				continue
			}
			group := int(int64OrDefault(rule["group"], 0))
			min := int64OrDefault(rule["min"], 1)
			max := int64OrDefault(rule["max"], 500)
			check := asString(rule["check"])
			for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
				start, end := m[0], m[1]
				if 2*group+1 < len(m) && m[2*group] >= 0 {
					start, end = m[2*group], m[2*group+1]
				}
				value := text[start:end]
				length := int64(len(value))
				if length < min || length > max || !checkValue(check, value) {
					continue
				}
				if overlapsAny(start, end, skip) {
					continue
				}
				spans = append(spans, Span{Start: start, End: end, Kind: code, Finder: "user"})
			}
		}
	}
	spans = e.dropNever(text, spans)
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].Start != spans[j].Start {
			return spans[i].Start < spans[j].Start
		}
		return spans[i].End > spans[j].End
	})
	out := make([]Span, 0, len(spans))
	last := 0
	for _, sp := range spans {
		if sp.Start < last {
			continue
		}
		out = append(out, sp)
		last = sp.End
	}
	return out
}

func (e *Engine) dropNever(text string, spans []Span) []Span {
	if len(e.Never) == 0 {
		return spans
	}
	out := make([]Span, 0, len(spans))
	for _, sp := range spans {
		if sp.Finder == "user" {
			out = append(out, sp)
			continue
		}
		value := text[sp.Start:sp.End]
		keep := true
		for _, never := range e.Never {
			if never != "" && strings.Contains(value, never) {
				keep = false
				break
			}
		}
		if keep {
			out = append(out, sp)
		}
	}
	return out
}

func placeholderSpans(text string) [][2]int {
	locs := placeholderRE.FindAllStringIndex(text, -1)
	out := make([][2]int, 0, len(locs))
	for _, loc := range locs {
		out = append(out, [2]int{loc[0], loc[1]})
	}
	return out
}

func overlapsAny(start, end int, spans [][2]int) bool {
	for _, sp := range spans {
		if start < sp[1] && sp[0] < end {
			return true
		}
	}
	return false
}

func validValue(kind, value string) bool {
	switch kind {
	case "BANK_CARD":
		return luhn(digits(value)) && len(digits(value)) >= 13
	case "ID_NUMBER":
		return len(value) == 18
	case "PHONE":
		return len(digits(value)) >= 7
	}
	return true
}

func checkValue(check, value string) bool {
	switch check {
	case "luhn":
		return luhn(digits(value))
	case "length":
		return len(value) > 0
	}
	return true
}

func digits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func luhn(s string) bool {
	if len(s) < 2 {
		return false
	}
	sum := 0
	double := false
	for i := len(s) - 1; i >= 0; i-- {
		d := int(s[i] - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}

// Preview result: segments, masked, restored, stats.
type Preview struct {
	Segments []map[string]any
	Masked   string
	Restored string
	Stats    Stats
}

type replacement struct {
	value       string
	placeholder string
	kind        string
	action      string
	format      string
	changed     bool
}

// RunPreview applies the engine to one text (no stats side effects outside the
// returned document).
func (e *Engine) RunPreview(text string) Preview {
	spans := e.Detect(text)
	forward := map[string]string{}
	reverse := map[string]string{}
	stats := NewStats()
	segments := []map[string]any{}
	last := 0
	var masked strings.Builder
	for _, sp := range spans {
		if sp.Start > last {
			gap := text[last:sp.Start]
			segments = append(segments, map[string]any{"text": gap})
			masked.WriteString(gap)
		}
		value := text[sp.Start:sp.End]
		action := "mask"
		if a, ok := e.Actions[sp.Kind]; ok {
			action = a
		}
		out := value
		if action == "warn" {
			stats.Warned[sp.Kind]++
		} else {
			if ph, ok := forward[value]; ok {
				out = ph
			} else {
				out = fmt.Sprintf("[[LG_%s_%d]]", sp.Kind, len(forward)+1)
				forward[value] = out
				reverse[out] = value
			}
			stats.Types[sp.Kind]++
			stats.Sources[finderSource(sp.Finder)]++
			if action == "block" {
				stats.Blocked[sp.Kind]++
			}
		}
		seg := map[string]any{
			"text": value, "kind": sp.Kind, "source": finderSource(sp.Finder),
			"action": action, "placeholder": nil, "format": "placeholder",
		}
		if out != value {
			seg["placeholder"] = out
			if e.Formats[sp.Kind] == "shape" {
				seg["format"] = "shape"
			}
		}
		segments = append(segments, seg)
		masked.WriteString(out)
		last = sp.End
	}
	if last < len(text) {
		segments = append(segments, map[string]any{"text": text[last:]})
		masked.WriteString(text[last:])
	}
	restored := masked.String()
	for ph, value := range reverse {
		restored = strings.ReplaceAll(restored, ph, value)
	}
	return Preview{Segments: segments, Masked: masked.String(), Restored: restored, Stats: stats}
}

func finderSource(finder string) string {
	switch finder {
	case "model":
		return "model"
	case "user":
		return "custom"
	case "zhname":
		return "heuristic"
	}
	return "rule"
}

// Digest masks a value for the per-value index (no plaintext stored).
func Digest(value string) string {
	sum := sha256.Sum256([]byte("litegate/redact-value/v1\x00" + value))
	return hex.EncodeToString(sum[:])
}

// Head renders the recognisable prefix of a value (lg_store_redact:head/1).
func Head(kind, value string) string {
	if isKeyKind(kind) && len(value) > 4 {
		keep := 4
		if keep > len(value)/4 {
			keep = len(value) / 4
		}
		if keep < 1 {
			keep = 1
		}
		return value[:keep]
	}
	runes := []rune(value)
	if len(runes) == 0 {
		return ""
	}
	return string(runes[0])
}

func isKeyKind(kind string) bool {
	switch kind {
	case "API_KEY", "JWT", "SECRET", "PASSWORD", "PRIVATE_KEY", "CRYPTO":
		return true
	}
	return false
}

// RedactBody walks a JSON document and rewrites every string; it returns the
// new document and the overall stats. Restore maps are kept by the caller.
func (e *Engine) ScanText(text string, forward, reverse map[string]string, stats *Stats) string {
	spans := e.Detect(text)
	if len(spans) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, sp := range spans {
		b.WriteString(text[last:sp.Start])
		value := text[sp.Start:sp.End]
		action := e.Actions[sp.Kind]
		if action == "warn" {
			stats.Warned[sp.Kind]++
			b.WriteString(value)
		} else {
			ph, ok := forward[value]
			if !ok {
				ph = fmt.Sprintf("[[LG_%s_%d]]", sp.Kind, len(forward)+1)
				forward[value] = ph
				reverse[ph] = value
			}
			b.WriteString(ph)
			stats.Types[sp.Kind]++
			stats.Sources[finderSource(sp.Finder)]++
			if action == "block" {
				stats.Blocked[sp.Kind]++
			}
		}
		last = sp.End
	}
	b.WriteString(text[last:])
	return b.String()
}

// Restore replaces placeholders with the original values.
func Restore(text string, reverse map[string]string) string {
	if len(reverse) == 0 {
		return text
	}
	keys := make([]string, 0, len(reverse))
	for k := range reverse {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, k := range keys {
		text = strings.ReplaceAll(text, k, reverse[k])
	}
	return text
}

// skipKeys are document keys whose values are upstream-signed or inline data
// and must not be rewritten (lg_redact ?SKIP_KEYS).
var skipKeys = map[string]bool{"signature": true, "encrypted_content": true, "data": true}

// ScanValue walks a decoded JSON document and rewrites every string, skipping
// signed content and data: URLs. It mirrors lg_redact:scan/2.
func (e *Engine) ScanValue(v any, forward, reverse map[string]string, stats *Stats) any {
	switch x := v.(type) {
	case map[string]any:
		if t, ok := x["type"].(string); ok && (t == "thinking" || t == "redacted_thinking") {
			return x
		}
		out := make(map[string]any, len(x))
		for k, item := range x {
			if skipKeys[k] {
				out[k] = item
				continue
			}
			out[k] = e.ScanValue(item, forward, reverse, stats)
		}
		return out
	case []any:
		out := make([]any, 0, len(x))
		for _, item := range x {
			out = append(out, e.ScanValue(item, forward, reverse, stats))
		}
		return out
	case string:
		if strings.HasPrefix(x, "data:") {
			return x
		}
		return e.ScanText(x, forward, reverse, stats)
	default:
		return v
	}
}

// RestoreJSON replaces placeholders inside a JSON document with the JSON-escaped
// original values (lg_redact:restore_json/2).
func RestoreJSON(data []byte, reverse map[string]string) []byte {
	if len(reverse) == 0 || !strings.Contains(string(data), "[[LG_") {
		return data
	}
	text := string(data)
	for ph, value := range reverse {
		if !strings.Contains(text, ph) {
			continue
		}
		encoded, err := jsonMarshalString(value)
		if err != nil {
			continue
		}
		text = strings.ReplaceAll(text, ph, encoded)
	}
	return []byte(text)
}

func jsonMarshalString(value string) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(raw[1 : len(raw)-1]), nil
}
