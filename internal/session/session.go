// Package session derives the conversation identity of one request: the session
// id (explicit header/body value or a derived hash) and whether the request
// starts a new turn. It mirrors lg_session and is shared by the gateway (log
// fields and rule routing) and the log store (backfilling earlier rows).
package session

import (
	"crypto/sha256"

	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

const (
	// maxID clips an explicit session id (lg_session ?MAX_ID).
	maxID = 128
	// prefix is how much of the system prompt and first user message feed the
	// derived hash (lg_session ?PREFIX).
	prefix = 2048
)

var headerNames = []string{
	"x-litegate-session", "x-session-affinity", "x-claude-code-session-id",
	"session-id", "session_id",
}

// ID returns the session id and its source ("explicit" or "derived"). h may be
// nil for stored requests that no longer carry their headers.
func ID(h http.Header, body map[string]any, keyID string) (string, string, bool) {
	for _, name := range headerNames {
		if h == nil {
			break
		}
		if v := h.Get(name); v != "" {
			return clip(v), "explicit", true
		}
	}
	if v := fromBody(body); v != "" {
		return clip(v), "explicit", true
	}
	return derived(body, keyID)
}

func clip(v string) string {
	if len(v) > maxID {
		return v[:maxID]
	}
	return v
}

func fromBody(body map[string]any) string {
	if v, ok := body["prompt_cache_key"].(string); ok && v != "" {
		return v
	}
	meta, ok := body["metadata"].(map[string]any)
	if !ok {
		return ""
	}
	userID, ok := meta["user_id"].(string)
	if !ok {
		return ""
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(userID), &parsed) == nil {
		if sid, ok := parsed["session_id"].(string); ok && sid != "" {
			return sid
		}
	}
	if parts := strings.Split(userID, "_session_"); len(parts) == 2 && parts[1] != "" {
		return parts[1]
	}
	return ""
}

func derived(body map[string]any, keyID string) (string, string, bool) {
	system := limit(systemText(body))
	first := limit(firstUserText(body))
	if system == "" && first == "" {
		return "", "", false
	}
	model, _ := body["model"].(string)
	h := sha256.New()
	for _, part := range []string{keyID, "\x00", model, "\x00", system, "\x00", first} {
		_, _ = h.Write([]byte(part))
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16]), "derived", true
}

func limit(s string) string {
	if len(s) > prefix {
		return s[:prefix]
	}
	return s
}

// NewTurn reports whether the request starts a new conversation turn
// (lg_session:new_turn/2): the last message is a user utterance, not a tool
// result. Non-message requests count as a new turn.
func NewTurn(format string, body map[string]any) bool {
	if format == "responses" {
		return responsesTurn(body)
	}
	ms, ok := body["messages"].([]any)
	if !ok || len(ms) == 0 {
		return true
	}
	for i := len(ms) - 1; i >= 0; i-- {
		msg, ok := ms[i].(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		if role == "system" || role == "developer" {
			continue
		}
		return userTurn(msg)
	}
	return true
}

func responsesTurn(body map[string]any) bool {
	switch in := body["input"].(type) {
	case string:
		return true
	case []any:
		if len(in) == 0 {
			return true
		}
		last, ok := in[len(in)-1].(map[string]any)
		if !ok {
			return false
		}
		if t, _ := last["type"].(string); t == "function_call_output" || t == "custom_tool_call_output" {
			return false
		}
		if role, ok := last["role"].(string); ok {
			return role == "user"
		}
		if t, _ := last["type"].(string); t == "message" {
			role, _ := last["role"].(string)
			return role == "user"
		}
		return false
	default:
		return true
	}
}

func userTurn(msg map[string]any) bool {
	role, _ := msg["role"].(string)
	if role != "user" {
		return false
	}
	parts, ok := msg["content"].([]any)
	if !ok {
		return true
	}
	for _, part := range parts {
		if p, ok := part.(map[string]any); ok {
			if t, _ := p["type"].(string); t == "tool_result" {
				return false
			}
		}
	}
	return true
}

// AsMessages normalizes a request into {system, messages} for token estimation
// and image detection (lg_session:as_messages/1).
func AsMessages(body map[string]any) map[string]any {
	if _, ok := body["messages"]; ok {
		return body
	}
	return map[string]any{
		"system":   systemText(body),
		"messages": messages(body),
		"tools":    body["tools"],
	}
}

// LastUserText is the text of the last user message, clipped to max bytes.
func LastUserText(body map[string]any, max int) string {
	var last map[string]any
	for _, raw := range messages(body) {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role == "user" {
			last = msg
		}
	}
	if last == nil {
		return ""
	}
	text := text(last["content"])
	if len(text) > max {
		text = text[:max]
	}
	return text
}

// HasImages reports whether any message part is an image (lg_rules:has_images/1).
func HasImages(body map[string]any) bool {
	ms, _ := AsMessages(body)["messages"].([]any)
	for _, raw := range ms {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		parts, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		for _, part := range parts {
			p, ok := part.(map[string]any)
			if !ok {
				continue
			}
			switch t, _ := p["type"].(string); t {
			case "image", "image_url", "input_image":
				return true
			}
		}
	}
	return false
}

// Thinking reports whether the request asks for reasoning output
// (lg_rules:thinking/2).
func Thinking(format string, body map[string]any) bool {
	switch format {
	case "anthropic":
		if th, ok := body["thinking"].(map[string]any); ok {
			t, _ := th["type"].(string)
			return t != "disabled"
		}
	case "openai":
		if e, ok := body["reasoning_effort"]; ok && e != nil {
			s, _ := e.(string)
			return s != "none"
		}
	case "responses":
		switch r := body["reasoning"].(type) {
		case map[string]any:
			if e, ok := r["effort"]; ok && e != nil {
				s, _ := e.(string)
				return s != "none"
			}
			return true
		}
	}
	return false
}

func systemText(body map[string]any) string {
	if s, ok := body["system"]; ok {
		return text(s)
	}
	if s, ok := body["instructions"]; ok {
		return text(s)
	}
	ms, ok := body["messages"].([]any)
	if !ok {
		return ""
	}
	var b strings.Builder
	for _, raw := range ms {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		if role == "system" || role == "developer" {
			b.WriteString(text(msg["content"]))
		}
	}
	return b.String()
}

func firstUserText(body map[string]any) string {
	for _, raw := range messages(body) {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role == "user" {
			return text(msg["content"])
		}
	}
	return ""
}

func messages(body map[string]any) []any {
	if ms, ok := body["messages"].([]any); ok {
		return ms
	}
	switch in := body["input"].(type) {
	case string:
		return []any{map[string]any{"role": "user", "content": in}}
	case []any:
		out := make([]any, 0, len(in))
		for _, raw := range in {
			msg, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if _, ok := msg["role"]; !ok {
				t, _ := msg["type"].(string)
				msg = cloneMsg(msg)
				msg["role"] = t
			}
			out = append(out, msg)
		}
		return out
	default:
		return nil
	}
}

func cloneMsg(msg map[string]any) map[string]any {
	out := make(map[string]any, len(msg)+1)
	for k, v := range msg {
		out[k] = v
	}
	return out
}

func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case []any:
		var b strings.Builder
		for _, part := range x {
			switch p := part.(type) {
			case string:
				b.WriteString(p)
			case map[string]any:
				if t, ok := p["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	default:
		return ""
	}
}
