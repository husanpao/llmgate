package routing

import (
	"regexp"
	"strconv"
	"time"

	"github.com/husanpao/llmgate/internal/route"
)

// RuleDecision is the outcome of evaluating a route's options.rules for one
// request (lg_rules:decide/4).
type RuleDecision struct {
	Matched bool
	Index   int
	// Use is the route tried before the matched one (empty when not a "use" rule).
	Use string
	// Skip lists credential ids or nested route names to drop from the plan.
	Skip []string
}

// RuleFacts are the request properties rules can test.
type RuleFacts struct {
	Client      string // openai | anthropic | responses
	Tool        string // detected client tool name, "other" when unknown
	Tags        []string
	Tokens      int
	Images      bool
	Thinking    bool
	TZOffsetMin int
	Now         time.Time
}

// DecideRule returns the first matching rule of the route, like
// lg_rules:decide/4. Rules carrying an intent condition never match here: they
// need the classifier route, which is not wired yet.
func DecideRule(r route.Route, facts RuleFacts) RuleDecision {
	rules, _ := r.Options["rules"].([]any)
	for i, raw := range rules {
		rule, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		when, _ := rule["when"].(map[string]any)
		if _, ok := when["intent"]; ok {
			continue
		}
		if !matchesWhen(when, facts) {
			continue
		}
		if use, ok := rule["use"].(string); ok && use != "" {
			return RuleDecision{Matched: true, Index: i, Use: use}
		}
		if list, ok := rule["skip"].([]any); ok {
			skip := make([]string, 0, len(list))
			for _, item := range list {
				if v, ok := item.(string); ok {
					skip = append(skip, v)
				}
			}
			if len(skip) > 0 {
				return RuleDecision{Matched: true, Index: i, Skip: skip}
			}
		}
	}
	return RuleDecision{}
}

func matchesWhen(when map[string]any, facts RuleFacts) bool {
	for key, value := range when {
		if !condOK(key, value, facts) {
			return false
		}
	}
	return true
}

func condOK(key string, value any, facts RuleFacts) bool {
	switch key {
	case "min_tokens":
		n, ok := ruleInt(value)
		return ok && facts.Tokens >= n
	case "max_tokens":
		n, ok := ruleInt(value)
		return ok && facts.Tokens <= n
	case "images":
		b, ok := value.(bool)
		return ok && facts.Images == b
	case "thinking":
		b, ok := value.(bool)
		return ok && facts.Thinking == b
	case "client":
		list, ok := value.([]any)
		if !ok {
			return false
		}
		for _, item := range list {
			if s, ok := item.(string); ok && s == facts.Client {
				return true
			}
		}
		return false
	case "tool":
		list, ok := value.([]any)
		if !ok {
			return false
		}
		tool := facts.Tool
		if tool == "" {
			tool = "other"
		}
		for _, item := range list {
			if s, ok := item.(string); ok && s == tool {
				return true
			}
		}
		return false
	case "tags":
		list, ok := value.([]any)
		if !ok {
			return false
		}
		for _, item := range list {
			tag, ok := item.(string)
			if !ok {
				continue
			}
			for _, have := range facts.Tags {
				if have == tag {
					return true
				}
			}
		}
		return false
	case "hours":
		from, to, ok := parseHours(value)
		return ok && inHours(from, to, localMinute(facts))
	default:
		return false
	}
}

func localMinute(facts RuleFacts) int {
	now := facts.Now
	if now.IsZero() {
		now = time.Now()
	}
	secs := now.Unix() + int64(facts.TZOffsetMin)*60
	return int((secs%86400+86400)%86400) / 60
}

func inHours(from, to, minute int) bool {
	if from <= to {
		return minute >= from && minute < to
	}
	return minute >= from || minute < to
}

var hoursPattern = regexp.MustCompile(`^(\d{1,2}):(\d{2})-(\d{1,2}):(\d{2})$`)

// parseHours parses "09:00-18:00" into local minutes, allowing a crossing
// midnight range and 24:00 as the exclusive end (lg_rules:parse_hours/1).
func parseHours(v any) (int, int, bool) {
	s, ok := v.(string)
	if !ok {
		return 0, 0, false
	}
	m := hoursPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, 0, false
	}
	nums := make([]int, 4)
	for i := 0; i < 4; i++ {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return 0, 0, false
		}
		nums[i] = n
	}
	h1, m1, h2, m2 := nums[0], nums[1], nums[2], nums[3]
	if h1 >= 24 || h2 > 24 || m1 >= 60 || m2 >= 60 || (h2 == 24 && m2 != 0) {
		return 0, 0, false
	}
	return h1*60 + m1, h2*60 + m2, true
}

func ruleInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if x != float64(int64(x)) {
			return 0, false
		}
		return int(x), true
	default:
		return 0, false
	}
}
