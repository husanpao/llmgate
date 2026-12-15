package otlp

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// traceparentRE validates a W3C traceparent version 00 header.
var traceparentRE = regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-[0-9a-f]{2}$`)

// buildSpans renders the trace of one finished request: root span first, then
// the per-attempt spans (lg_otlp:spans/3).
func buildSpans(e *Exporter, cfg Config, log, messages map[string]any, extra Extra) []map[string]any {
	endMs := extra.EndedAt
	if endMs == 0 {
		endMs = e.now().UnixMilli()
	}
	startMs := extra.StartedAt
	if startMs == 0 {
		startMs = endMs - intVal(log, "duration_ms")
	}
	traceID, parent := "00000000000000000000000000000000", ""
	if id, p, ok := parseTraceparent(extra.Traceparent); ok {
		traceID, parent = id, p
	} else {
		traceID = randomHex(16)
	}
	rootID := randomHex(8)
	status := int(intVal(log, "status"))
	if status == 0 {
		status = 200
	}
	bodies := cfg.Bodies && messages != nil

	root := map[string]any{
		"litegate.request_id":       strVal(log, "id"),
		"litegate.route":            strVal(log, "route"),
		"litegate.model":            strVal(log, "model"),
		"litegate.format":           strVal(log, "format"),
		"litegate.client":           strVal(log, "client"),
		"litegate.stream":           boolVal(log, "stream"),
		"litegate.cache_hit":        boolVal(log, "cache_hit"),
		"http.response.status_code": status,
		"langfuse.trace.name":       strVal(log, "route"),
		"langfuse.user.id":          keyName(log),
		"langfuse.session.id":       strVal(log, "session"),
		"langfuse.trace.tags":       stringList(log["tags"]),
		"litegate.rule":             log["rule"],
		"litegate.routed_to":        strVal(log, "routed_to"),
		"langfuse.trace.input":      bodyText(bodies, messages, "request"),
		"langfuse.trace.output":     bodyText(bodies, messages, "response"),
	}
	rootStatus := map[string]any{"code": 1}
	if status >= 400 {
		message := ""
		if errObj, ok := log["error"].(map[string]any); ok {
			message, _ = errObj["message"].(string)
		}
		if message == "" {
			message = "HTTP " + strconv.Itoa(status)
		}
		rootStatus = map[string]any{"code": 2, "message": message}
	}
	spans := []map[string]any{newSpan(traceID, rootID, parent, "litegate.request", 2, startMs, endMs, root, rootStatus)}

	attempts := attemptList(log["attempt_list"])
	for i, a := range attempts {
		final := i == len(attempts)-1 && boolVal(a, "ok")
		spans = append(spans, attemptSpan(e, cfg, traceID, rootID, log, messages, a, final, bodies))
	}
	return spans
}

func attemptSpan(e *Exporter, cfg Config, traceID, rootID string, log, messages, a map[string]any,
	final, bodies bool) map[string]any {

	start := intVal(a, "started_at")
	end := start + intVal(a, "duration_ms")
	credID := strVal(a, "credential")
	cred, _ := e.credential(credID)
	outcome := strVal(a, "kind")
	if boolVal(a, "busy") {
		outcome = "busy"
	} else if boolVal(a, "ok") {
		outcome = "ok"
	} else if outcome == "" {
		outcome = "error"
	}
	base := map[string]any{
		"litegate.credential":      credID,
		"litegate.credential_name": cred.Name,
		"litegate.route":           strVal(a, "route"),
		"litegate.outcome":         outcome,
		"gen_ai.system":            genAISystem(cred),
		"gen_ai.request.model":     strVal(log, "model"),
		"gen_ai.response.model":    strVal(a, "upstream_model"),
	}
	if final {
		for k, v := range finalAttrs(e, cfg, log, messages, bodies) {
			base[k] = v
		}
	}
	st := map[string]any{"code": 2, "message": strVal(a, "message")}
	if boolVal(a, "ok") {
		st = map[string]any{"code": 1}
	} else if st["message"] == "" {
		st["message"] = "attempt failed"
	}
	return newSpan(traceID, randomHex(8), rootID, "litegate.attempt", 3, start, end, base, st)
}

// finalAttrs adds usage, TTFT, cost details and bodies to the successful attempt
// (lg_otlp:final_attrs/3).
func finalAttrs(e *Exporter, cfg Config, log, messages map[string]any, bodies bool) map[string]any {
	usage, _ := log["usage"].(map[string]any)
	cost, hasCost := floatVal(log, "cost")
	if plan, ok := log["plan"].(bool); ok && plan {
		if v, ok := floatVal(log, "plan_usd"); ok {
			cost, hasCost = v, true
		}
	}
	attrs := map[string]any{
		"gen_ai.usage.input_tokens":                optionalInt(usage, "input"),
		"gen_ai.usage.output_tokens":               optionalInt(usage, "output"),
		"gen_ai.usage.cache_read_input_tokens":     optionalInt(usage, "cache_read"),
		"gen_ai.usage.cache_creation_input_tokens": optionalInt(usage, "cache_write"),
		"gen_ai.usage.reasoning_tokens":            optionalInt(usage, "reasoning"),
		"litegate.ttft_ms":                         optionalInt(log, "ttft_ms"),
		"langfuse.observation.type":                "generation",
		"langfuse.observation.model.name":          modelName(log),
		"langfuse.observation.input":               bodyText(bodies, messages, "request"),
		"langfuse.observation.output":              bodyText(bodies, messages, "response"),
	}
	if reason := strVal(log, "finish_reason"); reason != "" {
		attrs["gen_ai.response.finish_reasons"] = []string{reason}
	}
	if _, ok := usage["input"]; ok {
		in, _ := floatVal(usage, "input")
		out, _ := floatVal(usage, "output")
		if text, err := json.Marshal(map[string]any{"input": in, "output": out, "total": in + out}); err == nil {
			attrs["langfuse.observation.usage_details"] = string(text)
		}
	}
	if hasCost && len(usage) > 0 {
		if details, ok := costDetails(e, log, usage, cost); ok {
			attrs["langfuse.observation.cost_details"] = details
		}
	}
	return attrs
}

// costDetails splits the cost into input/output using the catalog price of the
// routed model (lg_otlp:cost_details/3). Without a model reference nothing is
// sent, leaving Langfuse to price the generation itself.
func costDetails(e *Exporter, log, usage map[string]any, cost float64) (string, bool) {
	ref := stringList(log["model_ref"])
	if len(ref) != 2 || e.opts.Pricing == nil {
		return "", false
	}
	prices, ok := e.opts.Pricing(ref[0], ref[1])
	if !ok {
		return "", false
	}
	input, _ := floatVal(usage, "input")
	output, _ := floatVal(usage, "output")
	cacheRead, _ := floatVal(usage, "cache_read")
	cacheWrite, _ := floatVal(usage, "cache_write")
	in := (input*prices.Input + cacheRead*prices.CacheRead + cacheWrite*prices.CacheWrite) / 1e6
	out := output * prices.Output / 1e6
	text, err := json.Marshal(map[string]any{"input": in, "output": out, "total": cost})
	return string(text), err == nil
}

func modelName(log map[string]any) string {
	if ref := stringList(log["model_ref"]); len(ref) == 2 {
		return ref[1]
	}
	return strVal(log, "upstream_model")
}

func (e *Exporter) credential(id string) (CredentialInfo, bool) {
	if id == "" || e.opts.Credential == nil {
		return CredentialInfo{}, false
	}
	return e.opts.Credential(id)
}

func genAISystem(cred CredentialInfo) any {
	if cred.Provider != "" {
		return cred.Provider
	}
	if cred.Protocol != "" {
		return cred.Protocol
	}
	return nil
}

func keyName(log map[string]any) any {
	if name := strVal(log, "key_name"); name != "" {
		return name
	}
	if id := strVal(log, "key_id"); id != "" {
		return id
	}
	return nil
}

func bodyText(bodies bool, messages map[string]any, which string) any {
	if !bodies || messages == nil {
		return nil
	}
	switch which {
	case "request":
		if request, ok := messages["request"]; ok {
			if data, err := json.Marshal(request); err == nil {
				return clip(string(data))
			}
		}
	case "response":
		if response, ok := messages["response"].(string); ok {
			return clip(response)
		}
	}
	return nil
}

func clip(s string) string {
	if len(s) <= maxBodyBytes {
		return s
	}
	return s[:maxBodyBytes]
}

func newSpan(traceID, spanID, parent, name string, kind int, startMs, endMs int64,
	attributes map[string]any, status map[string]any) map[string]any {

	span := map[string]any{
		"traceId":           traceID,
		"spanId":            spanID,
		"name":              name,
		"kind":              kind,
		"startTimeUnixNano": strconv.FormatInt(startMs*1000000, 10),
		"endTimeUnixNano":   strconv.FormatInt(maxInt(startMs, endMs)*1000000, 10),
		"attributes":        attrs(attributes),
		"status":            status,
	}
	if parent != "" {
		span["parentSpanId"] = parent
	}
	return span
}

// attrs renders attributes sorted by key, skipping nil and empty values.
func attrs(m map[string]any) []any {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]any, 0, len(keys))
	for _, k := range keys {
		v := m[k]
		if v == nil {
			continue
		}
		switch x := v.(type) {
		case []string:
			if len(x) == 0 {
				continue
			}
		case string:
			if x == "" && k != "litegate.outcome" {
				continue
			}
		}
		out = append(out, map[string]any{"key": k, "value": attrValue(v)})
	}
	return out
}

func attrValue(v any) map[string]any {
	switch x := v.(type) {
	case bool:
		return map[string]any{"boolValue": x}
	case int:
		return map[string]any{"intValue": strconv.Itoa(x)}
	case int64:
		return map[string]any{"intValue": strconv.FormatInt(x, 10)}
	case float64:
		return map[string]any{"doubleValue": x}
	case string:
		return map[string]any{"stringValue": x}
	case []string:
		values := make([]any, len(x))
		for i, item := range x {
			values[i] = map[string]any{"stringValue": item}
		}
		return map[string]any{"arrayValue": map[string]any{"values": values}}
	case []any:
		values := make([]any, len(x))
		for i, item := range x {
			values[i] = attrValue(item)
		}
		return map[string]any{"arrayValue": map[string]any{"values": values}}
	default:
		return map[string]any{"stringValue": fmt.Sprint(v)}
	}
}

// parseTraceparent accepts a W3C version 00 header with non-zero ids.
func parseTraceparent(value string) (string, string, bool) {
	m := traceparentRE.FindStringSubmatch(strings.ToLower(strings.TrimSpace(value)))
	if m == nil {
		return "", "", false
	}
	if m[1] == "00000000000000000000000000000000" || m[2] == "0000000000000000" {
		return "", "", false
	}
	return m[1], m[2], true
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(buf)
}

// ------------------------------------------------------------- map helpers ---

func strVal(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	switch v := m[key].(type) {
	case string:
		return v
	case fmt.Stringer:
		return v.String()
	default:
		return ""
	}
}

func intVal(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case int:
		return int64(v)
	case int32:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0
		}
		return n
	default:
		return 0
	}
}

func optionalInt(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	if _, ok := m[key]; !ok {
		return nil
	}
	return intVal(m, key)
}

func floatVal(m map[string]any, key string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	switch v := m[key].(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func boolVal(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

func stringList(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func attemptList(v any) []map[string]any {
	switch x := v.(type) {
	case []map[string]any:
		return x
	case []any:
		out := make([]map[string]any, 0, len(x))
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func maxInt(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
