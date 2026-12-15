package gateway

import (
	"errors"
	"strings"

	"github.com/husanpao/llmgate/internal/protocol/convert"
	"github.com/husanpao/llmgate/internal/routing"
	"github.com/husanpao/llmgate/internal/store"
)

const anthropicVersion = "2023-06-01"

// upstreamRequest is one prepared call: URL, headers and body.
type upstreamRequest struct {
	URL     string
	Headers [][2]string
	Body    []byte
	// SameProtocol is true when the client and the credential speak the same
	// protocol: request bodies are re-encoded but responses are passed through.
	SameProtocol bool
	// NativeResponses marks an OpenAI credential that serves /responses itself.
	NativeResponses bool
}

func trimSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}

func endpoint(protocol, base string) string {
	base = trimSlash(base)
	if protocol == "anthropic" {
		if strings.HasSuffix(base, "/v1") {
			return base + "/messages"
		}
		return base + "/v1/messages"
	}
	return base + "/chat/completions"
}

func responsesURL(cred store.Credential) string {
	base := cred.BaseURL
	if v, ok := cred.Options["responses_base_url"].(string); ok && v != "" {
		base = v
	}
	return trimSlash(base) + "/responses"
}

func isNativeResponses(cred store.Credential) bool {
	v, _ := cred.Options["responses_api"].(bool)
	return cred.Protocol == "openai" && v
}

// prepare builds the upstream call for one candidate. It returns a client error
// when the request cannot be expressed in the target protocol.
func (h *Handler) prepare(f Format, body map[string]any, cand routing.Candidate, stream bool, client anthropicClientHeaders) (*upstreamRequest, *APIError) {
	cred := cand.Credential
	apiKey, err := h.credentialKey(cred)
	if err != nil {
		return nil, &APIError{Status: 500, Type: "api_error", Message: "Credential key is not readable"}
	}

	// Responses API: native passthrough when the credential serves /responses,
	// otherwise project onto Chat Completions first.
	effective := f
	bodyMap := body
	req := &upstreamRequest{}
	if f == FormatResponses {
		if isNativeResponses(cred) {
			req.NativeResponses = true
			req.SameProtocol = true
			bodyMap = cloneBody(body)
			bodyMap["model"] = cand.UpstreamModel
			if stream {
				bodyMap["stream"] = true
			}
			mergeExtraBody(cred, bodyMap)
			req.URL = responsesURL(cred)
			req.Headers = authHeaders(cred, apiKey, f, client)
			req.Body = mustEncode(bodyMap)
			return req, nil
		}
		chat, apiErr := responsesToChat(body, stream)
		if apiErr != nil {
			return nil, apiErr
		}
		bodyMap = chat
		effective = FormatOpenAI
	}

	sameQuick := (effective == FormatOpenAI && cred.Protocol == "openai") ||
		(effective == FormatAnthropic && cred.Protocol == "anthropic")
	if sameQuick {
		bodyMap = cloneBody(bodyMap)
		bodyMap["model"] = cand.UpstreamModel
		if cred.Protocol == "openai" {
			bodyMap = ensureOpenAIUsage(bodyMap, stream)
			if stream {
				bodyMap["stream"] = true
			}
		} else if n, ok := asInt(bodyMap["max_tokens"]); !ok || n <= 0 {
			// Anthropic requires max_tokens; the reference fills in the catalog
			// output limit (or 4096) when the client omits it.
			bodyMap["max_tokens"] = h.defaultMaxTokens(cand)
		}
		mergeExtraBody(cred, bodyMap)
		req.SameProtocol = true
		req.URL = endpoint(cred.Protocol, cred.BaseURL)
		req.Headers = authHeaders(cred, apiKey, f, client)
		req.Body = mustEncode(bodyMap)
		return req, nil
	}

	// Cross protocol: convert the request with the protocol layer.
	var converted []byte
	if effective == FormatOpenAI {
		chatReq, err := convert.DecodeOpenAIRequest(mustEncode(bodyMap))
		if err != nil {
			return nil, &APIError{Status: 400, Type: "invalid_request_error", Message: "Invalid request body"}
		}
		chatReq.Model = cand.UpstreamModel
		anthReq, err := convert.OpenAIToAnthropic(chatReq, convert.Options{})
		if err != nil {
			return nil, unsupportedError(err.Error())
		}
		anthReq.Model = cand.UpstreamModel
		anthReq.Stream = stream
		converted = convert.EncodeAnthropicRequest(anthReq)
	} else {
		anthReq, err := convert.DecodeAnthropicRequest(mustEncode(bodyMap))
		if err != nil {
			return nil, &APIError{Status: 400, Type: "invalid_request_error", Message: "Invalid request body"}
		}
		anthReq.Model = cand.UpstreamModel
		chatReq, err := convert.AnthropicToOpenAI(anthReq, convert.Options{})
		if err != nil {
			return nil, unsupportedError(err.Error())
		}
		chatReq.Model = cand.UpstreamModel
		chatReq.Stream = stream
		converted = convert.EncodeOpenAIRequest(chatReq)
	}
	upstreamMap, ok := decodeObject(converted)
	if !ok {
		return nil, &APIError{Status: 500, Type: "api_error", Message: "Request conversion failed"}
	}
	if cred.Protocol == "openai" {
		upstreamMap = ensureOpenAIUsage(upstreamMap, stream)
	}
	mergeExtraBody(cred, upstreamMap)
	req.URL = endpoint(cred.Protocol, cred.BaseURL)
	req.Headers = authHeaders(cred, apiKey, f, client)
	req.Body = mustEncode(upstreamMap)
	return req, nil
}

