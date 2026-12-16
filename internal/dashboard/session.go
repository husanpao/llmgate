package dashboard

import "encoding/json"

// Session event kinds pushed on the same WebSocket/SSE connections as the
// aggregate frames.
const (
	SessionStart      = "start"
	SessionFirstToken = "first_token"
	SessionDelta      = "delta"
	SessionEnd        = "end"
)

// maxSessionPerSec caps the session frames one connection receives per second.
// Excess frames are dropped and counted in session_dropped (rate limit).
const maxSessionPerSec = 200

// sessionTextLimit bounds the generated text carried by one delta frame.
const sessionTextLimit = 256

// SessionEvent is one real-time event of an in-flight request. It never
// carries the request prompt: Delta is generated output only, truncated to
// sessionTextLimit runes.
type SessionEvent struct {
	Kind          string
	RequestID     string
	UserID        string
	Model         string
	Route         string
	Key           string
	UpstreamModel string
	Credential    string
	Status        int
	Stream        bool
	TTFTMs        int64
	Tokens        int64
	InputTokens   int64
	OutputTokens  int64
	ElapsedMs     int64
	Delta         string
	CostUSD       float64
	ErrorKind     string
	ErrorMessage  string
	At            int64 // milliseconds; defaults to the hub clock
}

// SessionError is the failure detail of a finished session event.
type SessionError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// SessionFrame is the session object of a "session" frame.
type SessionFrame struct {
	Event         string        `json:"event"`
	RequestID     string        `json:"request_id"`
	Model         string        `json:"model"`
	Route         string        `json:"route"`
	Key           string        `json:"key"`
	UpstreamModel string        `json:"upstream_model,omitempty"`
	Credential    string        `json:"credential,omitempty"`
	User          string        `json:"user,omitempty"`
	Status        int           `json:"status"`
	Stream        bool          `json:"stream"`
	TTFTMs        int64         `json:"ttft_ms"`
	Tokens        int64         `json:"tokens"`
	InputTokens   int64         `json:"input_tokens,omitempty"`
	OutputTokens  int64         `json:"output_tokens,omitempty"`
	ElapsedMs     int64         `json:"elapsed_ms"`
	Delta         string        `json:"delta"`
	Truncated     bool          `json:"truncated,omitempty"`
	CostUSD       float64       `json:"cost_usd,omitempty"`
	Error         *SessionError `json:"error,omitempty"`
}

// WantsSession reports whether any dashboard connection could consume session
// events, so the gateway can skip text extraction when nobody listens.
func (h *Hub) WantsSession() bool {
	return h != nil && h.subsN.Load() > 0
}

// Session publishes one real-time request event. Administrators receive every
// event; user connections only receive their own. Delivery is non-blocking:
// a full queue or the per-second budget drops the frame and increments the
// subscriber's session drop counter instead of slowing the gateway.
func (h *Hub) Session(ev SessionEvent) {
	if h == nil || ev.RequestID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now().UnixMilli()
	if ev.At == 0 {
		ev.At = now
	}
	delta, truncated := clipText(ev.Delta, sessionTextLimit)
	out := &SessionFrame{
		Event: ev.Kind, RequestID: ev.RequestID, Model: ev.Model, Route: ev.Route,
		Key: ev.Key, UpstreamModel: ev.UpstreamModel, Status: ev.Status, Stream: ev.Stream,
		TTFTMs: ev.TTFTMs, Tokens: ev.Tokens, InputTokens: ev.InputTokens,
		OutputTokens: ev.OutputTokens, ElapsedMs: ev.ElapsedMs, Delta: delta,
		Truncated: truncated, CostUSD: ev.CostUSD,
	}
	if ev.ErrorKind != "" || ev.ErrorMessage != "" {
		out.Error = &SessionError{Kind: ev.ErrorKind, Message: ev.ErrorMessage}
	}
	sec := now / 1000
	for _, s := range h.subs {
		admin := s.role == "admin"
		if !admin && (ev.UserID == "" || s.userID != ev.UserID) {
			continue
		}
		if s.sessionSec != sec {
			s.sessionSec = sec
			s.sessionCount = 0
		}
		if s.sessionCount >= maxSessionPerSec {
			s.sessionDropped++
			continue
		}
		s.sessionCount++
		frame := *out
		if admin {
			frame.Credential = ev.Credential
			frame.User = ev.UserID
		} else if h.hideUserText != nil && h.hideUserText() {
			// live_text_for_users=false: never send generated text to users.
			frame.Delta = ""
			frame.Truncated = false
		}
		h.enqueueSessionLocked(s, Frame{
			Type: "session", TS: ev.At, Seq: h.seq, Scope: s.role,
			SessionDropped: s.sessionDropped, Session: &frame,
		})
	}
}

// enqueueSessionLocked drops the frame when the connection is backed up. Unlike
// enqueueLocked it never counts the subscriber as stuck: session events are
// ephemeral and the next snapshot repairs state.
func (h *Hub) enqueueSessionLocked(s *Subscriber, frame Frame) {
	body, err := json.Marshal(frame)
	if err != nil {
		return
	}
	select {
	case s.ch <- body:
	default:
		s.sessionDropped++
	}
}

// clipText truncates s to limit runes and reports whether it was cut.
func clipText(s string, limit int) (string, bool) {
	if s == "" {
		return "", false
	}
	if len([]rune(s)) <= limit {
		return s, false
	}
	r := []rune(s)
	return string(r[:limit]) + "…", true
}
