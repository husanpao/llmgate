package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/redact"
	"github.com/husanpao/llmgate/internal/store/cache"
)

// cache_kind values of lg_router: only chat and embeddings are cacheable; other
// operations (images, speech, ...) never consult the response cache.
const (
	cacheKindChat       = "chat"
	cacheKindEmbeddings = "embeddings"
)

// cacheTTLSeconds reads the route's cache_ttl_s option (seconds, <= 0 disables).
func cacheTTLSeconds(options map[string]any) int64 {
	if options == nil {
		return 0
	}
	n, ok := asInt(options["cache_ttl_s"])
	if !ok || n <= 0 {
		return 0
	}
	return int64(n)
}

// noCacheRequest reports a client cache-control opt-out (lg_web_llm:no_cache/1).
func noCacheRequest(r *http.Request) bool {
	v := strings.ToLower(r.Header.Get("cache-control"))
	return strings.Contains(v, "no-cache") || strings.Contains(v, "no-store")
}

// cacheKey is sha256 of the deterministic encoding of {route, kind, client,
// canonical request}; stream/stream_options/user/metadata/store are dropped so
// they do not split the cache (lg_router:cache_key/4).
func cacheKey(route, kind, client string, body map[string]any) string {
	canon := make(map[string]any, len(body))
	for k, v := range body {
		switch k {
		case "stream", "stream_options", "user", "metadata", "store":
			continue
		}
		canon[k] = v
	}
	raw, err := json.Marshal([]any{route, kind, client, canon})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// cacheableFinish reports whether a successful response may be cached: every
// normal finish reason, including null (empty in Go). Errors never reach this
// path (lg_router:cacheable/1).
func cacheableFinish(reason string) bool {
	switch reason {
	case "", "stop", "length", "end_turn", "max_tokens", "stop_sequence", "tool_calls", "tool_use":
		return true
	}
	return false
}

// cacheMetric counts one lookup by result (hit | miss).
func (h *Handler) cacheMetric(route, result string) {
	if h.metrics == nil {
		return
	}
	h.metrics.Counter("litegate_cache_requests_total",
		metrics.Label{Key: "route", Value: route},
		metrics.Label{Key: "result", Value: result}).Inc()
}

// serveCacheHit answers a request from the cache without calling the upstream:
// usage and cost are zero, saved_usd is what the original request cost and the
// credential/upstream model come back from the entry (lg_router:hit_outcome/2).
func (h *Handler) serveCacheHit(w http.ResponseWriter, st *requestState, body map[string]any, entry cache.Entry) {
	st.cacheHit = true
	st.savedUSD = entry.Cost
	st.credential = entry.Credential
	st.upstreamModel = entry.UpstreamModel
	st.finishReason = entry.FinishReason
	st.usage = Usage{}
	// The reference replays a cached body through the normal 200 reply path.
	st.status = http.StatusOK
	w.Header().Set("x-litegate-cache", "hit")
	h.playgroundHeaders(w, st)
	h.writeBody(w, redact.RestoreJSON(entry.Body, st.redactReverse), http.StatusOK)
	h.record(st, body, entry.Text)
}
