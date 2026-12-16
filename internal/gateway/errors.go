package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/husanpao/llmgate/internal/routing"
)

// Format is the client protocol of one request.
type Format uint8

const (
	// FormatOpenAI is /v1/chat/completions.
	FormatOpenAI Format = iota
	// FormatAnthropic is /v1/messages.
	FormatAnthropic
	// FormatResponses is /v1/responses.
	FormatResponses
)

func (f Format) String() string {
	switch f {
	case FormatAnthropic:
		return "anthropic"
	case FormatResponses:
		return "responses"
	default:
		return "openai"
	}
}

// APIError is a rendered client error: status, protocol error type, message and
// the optional raw upstream body for same-protocol pass-through.
type APIError struct {
	Status     int
	Type       string
	Message    string
	Code       any
	Param      any
	RetryAfter int
	Raw        []byte
	// VendorCode, UpstreamStatus, RequestID and ExplainKey feed the request log
	// (error.code / upstream_status / request_id / explain); they are not part
	// of the rendered envelope except where Code already is.
	VendorCode     any
	UpstreamStatus int
	RequestID      string
	ExplainKey     string
}

func (e *APIError) Error() string { return e.Message }

func authError(kind string) *APIError {
	msg := "Invalid API key"
	switch kind {
	case "missing":
		msg = "Missing API key"
	case "disabled":
		msg = "API key is disabled"
	case "expired":
		msg = "API key has expired"
	}
	return &APIError{Status: http.StatusUnauthorized, Type: "authentication_error", Message: msg}
}

// routeAPIError maps a resolution failure to the client envelope.
func routeAPIError(err error, model string) *APIError {
	switch err {
	case routing.ErrRouteForbidden:
		return &APIError{Status: http.StatusForbidden, Type: "permission_error",
			Message: "This API key cannot access model `" + model + "`"}
	default:
		return &APIError{Status: http.StatusNotFound, Type: "not_found_error",
			Message: "The model `" + model + "` does not exist"}
	}
}

func noTargetError() *APIError {
	return &APIError{Status: http.StatusServiceUnavailable, Type: "api_error",
		Message: "No available upstream for this model"}
}

func unsupportedError(what string) *APIError {
	return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error",
		Message: "Unsupported by target protocol: " + what}
}

// renderError encodes the error body for the client protocol. Object keys are
// sorted and OpenAI/Responses carry code/param (both null when unknown), while
// Anthropic has no code field (lg_llm_error:render/5).
func renderError(f Format, e *APIError) []byte {
	if e.Raw != nil {
		return e.Raw
	}
	body, err := encodeJSON(errorMap(f, e.Type, e.Message, e.Code, e.Param))
	if err != nil {
		return []byte(`{"error":{"message":"Internal server error","type":"api_error"}}`)
	}
	return body
}

func errorMap(f Format, typ, msg string, code, param any) map[string]any {
	if f == FormatAnthropic {
		return map[string]any{
			"type":  "error",
			"error": map[string]any{"type": typ, "message": msg},
		}
	}
	return map[string]any{
		"error": map[string]any{"message": msg, "type": typ, "code": code, "param": param},
	}
}

// errorFrame builds the SSE frame that ends an already-started stream.
func errorFrame(f Format, typ, msg string) []byte {
	switch f {
	case FormatAnthropic:
		body, _ := encodeJSON(errorMap(FormatAnthropic, typ, msg, nil, nil))
		return sseEncodeEvent("error", body)
	case FormatResponses:
		body, _ := encodeJSON(map[string]any{
			"type": "error", "code": "upstream_error", "message": msg,
		})
		return sseEncodeEvent("error", body)
	default:
		return sseEncode(renderError(FormatOpenAI, &APIError{Type: typ, Message: msg}))
	}
}

func (e *upstreamError) Error() string { return e.Message }

// upstreamError is the classified outcome of one upstream attempt
// (lg_llm_error:error()).
type upstreamError struct {
	Kind           string // rate_limit | credit | quota | unserved | server | auth | client | timeout | network | internal
	Status         int
	Message        string
	Retryable      bool
	RetryAfterMs   int64
	UpstreamStatus int
	Body           []byte
	// VendorCode and Param are lifted from the upstream error body so the
	// rendered envelope keeps them (lg_llm_error:render).
	VendorCode any
	Param      any
	RequestID  string
	// ExplainKey is the log explain note this failure maps to, if any
	// (lg_llm_explain:notes/2).
	ExplainKey string
	// SameProtocol marks a failure of a credential speaking the client protocol:
	// 4xx bodies are then forwarded verbatim.
	SameProtocol bool
}

var creditWords = []string{
	"insufficient_quota", "insufficient_balance", "insufficient balance",
	"credit balance is too low", "余额", "欠费", "充值", "billing", "payment",
	"arrear", "overdue", `"status_code":1008`, `"code":"1113"`,
}

