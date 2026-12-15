package admit

import "encoding/json"

// TextTokens 按 lg_limiter:text_tokens/1 估算一段文本的 token 数：
// CJK 字符（假名 / 统一表意文字 / 谚文 / 兼容表意文字）每字 1 token，其余每 4 个字符 1 token（向上取整）。
func TextTokens(s string) int {
	cjk, total := 0, 0
	for _, r := range s {
		total++
		if isCJK(r) {
			cjk++
		}
	}
	return cjk + (total-cjk+3)/4
}

func isCJK(r rune) bool {
	return (r >= 0x3040 && r <= 0x9FFF) ||
		(r >= 0xAC00 && r <= 0xD7AF) ||
		(r >= 0xF900 && r <= 0xFAFF)
}

// EstimateTokens 对多段文本求和，便于调用方自行抽取文本。
func EstimateTokens(texts ...string) int {
	total := 0
	for _, t := range texts {
		total += TextTokens(t)
	}
	return total
}

// EstimateRequestTokens 按 lg_limiter:estimate_tokens/1 的字段集合估算请求输入 token：
// system / messages / input / prompt 中的文本，以及 state / questions 的序列化文本。
//
// 与 Erlang 的说明：Erlang 对 state / questions 重新做一次 JSON 编码，
// 这里对原始片段做 json.Marshal（字段序与空白可能与 Erlang 的 json 库略有差异），
// 仅影响估算的个位数 token，不影响限流判定的一致性；无法解析时返回 0。
func EstimateRequestTokens(body []byte) int {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return 0
	}
	total := 0
	for _, k := range [...]string{"system", "messages", "input", "prompt"} {
		if raw, ok := fields[k]; ok {
			total += textFieldTokens(raw)
		}
	}
	for _, k := range [...]string{"state", "questions"} {
		if raw, ok := fields[k]; ok {
			total += jsonTextTokens(raw)
		}
	}
	return total
}

func textFieldTokens(raw json.RawMessage) int {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0
	}
	return textsTokens(v)
}

func textsTokens(v any) int {
	switch t := v.(type) {
	case string:
		return TextTokens(t)
	case []any:
		total := 0
		for _, item := range t {
			total += textsTokens(item)
		}
		return total
	case map[string]any:
		if c, ok := t["content"]; ok {
			return textsTokens(c)
		}
		if s, ok := t["text"].(string); ok {
			return TextTokens(s)
		}
	}
	return 0
}

func jsonTextTokens(raw json.RawMessage) int {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0
	}
	if s, ok := v.(string); ok {
		return TextTokens(s)
	}
	buf, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return TextTokens(string(buf))
}
