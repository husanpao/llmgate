// Package logs stores request logs, recorded conversations, session summaries
// and hourly usage aggregates in SQLite.
//
// Writes go through a single goroutine fed by a bounded queue, exactly like the
// reference lg_store_writer, so batches are transactional and readers only see
// committed data. Reads flush the queue first, which is what makes "query right
// after a request" return the newest rows.
package logs

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Limits mirrored from lg_store.
const (
	DefaultLimit = 50
	MaxLimit     = 500
	SearchLimit  = 50
	SearchMax    = 200

	dataURIKeep   = 1024
	searchTextMax = 32768
	sessionListN  = 10
)

// Entry is one request log: the JSON document the console reads (Log) plus the
// recorded conversation (Messages, nil when nothing was recorded).
//
// Log fields follow lg_store:record/2: format, stream, route, key_id, user_id,
// credential, upstream_model, model_ref, status, error, usage, cost, duration_ms,
// attempts, finish_reason, client_aborted, ttft_ms, cache_hit, saved_usd, plan,
// plan_usd, tags, client, session, session_source, new_turn, redaction.
type Entry struct {
	ID       string
	Log      map[string]any
	Messages map[string]any
}

// NewID allocates a log id: hex of <<(MAX - TsUs):64, Seq:32>>, so ordering by
// id ascending lists newest first, exactly like the reference key format.
func NewID(now time.Time, seq uint32) string {
	var key [12]byte
	binary.BigEndian.PutUint64(key[:8], math.MaxUint64-uint64(now.UnixMicro()))
	binary.BigEndian.PutUint32(key[8:], seq)
	return hex.EncodeToString(key[:])
}

// idSeq keeps ids unique within one process (the reference uses a monotonic
// Erlang integer for the same purpose).
var idSeq atomic.Uint32

// NextID allocates an id for the current time.
func NextID() string { return NewID(time.Now(), idSeq.Add(1)) }

// ParseID returns the timestamp (milliseconds) encoded in a log id.
func ParseID(id string) (int64, bool) {
	if len(id) != 24 {
		return 0, false
	}
	raw, err := hex.DecodeString(id)
	if err != nil {
		return 0, false
	}
	us := math.MaxUint64 - binary.BigEndian.Uint64(raw[:8])
	return int64(us / 1000), true
}

// sanitizeTags keeps non-empty short string tags and clients, matching the
// reference filter (binary, non-empty, shorter than 256 bytes).
func sanitizeStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" && len(v) < 256 {
			out = append(out, v)
		}
	}
	return out
}

func stringField(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return v
	case fmt.Stringer:
		return v.String()
	default:
		return ""
	}
}

func boolField(m map[string]any, key string) bool {
	v, _ := m[key].(bool)
	return v
}

func intField(m map[string]any, key string) int64 {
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

func floatField(m map[string]any, key string) float64 {
	switch v := m[key].(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0
		}
		return f
	default:
		return 0
	}
}

func mapField(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

// tagsOf accepts []string (the writer API) and []any (decoded payloads).
func tagsOf(m map[string]any) []string {
	switch v := m["tags"].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// stripDataURIs replaces long inline base64 payloads with their length so image
// bodies never reach the database.
func stripDataURIs(v any) any {
	switch x := v.(type) {
	case string:
		if strings.HasPrefix(x, "data:") && len(x) > dataURIKeep {
			head, _, _ := strings.Cut(x, ",")
			return head + fmt.Sprintf(",[omitted %d bytes]", len(x))
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = stripDataURIs(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = stripDataURIs(val)
		}
		return out
	default:
		return v
	}
}

// truncateUTF8 cuts at a byte limit without leaving half a rune behind.
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// contentText flattens a message content value (string or Anthropic block list).
func contentText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			block, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := block["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

// searchBody builds the indexed text: last user message plus the response, both
// lowercased. Multi-turn history repeats earlier messages, so only the last user
// turn is indexed (lg_store:search_doc/2).
func searchBody(messages map[string]any) string {
	if messages == nil {
		return ""
	}
	request, _ := messages["request"].(map[string]any)
	var userText string
	if msgs, ok := request["messages"].([]any); ok {
		for _, item := range msgs {
			m, ok := item.(map[string]any)
			if !ok || m["role"] != "user" {
				continue
			}
			userText = contentText(m["content"])
		}
	}
	response, _ := messages["response"].(string)
	text := strings.TrimSpace(userText + "\n" + response)
	if text == "" {
		return ""
	}
	return truncateUTF8(strings.ToLower(text), searchTextMax)
}

// searchDoc is the FTS row for one log.
type searchDoc struct {
	body string
	ts   int64
}