var quotaWords = []string{
	"usage limit", "usage_limit", "quota", "limit will reset", "out of budget",
	"budget exceeded", "budget exhausted", "exceeded your plan", "plan limit",
	"daily limit", "weekly limit", "monthly limit", "限额已用完", "已用完", "上限",
	"额度", "用量", "套餐", "配额", `"code":"1308"`, `"code":"1310"`,
	`"code":1308`, `"code":1310`, `"status_code":2056`, `"code":2056`,
}

var quotaCodes = []string{"usage_limit_reached", "resource_exhausted", "limit reached|"}

var unservedWords = []string{
	"model not found", "unknown model", "invalid model", "does not exist",
	"not available", "not entitled", "not enabled", "模型不存在", "模型不可用",
	"不支持的模型", "无权限访问该模型", "当前套餐不含",
}

func hasAny(text string, words []string) bool {
	for _, w := range words {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// normalize lowercases the body and removes whitespace around JSON colons so
// code-based matching works on both pretty and compact payloads.
func normalize(body []byte) string {
	s := strings.ToLower(string(body))
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '"' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('"')
		j := i + 1
		for j < len(s) && isSpace(s[j]) {
			j++
		}
		if j < len(s) && s[j] == ':' {
			b.WriteByte(':')
			j++
			for j < len(s) && isSpace(s[j]) {
				j++
			}
			i = j - 1
		}
	}
	return b.String()
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// classifyHTTP mirrors lg_llm_error:classify({http_error, ...}).
func classifyHTTP(status int, body []byte) *upstreamError {
	text := normalize(body)
	kind := ""
	switch {
	case status == 402:
		kind = "credit"
	case status >= 500:
		if hasAny(text, quotaCodes) {
			kind = "quota"
		} else {
			kind = "server"
		}
	case status == 401 || status == 403:
		switch {
		case hasAny(text, creditWords):
			kind = "credit"
		case hasAny(text, quotaWords):
			kind = "quota"
		case hasAny(text, unservedWords):
			kind = "unserved"
		default:
			kind = "auth"
		}
	case status >= 400:
		switch {
		case hasAny(text, creditWords):
			kind = "credit"
		case hasAny(text, quotaWords) || hasAny(text, quotaCodes):
			kind = "quota"
		case hasAny(text, unservedWords) && (status == 400 || status == 404 || status == 422):
			kind = "unserved"
		case status == 429:
			kind = "rate_limit"
		default:
			kind = "client"
		}
	default:
		kind = "client"
	}
	retryable := kind == "rate_limit" || kind == "credit" || kind == "quota" ||
		kind == "unserved" || kind == "server"
	code, param := upstreamExtras(body)
	return &upstreamError{
		Kind:           kind,
		Status:         status,
		Message:        upstreamMessage(body, status),
		Retryable:      retryable,
		UpstreamStatus: status,
		Body:           body,
		VendorCode:     code,
		Param:          param,
	}
}

// upstreamExtras lifts error.code and error.param from an upstream body.
func upstreamExtras(body []byte) (any, any) {
	var obj map[string]any
	if len(body) == 0 || json.Unmarshal(body, &obj) != nil {
		return nil, nil
	}
	e, ok := obj["error"].(map[string]any)
	if !ok {
		return nil, nil
	}
	code := e["code"]
	if n, ok := code.(float64); ok && n == float64(int64(n)) {
		code = int64(n)
	}
	return code, e["param"]
}

// upstreamMessage extracts the human readable error from an upstream body.
func upstreamMessage(body []byte, status int) string {
	var obj map[string]any
	if len(body) > 0 && json.Unmarshal(body, &obj) == nil {
		if e, ok := obj["error"].(map[string]any); ok {
			if m, ok := e["message"].(string); ok {
				return m
			}
		}
		if m, ok := obj["error"].(string); ok {
			return m
		}
		if m, ok := obj["message"].(string); ok {
			return m
		}
	}
	if len(body) == 0 {
		return "Upstream returned HTTP " + itoa(status)
	}
	return snippet(body)
}

func snippet(body []byte) string {
	if len(body) <= 200 {
		return sanitize(body)
	}
	cut := 200
	for cut > 0 && !utf8.RuneStart(body[cut]) {
		cut--
	}
	return sanitize(body[:cut]) + "..."
}

func sanitize(body []byte) string {
	if utf8.Valid(body) {
		return string(body)
	}
	return strings.ToValidUTF8(string(body), "?")
}

func netError(err error) *upstreamError {
	return &upstreamError{Kind: "network", Status: http.StatusBadGateway,
		Message: "Upstream connection failed: " + err.Error(), Retryable: true}
}

func timeoutError(msg string) *upstreamError {
	return &upstreamError{Kind: "timeout", Status: http.StatusGatewayTimeout,
		Message: msg, Retryable: true}
}

func badResponseError(msg string) *upstreamError {
	return &upstreamError{Kind: "server", Status: http.StatusBadGateway, Message: msg}
}

// clientType maps an error kind to the protocol error type
// (lg_llm_error:type_of/2 via lg_llm_explain:client_type).
func clientType(f Format, e *upstreamError) string {
	switch e.Kind {
	case "rate_limit":
		return "rate_limit_error"
	case "credit", "quota":
		if f == FormatOpenAI {
			return "insufficient_quota"
		}
		return "rate_limit_error"
	case "unserved":
		if f == FormatOpenAI {
			return "model_not_found"
		}
		return "not_found_error"
	case "auth":
		if e.UpstreamStatus == 403 {
			return "permission_error"
		}
		return "authentication_error"
	case "client":
		if e.UpstreamStatus == 404 {
			return "not_found_error"
		}
		return "invalid_request_error"
	case "timeout":
		if f == FormatOpenAI {
			return "timeout"
		}
		return "api_error"
	case "server":
		if f == FormatAnthropic && e.UpstreamStatus == 529 {
			return "overloaded_error"
		}
		return "api_error"
	default:
		return "api_error"
	}
}

// toAPIError renders one upstream failure for the client. The upstream message
// is explained; a same-protocol 4xx body of a request-level kind is forwarded
// with only its message replaced, so the vendor code and param survive
// (lg_llm_error:to_client/4 + keep/4). Other failures are rebuilt in the client
// protocol shape, where only OpenAI carries code/param.
func toAPIError(f Format, sameProtocol bool, e *upstreamError) *APIError {
	msg := explainMessage(e)
	if sameProtocol && e.UpstreamStatus >= 400 && e.UpstreamStatus < 500 &&
		len(e.Body) > 0 && keepsBody(e.Kind) {
		if raw, ok := keepBody(e.Body, msg); ok {
			return &APIError{Status: e.Status, Type: clientType(f, e), Message: msg, Raw: raw,
				VendorCode: e.VendorCode, UpstreamStatus: e.UpstreamStatus,
				RequestID: e.RequestID, ExplainKey: e.ExplainKey}
		}
	}
	api := &APIError{
		Status:  e.Status,
		Type:    clientType(f, e),
		Message: msg,
	}
	if f == FormatOpenAI {
		api.Code = e.VendorCode
		api.Param = e.Param
	}
	api.VendorCode = e.VendorCode
	api.UpstreamStatus = e.UpstreamStatus
	api.RequestID = e.RequestID
	api.ExplainKey = e.ExplainKey
	if e.RetryAfterMs > 0 {
		api.RetryAfter = int((e.RetryAfterMs + 999) / 1000)
	}
	return api
}

// keepsBody lists the kinds whose same-protocol 4xx body is forwarded
// (lg_llm_error:to_client/4 explained/4).
func keepsBody(kind string) bool {
	switch kind {
	case "client", "rate_limit", "credit", "quota", "unserved":
		return true
	}
	return false
}

// keepBody replaces error.message in an upstream error body of the client
// protocol shape, leaving every other field untouched (lg_llm_error:keep/4).
func keepBody(body []byte, msg string) ([]byte, bool) {
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil {
		return nil, false
	}
	obj, ok := doc["error"].(map[string]any)
	if !ok {
		return nil, false
	}
	if _, ok := obj["message"].(string); !ok {
		return nil, false
	}
	obj["message"] = msg
	out, err := encodeJSON(doc)
	if err != nil {
		return nil, false
	}
	return out, true
}

// explainMessage renders lg_llm_explain:message/2's first line: the upstream
// text plus the HTTP status, vendor code and request id that are not already
// part of it.
func explainMessage(e *upstreamError) string {
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = "Upstream returned HTTP " + itoa(e.Status)
	}
	if e.UpstreamStatus == 0 || strings.HasPrefix(msg, "upstream: ") {
		return msg
	}
	named := []string{}
	if !strings.Contains(msg, "HTTP "+itoa(e.UpstreamStatus)) {
		named = append(named, "HTTP "+itoa(e.UpstreamStatus))
	}
	if code := codeText(e.VendorCode); code != "" && !strings.Contains(msg, "code "+code) {
		named = append(named, "code "+code)
	}
	if e.RequestID != "" && !strings.Contains(msg, "request id "+e.RequestID) {
		named = append(named, "request id "+e.RequestID)
	}
	line := msg
	if len(named) > 0 {
		line += " (" + strings.Join(named, ", ") + ")"
	}
	return "upstream: " + line
}

func codeText(code any) string {
	switch v := code.(type) {
	case nil:
		return ""
	case string:
		return v
	case int64:
		return itoa64(v)
	case float64:
		if v == float64(int64(v)) {
			return itoa64(int64(v))
		}
		return ""
	default:
		return ""
	}
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// sseEncode and sseEncodeEvent wrap the protocol package so errors.go has no
// import cycle with the stream writer.
func sseEncode(data []byte) []byte { return append(append([]byte("data: "), data...), '\n', '\n') }

func sseEncodeEvent(name string, data []byte) []byte {
	out := make([]byte, 0, len(name)+len(data)+14)
	out = append(out, "event: "...)
	out = append(out, name...)
	out = append(out, '\n', 'd', 'a', 't', 'a', ':', ' ')
	out = append(out, data...)
	return append(out, '\n', '\n')
}
