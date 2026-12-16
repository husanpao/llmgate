package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/husanpao/llmgate/internal/dashboard"
	"github.com/husanpao/llmgate/internal/protocol/sse"
	pstream "github.com/husanpao/llmgate/internal/protocol/stream"
	"github.com/husanpao/llmgate/internal/protocol/usage"
	"github.com/husanpao/llmgate/internal/routing"
)

// streamWriter owns the response writer for one SSE reply: it delays the 200
// until the upstream answered (or the hold timer fired), writes keepalive
// comments while nothing arrives and serializes all writes.
type streamWriter struct {
	mu        sync.Mutex
	w         http.ResponseWriter
	flusher   http.Flusher
	sent      bool
	closed    bool
	err       error
	start     time.Time
	holdAfter time.Duration
	keepalive time.Duration
	last      time.Time
	done      chan struct{}
	stopOnce  sync.Once
}

func newStreamWriter(w http.ResponseWriter, holdAfter, keepalive time.Duration) *streamWriter {
	fl, _ := w.(http.Flusher)
	return &streamWriter{
		w:         w,
		flusher:   fl,
		start:     time.Now(),
		holdAfter: holdAfter,
		keepalive: keepalive,
		last:      time.Now(),
		done:      make(chan struct{}),
	}
}

// run writes the hold comment frames and, after the stream is open, keepalives.
func (s *streamWriter) run() {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case now := <-ticker.C:
			s.mu.Lock()
			if s.closed {
				s.mu.Unlock()
				return
			}
			switch {
			case !s.sent && s.holdAfter > 0 && now.Sub(s.start) >= s.holdAfter:
				s.writeHeadLocked()
				s.writeLocked([]byte(": litegate waiting\n\n"))
			case s.sent && s.keepalive > 0 && now.Sub(s.last) >= s.keepalive:
				s.writeLocked([]byte(": keepalive\n\n"))
			}
			s.mu.Unlock()
		}
	}
}

func (s *streamWriter) stop() {
	s.stopOnce.Do(func() { close(s.done) })
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

// sentHeader reports whether the 200 and the SSE headers went out already.
func (s *streamWriter) sentHeader() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent
}

// write sends frames, opening the stream on the first call.
func (s *streamWriter) write(frames [][]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if len(frames) > 0 && !s.sent {
		s.writeHeadLocked()
	}
	for _, frame := range frames {
		if len(frame) == 0 {
			continue
		}
		s.writeLocked(frame)
	}
	if s.err == nil && s.flusher != nil {
		s.flusher.Flush()
	}
	return s.err
}

func (s *streamWriter) writeHeadLocked() {
	s.sent = true
	s.w.Header().Set("content-type", "text/event-stream")
	s.w.Header().Set("cache-control", "no-cache")
	s.w.Header().Set("x-accel-buffering", "no")
	s.w.WriteHeader(http.StatusOK)
}

func (s *streamWriter) writeLocked(frame []byte) {
	if s.err != nil {
		return
	}
	if _, err := s.w.Write(frame); err != nil {
		s.err = err
	}
	s.last = time.Now()
}

// clientWantsUsage mirrors lg_provider_stream:client_wants_usage/2.
func clientWantsUsage(f Format, body map[string]any) bool {
	if f != FormatOpenAI {
		return true
	}
	opts, ok := body["stream_options"].(map[string]any)
	if !ok {
		return false
	}
	v, _ := opts["include_usage"].(bool)
	return v
}

