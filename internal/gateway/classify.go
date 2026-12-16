package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/classifier"
	"github.com/husanpao/llmgate/internal/routing"
)

// judgeRoute runs one intent-judge call against a route, bypassing the client
// key's route whitelist and admission limits like lg_router:judge/5. The
// classifier route may use a different protocol; chat replies are normalised to
// OpenAI shape before the text is extracted.
func (h *Handler) judgeRoute(ctx context.Context, kind, name string, body map[string]any, timeout time.Duration) (string, error) {
	if h.routes == nil {
		return "", errors.New("classifier route not found")
	}
	r, ok := h.routes.Route(name)
	if !ok || !r.Enabled {
		return "", errors.New("classifier route not found")
	}
	candidates, err := h.routes.Plan(routing.Resolution{Route: r}, int(h.cfg.Int("route_max_attempts")), "")
	if err != nil {
		return "", err
	}
	var lastErr error
	for _, cand := range candidates {
		if kind == classifier.RouteSystemOne && cand.Credential.Protocol != "openai" {
			continue
		}
		reply, err := h.judgeCandidate(ctx, kind, cand, body, timeout)
		if err == nil {
			return reply, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("classifier route not found")
	}
	return "", lastErr
}

func (h *Handler) judgeCandidate(ctx context.Context, kind string, cand routing.Candidate,
	body map[string]any, timeout time.Duration) (string, error) {

	reqBody := cloneBody(body)
	reqBody["model"] = cand.UpstreamModel
	if kind == classifier.RouteSystemOne {
		return h.systemOneCall(ctx, cand, reqBody, timeout)
	}
	req, apiErr := h.prepare(FormatOpenAI, reqBody, cand, false, anthropicClientHeaders{})
	if apiErr != nil {
		return "", errors.New(apiErr.Message)
	}
	status, respBody, upErr := h.doJSON(ctx, req, timeout)
	if upErr != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", errors.New("timeout")
		}
		return "", errors.New(upErr.Message)
	}
	if status < 200 || status >= 300 {
		return "", errors.New(classifyHTTP(status, respBody).Message)
	}
	out, shape, apiErr := convertResponse(FormatOpenAI, cand, reqBody, respBody, time.Now().Unix())
	if apiErr != nil {
		return "", errors.New(apiErr.Message)
	}
	return responseText(shape, out), nil
}

// systemOneCall posts a System One decision request to one candidate
// (lg_router:classify_run/4 with kind systemone).
func (h *Handler) systemOneCall(ctx context.Context, cand routing.Candidate,
	body map[string]any, timeout time.Duration) (string, error) {

	apiKey, err := h.credentialKey(cand.Credential)
	if err != nil {
		return "", errors.New("Credential key is not readable")
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return "", errors.New("Request encoding failed")
	}
	req := &upstreamRequest{
		URL:     systemOneURL(cand.Credential.BaseURL),
		Headers: authHeaders(cand.Credential, apiKey, FormatOpenAI, anthropicClientHeaders{}),
		Body:    payload,
	}
	status, respBody, upErr := h.doJSON(ctx, req, timeout)
	if upErr != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", errors.New("timeout")
		}
		return "", errors.New(upErr.Message)
	}
	if status < 200 || status >= 300 {
		return "", errors.New(classifyHTTP(status, respBody).Message)
	}
	return string(respBody), nil
}

func systemOneURL(base string) string {
	base = strings.TrimSuffix(base, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/systemone"
	}
	return base + "/v1/systemone"
}

// intentLog renders the classifier result for the request log (the reference's
// intent field).
func intentLog(result classifier.Result) map[string]any {
	out := map[string]any{"answer": result.Answer, "ms": result.MS}
	if result.Reply != "" {
		out["reply"] = result.Reply
	}
	if result.Error != "" {
		out["error"] = result.Error
	}
	if result.Cached {
		out["cached"] = true
	}
	if result.Shared {
		out["shared"] = true
	}
	if result.Classifier != "" {
		out["classifier"] = result.Classifier
	}
	if result.LocalError != "" {
		out["local_error"] = result.LocalError
	}
	if result.LocalBy != "" {
		out["local_by"] = result.LocalBy
	}
	return out
}
