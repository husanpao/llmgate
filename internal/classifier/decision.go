package classifier

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Decision request and reply handling for the System One protocol
// (lg_decision): the local Laya service and the decision_route engine both use
// it, with the noul or choice question style.

const (
	styleChoice = "choice"
	styleNoul   = "noul"

	otherCriteria = "以上都不是"
	noulPrefix    = "这条消息是否属于："
	choicePrompt  = "这条消息属于哪一类？"
)

func decisionStyle(value string) string {
	if value == styleNoul {
		return styleNoul
	}
	return styleChoice
}

// decisionRequest builds {state, questions} (lg_decision:request/3).
func decisionRequest(style string, intents []string, text string, maxRunes int) map[string]any {
	return map[string]any{
		"state":     map[string]any{"message": clipRunes(text, maxRunes)},
		"questions": decisionQuestions(style, intents),
	}
}

func decisionQuestions(style string, intents []string) map[string]any {
	out := map[string]any{}
	if style == styleNoul {
		for i, intent := range intents {
			out["i"+strconv.Itoa(i+1)] = map[string]any{
				"type":         "noul",
				"instructions": noulPrefix + intent,
			}
		}
		return out
	}
	criteria := map[string]any{"other": otherCriteria}
	for i, intent := range intents {
		criteria["i"+strconv.Itoa(i+1)] = intent
	}
	out["intent"] = map[string]any{
		"type":         "choice",
		"instructions": choicePrompt,
		"criteria":     criteria,
	}
	return out
}

// decisionAnswer is the parsed decision model reply.
type decisionAnswer struct {
	answer int
	reply  string
}

// parseDecision parses a System One reply (lg_decision:parse/4).
func parseDecision(style string, intents []string, body []byte, minProb float64) (decisionAnswer, error) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return decisionAnswer{}, fmt.Errorf("invalid JSON from decision model")
	}
	if e, ok := doc["error"].(map[string]any); ok {
		if msg, ok := e["message"].(string); ok {
			return decisionAnswer{}, fmt.Errorf("%s", msg)
		}
	}
	if msg, ok := doc["message"].(string); ok {
		return decisionAnswer{}, fmt.Errorf("%s", msg)
	}
	answers, _ := doc["answers"].(map[string]any)
	if answers == nil {
		return decisionAnswer{}, fmt.Errorf("unexpected decision reply")
	}
	if style == styleNoul {
		return parseNoul(intents, answers, minProb)
	}
	return parseChoice(intents, answers, minProb)
}

func parseNoul(intents []string, answers map[string]any, minProb float64) (decisionAnswer, error) {
	probs := make([]float64, len(intents))
	for i := range intents {
		item, _ := answers["i"+strconv.Itoa(i+1)].(map[string]any)
		p, ok := number(item["noul"])
		if !ok {
			return decisionAnswer{}, fmt.Errorf("unexpected decision reply")
		}
		probs[i] = p
	}
	best, idx := probs[0], 1
	for i := 1; i < len(probs); i++ {
		// lists:max/1 picks the higher index on ties.
		if probs[i] >= best {
			best, idx = probs[i], i+1
		}
	}
	answer := 0
	if best >= minProb {
		answer = idx
	}
	parts := make([]string, len(probs))
	for i, p := range probs {
		parts[i] = probText(p)
	}
	return decisionAnswer{
		answer: answer,
		reply:  fmt.Sprintf("i%d %s（%s）", idx, probText(best), strings.Join(parts, " / ")),
	}, nil
}

func parseChoice(intents []string, answers map[string]any, minProb float64) (decisionAnswer, error) {
	picked, _ := answers["intent"].(map[string]any)
	choice, _ := picked["choice"].(string)
	probs, _ := picked["probabilities"].(map[string]any)
	raw, hasProb := probs[choice]
	p, ok := number(raw)
	if !hasProb {
		p, ok = number(picked["confidence"])
	}
	if !ok {
		p = 0
	}
	answer := 0
	if idx := intentIndex(choice, len(intents)); idx > 0 && p >= minProb {
		answer = idx
	}
	ids := make([]string, 0, len(intents)+1)
	for i := range intents {
		ids = append(ids, "i"+strconv.Itoa(i+1))
	}
	ids = append(ids, "other")
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		value, _ := number(probs[id])
		parts = append(parts, id+" "+probText(value))
	}
	return decisionAnswer{
		answer: answer,
		reply:  fmt.Sprintf("%s %s（%s）", choice, probText(p), strings.Join(parts, " / ")),
	}, nil
}

