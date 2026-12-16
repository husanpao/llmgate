package classifier

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Prompt builds the classifier chat prompt (lg_rules:prompt/2): a numbered list
// of intents plus the user's message, asking for the number only.
func Prompt(intents []string, text string) (system, user string) {
	system = "You route a user's message to an AI assistant by what it asks for. " +
		"Given numbered kinds of request and the user's message, answer with the number of the kind " +
		"the message is, or 0 if it is none of them. Answer with the number only."
	var b strings.Builder
	b.WriteString("Kinds of request:\n")
	for i, intent := range intents {
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString(". ")
		b.WriteString(intent)
		b.WriteByte('\n')
	}
	b.WriteString("\nMessage:\n")
	b.WriteString(text)
	return system, b.String()
}

var thinkBlock = regexp.MustCompile(`(?s)<think>.*?</think>`)

// stripThink removes complete <think>…</think> blocks and drops an unclosed
// thinking block, which would otherwise hide an incomplete answer.
func stripThink(text string) string {
	text = thinkBlock.ReplaceAllString(text, "")
	if i := strings.Index(text, "<think>"); i >= 0 {
		return text[:i]
	}
	return text
}

// ParseAnswer returns the integer at the start of the reply (leading whitespace,
// punctuation and Markdown decoration are allowed) when it is within 1..n, and
// 0 otherwise (lg_rules:parse_answer/2). Digits later in prose do not count.
func ParseAnswer(text string, n int) int {
	text = stripThink(text)
	i := 0
	for i < len(text) {
		r, size := utf8.DecodeRuneInString(text[i:])
		if isWordRune(r) {
			break
		}
		i += size
	}
	start := i
	for i < len(text) && text[i] >= '0' && text[i] <= '9' {
		i++
	}
	if start == i {
		return 0
	}
	value, err := strconv.Atoi(text[start:i])
	if err != nil || value < 1 || value > n {
		return 0
	}
	return value
}

// isWordRune mirrors PCRE's \w under ucp: letters, numbers and underscore.
func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

// clipRunes keeps at most max runes, like string:slice/3.
func clipRunes(text string, max int) string {
	if max <= 0 || utf8.RuneCountInString(text) <= max {
		return text
	}
	count := 0
	for i := range text {
		if count == max {
			return text[:i]
		}
		count++
	}
	return text
}

// replySummary trims the classifier reply for the request log (60 runes).
func replySummary(text string) string {
	return clipRunes(strings.TrimSpace(stripThink(text)), 60)
}
