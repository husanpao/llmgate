package routing

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/route"
)

// IntentOutcome is the classifier answer used to evaluate intent conditions
// (lg_rules:decide/4's intent field). Answer is the 1-based index into Intents,
// 0 meaning none of them (or the classification failed).
type IntentOutcome struct {
	Intents []string
	Answer  int
}

// RuleDecision is the outcome of evaluating a route's options.rules for one
// request (lg_rules:decide/4).
type RuleDecision struct {
	Matched bool
	// Index is the 1-based number of the matched rule, like the reference's
	// lists:enumerate/1. It is 0 when classification ran but no rule matched;
	// Intent is nil when no classification was needed.
	Index int
	// Use is the route tried before the matched one (empty when not a "use" rule).
	Use string
	// Skip lists credential ids or nested route names to drop from the plan.
	Skip []string
	// Intent carries the classifier outcome when at least one rule with an
	// intent condition had all its other conditions satisfied.
	Intent *IntentOutcome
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
	// Classify answers the collected intents (lg_rules:ask/5). It is called at
	// most once and only when the intent list is not empty. A nil function
	// means no classifier is configured: intent rules then never match.
	Classify func(intents []string) IntentOutcome
}

// DecideRule returns the first matching rule of the route, like
// lg_rules:decide/4. Intents of rules whose other conditions match are
// collected up to the first matching intent-free rule, classified once, and the
// answer is matched case-insensitively against each rule's intent condition.
func DecideRule(r route.Route, facts RuleFacts) RuleDecision {
	rules, _ := r.Options["rules"].([]any)
	if len(rules) == 0 {
		return RuleDecision{}
	}
	whens := make([]map[string]any, len(rules))
	hits := make([]bool, len(rules))
	for i, raw := range rules {
		rule, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		when, _ := rule["when"].(map[string]any)
		whens[i] = when
		hits[i] = matchesWhen(when, facts)
	}

	// Collect intents from every rule whose other conditions match, stopping at
	// the first matching rule without an intent (lg_rules:evaluate/5).
	var intents []string
	stop := false
	for i := range rules {
		if stop || !hits[i] {
			continue
		}
		intent, ok := whens[i]["intent"].(string)
		if !ok || intent == "" {
			stop = true
			continue
		}
		if !hasIntent(intents, intent) {
			intents = append(intents, intent)
		}
	}

	var outcome *IntentOutcome
	answer := ""
	if len(intents) > 0 {
		outcome = &IntentOutcome{Intents: intents}
		if facts.Classify != nil {
			res := facts.Classify(intents)
			if res.Answer >= 1 && res.Answer <= len(intents) {
				outcome.Answer = res.Answer
				answer = intents[res.Answer-1]
			}
		}
	}

	for i, raw := range rules {
		if !hits[i] {
			continue
		}
		rule, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if intent, ok := whens[i]["intent"]; ok {
			want, ok := intent.(string)
			if !ok || answer == "" || !strings.EqualFold(want, answer) {
				continue
			}
		}
		if use, ok := rule["use"].(string); ok && use != "" {
			return RuleDecision{Matched: true, Index: i + 1, Use: use, Intent: outcome}
		}
		if list, ok := rule["skip"].([]any); ok {
			skip := make([]string, 0, len(list))
			for _, item := range list {
				if v, ok := item.(string); ok {
					skip = append(skip, v)
				}
			}
			if len(skip) > 0 {
				return RuleDecision{Matched: true, Index: i + 1, Skip: skip, Intent: outcome}
			}
		}
	}
	if outcome != nil {
		return RuleDecision{Intent: outcome}
	}
	return RuleDecision{}
}

func hasIntent(list []string, want string) bool {
	for _, have := range list {
		if strings.EqualFold(have, want) {
			return true
		}
	}
	return false
}

// matchesWhen checks every condition except intent: intention is resolved after
// the whole rule list is known (lg_rules:matches/4 receives when without it).
func matchesWhen(when map[string]any, facts RuleFacts) bool {
	for key, value := range when {
		if key == "intent" {
			continue
		}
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