// anthropicClientHeaders carries the Anthropic SDK headers a client sent, which
// must reach Anthropic-compatible upstreams unchanged.
type anthropicClientHeaders struct {
	Version string
	Beta    string
}

func (h *Handler) credentialKey(cred store.Credential) (string, error) {
	if cred.APIKeyEnc == nil || *cred.APIKeyEnc == "" {
		return "", nil
	}
	if h.keyring == nil {
		return "", errors.New("no keyring configured")
	}
	return h.keyring.Decrypt(*cred.APIKeyEnc)
}

func authHeaders(cred store.Credential, apiKey string, client Format, clientHeaders anthropicClientHeaders) [][2]string {
	headers := [][2]string{
		{"content-type", "application/json"},
		{"accept", "application/json, text/event-stream"},
	}
	if apiKey != "" {
		if cred.Protocol == "anthropic" {
			headers = append(headers, [2]string{"x-api-key", apiKey})
		} else {
			headers = append(headers, [2]string{"authorization", "Bearer " + apiKey})
		}
	}
	if cred.Protocol == "anthropic" {
		version := ""
		beta := ""
		if client == FormatAnthropic {
			version = clientHeaders.Version
			beta = clientHeaders.Beta
		}
		if version == "" {
			version = anthropicVersion
		}
		headers = append(headers, [2]string{"anthropic-version", version})
		if beta != "" {
			headers = append(headers, [2]string{"anthropic-beta", beta})
		}
	}
	headers = append(headers, cred.Headers...)
	return headers
}

// ensureOpenAIUsage injects stream_options.include_usage so billing sees the
// usage chunk; the stream layer drops it again when the client did not ask.
func ensureOpenAIUsage(body map[string]any, stream bool) map[string]any {
	if !stream {
		delete(body, "stream_options")
		return body
	}
	opts, _ := body["stream_options"].(map[string]any)
	next := map[string]any{}
	for k, v := range opts {
		next[k] = v
	}
	next["include_usage"] = true
	body["stream_options"] = next
	return body
}

func mergeExtraBody(cred store.Credential, body map[string]any) {
	extra, ok := cred.Options["extra_body"].(map[string]any)
	if !ok {
		return
	}
	for k, v := range extra {
		switch k {
		case "model", "messages", "input", "stream", "stream_options":
			continue
		}
		body[k] = v
	}
}

func cloneBody(body map[string]any) map[string]any {
	out := make(map[string]any, len(body))
	for k, v := range body {
		out[k] = v
	}
	return out
}