// streamProxy runs the streaming attempt loop: the 200 is only sent once an
// upstream answered, so failures before that still fall back and return a
// normal error code.
func (h *Handler) streamProxy(w http.ResponseWriter, r *http.Request, st *requestState,
	body map[string]any, cands []routing.Candidate, clientHeaders anthropicClientHeaders) {

	hold := time.Duration(h.cfg.Int("stream_hold_ms")) * time.Millisecond
	keepalive := time.Duration(h.cfg.Int("keepalive_ms")) * time.Millisecond
	h.playgroundHeaders(w, st)
	sw := newStreamWriter(w, hold, keepalive)
	go sw.run()
	defer sw.stop()

	var lastErr *upstreamError
	for i, cand := range cands {
		if h.holdExpired(sw) {
			lastErr = timeoutError("Upstream did not start streaming within the hold limit")
			lastErr.RetryAfterMs = 1000
			break
		}
		release, apiErr := h.admitCandidate(r.Context(), st, cand)
		if apiErr != nil {
			st.attempts = append(st.attempts, busyAttempt(cand, apiErr))
			lastErr = &upstreamError{Kind: "rate_limit", Status: apiErr.Status,
				Message: apiErr.Message, RetryAfterMs: int64(apiErr.RetryAfter) * 1000}
			h.log.Warn("route target throttled locally", "route", st.route,
				"credential", cand.Credential.ID, "model", cand.UpstreamModel,
				"reason", apiErr.Type, "remaining", len(cands)-i-1)
			if i < len(cands)-1 {
				continue
			}
			break
		}
		st.credential = cand.Credential.ID
		st.upstreamModel = cand.UpstreamModel
		req, apiErr := h.prepare(st.format, body, cand, true, clientHeaders)
		if apiErr != nil {
			release(st.usage)
			h.fail(w, st, body, apiErr, true)
			return
		}
		h.liveAttemptStart(st, cand)
		resp, cancel, upErr := h.openStream(r.Context(), req)
		if upErr != nil {
			release(st.usage)
			upErr.SameProtocol = sameProtocol(st.format, cand.Credential)
			info := attemptInfo(cand, 0, upErr, 0, false)
			h.liveAttemptEnd(st, info)
			st.attempts = append(st.attempts, info)
			if upErr.Kind == "client_closed" {
				h.recordClientClosed(st)
				return
			}
			lastErr = upErr
			h.settle(upErr, cand)
			h.log.Warn("route target failed", "route", st.route, "credential", cand.Credential.ID,
				"model", cand.UpstreamModel, "kind", upErr.Kind, "remaining", len(cands)-i-1)
			if !upErr.Retryable && upErr.Kind != "auth" {
				break
			}
			continue
		}
		h.liveAttemptEnd(st, attemptInfo(cand, 200, nil, 0, true))
		h.settle(nil, cand)
		st.credential = cand.Credential.ID
		st.upstreamModel = cand.UpstreamModel
		if cand.Credential.Provider != nil {
			st.provider = *cand.Credential.Provider
		}
		st.attempts = append(st.attempts, attemptInfo(cand, 200, nil, 0, true))
		h.gaugeActiveStreams(true)
		err := h.pump(r.Context(), resp, cancel, st, body, cand, sw)
		h.gaugeActiveStreams(false)
		release(st.usage) // 流式：名额持有到流结束（lg_router_attempt 的 done/1）
		_ = err
		return
	}
	if lastErr == nil {
		lastErr = &upstreamError{Kind: "network", Status: 503, Message: "No available upstream for this model"}
	}
	apiErr := toAPIError(st.format, lastErr.SameProtocol, lastErr)
	if sw.sentHeader() {
		// The hold frames already went out: end the stream with an error frame.
		st.status = apiErr.Status
		st.errKind = apiErr.Type
		st.errMessage = apiErr.Message
		st.errCode = apiErr.VendorCode
		st.errUpstreamStatus = apiErr.UpstreamStatus
		st.errRequestID = apiErr.RequestID
		st.errExplain = h.explainNotes(st, apiErr.ExplainKey)
		_ = sw.write([][]byte{errorFrame(st.format, apiErr.Type, apiErr.Message)})
		h.record(st, body, "")
		return
	}
	h.fail(w, st, body, apiErr, true)
}

func (h *Handler) holdExpired(sw *streamWriter) bool {
	max := h.cfg.Int("stream_hold_max_ms")
	if max <= 0 || sw.sentHeader() {
		return false
	}
	return time.Since(sw.start) >= time.Duration(max)*time.Millisecond
}

func (h *Handler) recordClientClosed(st *requestState) {
	st.status = 499
	st.errKind = "client_closed"
	st.errMessage = "Client closed the connection before the response"
	h.record(st, nil, "")
}

