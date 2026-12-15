package convert

import (
	"github.com/husanpao/llmgate/internal/protocol/anthropic"
	"github.com/husanpao/llmgate/internal/protocol/internal/jsonx"
	"github.com/husanpao/llmgate/internal/protocol/openai"
)

// This file exposes the wire helpers the HTTP gateway needs: the DTOs carry
// their own JSON codecs, but the jsonx writer is package-internal, so the
// gateway cannot drive it directly.

// DecodeOpenAIRequest parses a Chat Completions request body.
func DecodeOpenAIRequest(body []byte) (*openai.ChatRequest, error) {
	r := &openai.ChatRequest{}
	if err := r.UnmarshalJSON(body); err != nil {
		return nil, err
	}
	return r, nil
}

// EncodeOpenAIRequest renders a Chat Completions request body.
func EncodeOpenAIRequest(r *openai.ChatRequest) []byte {
	return jsonx.Encode(r.EncodeTo)
}

// DecodeAnthropicRequest parses a Messages request body.
func DecodeAnthropicRequest(body []byte) (*anthropic.MessagesRequest, error) {
	r := &anthropic.MessagesRequest{}
	if err := r.UnmarshalJSON(body); err != nil {
		return nil, err
	}
	return r, nil
}

// EncodeAnthropicRequest renders a Messages request body.
func EncodeAnthropicRequest(r *anthropic.MessagesRequest) []byte {
	return jsonx.Encode(r.EncodeTo)
}

// DecodeOpenAIResponse parses a Chat Completions response body.
func DecodeOpenAIResponse(body []byte) (*openai.Response, error) {
	r := &openai.Response{}
	if err := r.UnmarshalJSON(body); err != nil {
		return nil, err
	}
	return r, nil
}

// EncodeOpenAIResponse renders a Chat Completions response body.
func EncodeOpenAIResponse(r *openai.Response) []byte {
	return jsonx.Encode(r.EncodeTo)
}

// DecodeAnthropicResponse parses a Messages response body.
func DecodeAnthropicResponse(body []byte) (*anthropic.MessageResponse, error) {
	r := &anthropic.MessageResponse{}
	if err := r.UnmarshalJSON(body); err != nil {
		return nil, err
	}
	return r, nil
}

// EncodeAnthropicResponse renders a Messages response body.
func EncodeAnthropicResponse(r *anthropic.MessageResponse) []byte {
	return jsonx.Encode(r.EncodeTo)
}