// intentIndex maps "iN" to N; other or out-of-range names are 0.
func intentIndex(name string, n int) int {
	if !strings.HasPrefix(name, "i") {
		return 0
	}
	idx, err := strconv.Atoi(name[1:])
	if err != nil || idx < 1 || idx > n {
		return 0
	}
	return idx
}

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func probText(p float64) string {
	return strconv.FormatFloat(p, 'f', 2, 64)
}

// ---------------------------------------------------------------- small model --

const (
	slmMaxIntents = 25
	slmMaxRunes   = 600
)

// slmPrompt builds the single-choice prompt for llama-server (lg_slm:prompt/2).
func slmPrompt(intents []string, text string) []any {
	labels := slmLabels(len(intents))
	var options strings.Builder
	choices := append(append([]string{}, intents...), otherCriteria)
	for i, label := range labels {
		options.WriteString(label)
		options.WriteString(". ")
		options.WriteString(choices[i])
		options.WriteByte('\n')
	}
	system := "你是消息分类器。阅读用户消息，从选项中选出最符合的一项。只回答选项前的那个大写字母，不要解释。"
	user := "消息：\n" + clipRunes(text, slmMaxRunes) + "\n\n选项：\n" + options.String() + "\n只回答一个字母。"
	return []any{
		map[string]any{"role": "system", "content": system},
		map[string]any{"role": "user", "content": user},
	}
}

// slmLabels returns A..N for N intents plus one trailing "none of them" label.
func slmLabels(n int) []string {
	out := make([]string, n+1)
	for i := range out {
		out[i] = string(rune('A' + i))
	}
	return out
}

// parseSLM reads the first token distribution and normalises the option
// probabilities (lg_slm:parse/3).
func parseSLM(intents []string, body []byte, minProb float64) (decisionAnswer, error) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return decisionAnswer{}, fmt.Errorf("invalid JSON from small model")
	}
	if e, ok := doc["error"].(map[string]any); ok {
		if msg, ok := e["message"].(string); ok {
			return decisionAnswer{}, fmt.Errorf("%s", msg)
		}
	}
	choices, _ := doc["choices"].([]any)
	if len(choices) == 0 {
		return decisionAnswer{}, fmt.Errorf("unexpected reply from small model (llama-server with logprobs required)")
	}
	choice, _ := choices[0].(map[string]any)
	logprobs, _ := choice["logprobs"].(map[string]any)
	content, _ := logprobs["content"].([]any)
	if len(content) == 0 {
		return decisionAnswer{}, fmt.Errorf("unexpected reply from small model (llama-server with logprobs required)")
	}
	first, _ := content[0].(map[string]any)
	top, _ := first["top_logprobs"].([]any)
	labels := slmLabels(len(intents))
	byLabel := map[string]bool{}
	for _, label := range labels {
		byLabel[label] = true
	}
	raw := map[string]float64{}
	for _, item := range top {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		token, _ := entry["token"].(string)
		lp, ok := number(entry["logprob"])
		if !ok {
			continue
		}
		label := strings.ToUpper(strings.TrimSpace(token))
		if byLabel[label] {
			raw[label] += math.Exp(lp)
		}
	}
	sum := 0.0
	for _, p := range raw {
		sum += p
	}
	if sum <= 0 {
		return decisionAnswer{}, fmt.Errorf("small model did not answer with an option letter")
	}
	best, bestIdx := 0.0, 0
	for i, label := range labels {
		p := raw[label] / sum
		if p >= best {
			best, bestIdx = p, i+1
		}
	}
	n := len(intents)
	answer := 0
	if bestIdx <= n && best >= minProb {
		answer = bestIdx
	}
	ids := make([]string, 0, n+1)
	for i := 1; i <= n; i++ {
		ids = append(ids, "i"+strconv.Itoa(i))
	}
	ids = append(ids, "other")
	parts := make([]string, 0, len(ids))
	for i, id := range ids {
		parts = append(parts, id+" "+probText(raw[labels[i]]/sum))
	}
	return decisionAnswer{
		answer: answer,
		reply:  fmt.Sprintf("%s %s（%s）", ids[bestIdx-1], probText(best), strings.Join(parts, " / ")),
	}, nil
}