// pump relays one upstream stream to the client.
func (h *Handler) pump(ctx context.Context, resp *http.Response, cancel context.CancelFunc,
	st *requestState, body map[string]any, cand routing.Candidate, sw *streamWriter) error {

	defer cancel()
	defer func() { _ = resp.Body.Close() }()
	startedAt := time.Now()

	var protoStream *pstream.Stream
	var responses *respStream
	var native *nativeResponses
	switch {
	case st.format == FormatResponses && isNativeResponses(cand.Credential):
		native = &nativeResponses{}
	case st.format == FormatResponses:
		protoStream = pstream.New(pstream.Options{
			Client:    pstream.OpenAI,
			Upstream:  upstreamFormat(cand.Credential.Protocol),
			MapOutput: true,
		})
		responses = newRespStream(body)
	default:
		wantUsage := clientWantsUsage(st.format, body)
		protoStream = pstream.New(pstream.Options{
			Client:       clientStreamFormat(st.format),
			Upstream:     upstreamFormat(cand.Credential.Protocol),
			IncludeUsage: wantUsage,
			StripUsage:   !wantUsage,
		})
	}

	idle := time.Duration(h.cfg.Int("stream_idle_timeout_ms")) * time.Millisecond
	var lastRead atomic.Int64
	lastRead.Store(time.Now().UnixMilli())
	watchDone := make(chan struct{})
	defer close(watchDone)
	if idle > 0 {
		go func() {
			ticker := time.NewTicker(200 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-watchDone:
					return
				case <-ticker.C:
					if time.Since(time.UnixMilli(lastRead.Load())) >= idle {
						cancel()
						return
					}
				}
			}
		}()
	}

	buf := sse.NewBuffer()
	maxEvent := h.cfg.Int("sse_max_event_bytes")
	scratch := make([]byte, 32*1024)
	for {
		n, err := resp.Body.Read(scratch)
		if n > 0 {
			lastRead.Store(time.Now().UnixMilli())
			frames, outErr := h.relayEvents(buf.Feed(scratch[:n]), protoStream, responses, native, st)
			if len(frames) > 0 {
				if werr := sw.write(frames); werr != nil {
					h.finishStream(st, body, protoStream, responses, native, true)
					return werr
				}
			}
			if outErr != nil {
				h.streamFailed(st, body, sw, outErr)
				return outErr
			}
			if maxEvent > 0 && int64(buf.Buffered()) > maxEvent {
				cancel()
				tooLarge := badResponseError("Upstream response too large (limit " + itoa(int(maxEvent)) + " bytes)")
				h.streamFailed(st, body, sw, tooLarge)
				return tooLarge
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			upErr := h.streamReadError(ctx, err, startedAt)
			if upErr.Kind == "client_closed" {
				st.status = 200
				st.errKind = "client_closed"
				st.errMessage = "Client closed the connection before the response"
				h.finishStream(st, body, protoStream, responses, native, true)
				h.record(st, body, "")
				return upErr
			}
			h.streamFailed(st, body, sw, upErr)
			return upErr
		}
	}

	frames := h.finishStream(st, body, protoStream, responses, native, false)
	if len(frames) > 0 {
		_ = sw.write(st.restoreFrames(frames))
	}
	st.status = 200
	h.record(st, body, streamText(protoStream, native))
	return nil
}

func (h *Handler) streamReadError(ctx context.Context, err error, started time.Time) *upstreamError {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return &upstreamError{Kind: "client_closed", Status: 499, Message: "Client closed the connection"}
	}
	_ = started
	return &upstreamError{Kind: "network", Status: 502, Message: "Upstream stream failed: " + err.Error()}
}

