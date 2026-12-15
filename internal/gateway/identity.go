package gateway

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/husanpao/llmgate/internal/store"
)

// Principal replaces the gateway key for a console request. The playground
// endpoints authenticate the console admin and run the full routing chain with
// the built-in `playground` key (lg_web_llm:handle/4, ?LG_PLAYGROUND_KEY).
type Principal struct {
	Key    store.APIKey
	Source string
}

type principalKey struct{}

// WithPrincipal marks a request as console-originated so authenticate returns
// the synthetic key instead of looking at the gateway headers.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func principalOf(r *http.Request) (Principal, bool) {
	p, ok := r.Context().Value(principalKey{}).(Principal)
	return p, ok
}

// playgroundHeaders mirrors lg_web_llm:playground_headers/3: the console sees
// which target answered and how many attempts it took.
func (h *Handler) playgroundHeaders(w http.ResponseWriter, st *requestState) {
	if st == nil || st.source != "playground" {
		return
	}
	tries := len(st.attempts)
	if st.attemptsN > tries {
		tries = st.attemptsN
	}
	w.Header().Set("x-litegate-attempts", strconv.Itoa(tries))
	if st.credential == "" {
		return
	}
	name := st.lastCredName
	if name == "" {
		name = st.credential
	}
	w.Header().Set("x-litegate-target", url.QueryEscape(name+" / "+st.upstreamModel))
}

// WriteError renders an OpenAI error envelope for the console playground
// handlers, which authenticate outside the gateway.
func WriteError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(renderError(FormatOpenAI, &APIError{Status: status, Type: typ, Message: msg}))
}