// relayEvents converts upstream SSE events into client frames.
func (h *Handler) relayEvents(events []sse.Event, st *pstream.Stream, rs *respStream,
	native *nativeResponses, state *requestState) ([][]byte, *upstreamError) {

	var frames [][]byte
	for _, ev := range events {
		if native != nil {
			if ev.IsDone() {
				continue
			}
			native.feed(ev)
			frames = append(frames, ev.Raw)
			h.noteTTFT(state, native.outputStarted())
			continue
		}
		if st == nil {
			continue
		}
		out := st.Feed(ev)
		if rs != nil {
			for _, chunk := range out {
				frames = append(frames, rs.feedChunk(chunk)...)
			}
		} else {
			frames = append(frames, out...)
		}
		h.noteTTFT(state, st.OutputStarted())
	}
	if state != nil {
		frames = state.restoreFrames(frames)
		if h.dash != nil && h.dash.WantsSession() {
			h.dashDelta(state, sessionDeltaText(frames))
		}
	}
	return frames, nil
}

// finishStream drains the protocol state machine and returns the tail frames.
func (h *Handler) finishStream(st *requestState, body map[string]any, ps *pstream.Stream,
	rs *respStream, native *nativeResponses, aborted bool) [][]byte {

	var frames [][]byte
	switch {
	case native != nil:
		u := native.usage
		st.usage = u
		st.finishReason = native.finishReason
	case rs != nil && ps != nil:
		tail, result := ps.Finish()
		for _, chunk := range tail {
			frames = append(frames, rs.feedChunk(chunk)...)
		}
		u := fromStreamUsage(result.Usage)
		if aborted {
			frames = append(frames, rs.fail("client_aborted", "Client closed the connection", u)...)
		} else {
			frames = append(frames, rs.finish(u)...)
		}
		st.usage = u
		st.finishReason = result.FinishReason
	case ps != nil:
		tail, result := ps.Finish()
		frames = append(frames, tail...)
		st.usage = fromStreamUsage(result.Usage)
		st.finishReason = result.FinishReason
	}
	return frames
}

func (h *Handler) streamFailed(st *requestState, body map[string]any, sw *streamWriter, upErr *upstreamError) {
	apiErr := toAPIError(st.format, upErr.SameProtocol, upErr)
	st.status = apiErr.Status
	st.errKind = upErr.Kind
	st.errMessage = upErr.Message
	st.errCode = apiErr.VendorCode
	st.errUpstreamStatus = apiErr.UpstreamStatus
	st.errRequestID = apiErr.RequestID
	st.errExplain = h.explainNotes(st, apiErr.ExplainKey)
	frame := errorFrame(st.format, apiErr.Type, apiErr.Message)
	_ = sw.write([][]byte{frame})
	h.record(st, body, "")
}

func (h *Handler) noteTTFT(st *requestState, started bool) {
	if started && !st.hasTTFT {
		st.hasTTFT = true
		st.ttftMs = time.Now().UnixMilli() - st.startedAt
		if h.dash != nil && st.dashStarted {
			user := ""
			if st.key.UserID != nil {
				user = *st.key.UserID
			}
			now := time.Now().UnixMilli()
			h.dash.Session(dashboard.SessionEvent{
				Kind: dashboard.SessionFirstToken, RequestID: st.id, UserID: user,
				Model: st.model, Route: st.route, Key: st.keyLabel(), Stream: true,
				UpstreamModel: st.upstreamModel, Credential: st.credentialLabel(),
				Status: st.status, TTFTMs: st.ttftMs, ElapsedMs: now - st.startedAt,
				At: now,
			})
		}
	}
}

func fromStreamUsage(u usage.Usage) Usage {
	return Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead,
		CacheWrite: u.CacheWrite, Reasoning: u.Reasoning}
}

func streamText(ps *pstream.Stream, native *nativeResponses) string {
	if native != nil {
		return native.text.String()
	}
	if ps != nil {
		return ps.Result().Text
	}
	return ""
}

func clientStreamFormat(f Format) pstream.Format {
	if f == FormatAnthropic {
		return pstream.Anthropic
	}
	return pstream.OpenAI
}

func upstreamFormat(protocol string) pstream.Format {
	if protocol == "anthropic" {
		return pstream.Anthropic
	}
	return pstream.OpenAI
}

// gaugeActiveStreams tracks the in-flight streaming responses.
func (h *Handler) gaugeActiveStreams(inc bool) {
	if h.metrics == nil {
		return
	}
	g := h.metrics.Gauge("litegate_active_streams")
	if inc {
		g.Inc()
		return
	}
	g.Dec()
}
