package classifier

import "testing"

func TestParseAnswer(t *testing.T) {
	cases := []struct {
		text string
		n    int
		want int
	}{
		{"2", 3, 2},
		{" 2", 3, 2},
		{"2. 编写测试", 3, 2},
		{"**1** writing tests", 3, 1},
		{"(3)", 3, 3},
		{"The answer is 1.", 3, 0},
		{"kind #2", 3, 0},
		{"第 2 类", 3, 0},
		{"0", 3, 0},
		{"7", 3, 0},
		{"none", 3, 0},
		{"<think>\nThe kinds are 1. quick question and 2. tests.\n</think>\n\n2", 2, 2},
		{"<think>\nKind 1 looks close", 2, 0},
	}
	for _, tc := range cases {
		if got := ParseAnswer(tc.text, tc.n); got != tc.want {
			t.Errorf("ParseAnswer(%q, %d) = %d, want %d", tc.text, tc.n, got, tc.want)
		}
	}
}

func TestPrompt(t *testing.T) {
	system, user := Prompt([]string{"a quick question", "writing tests"}, "写个测试")
	wantSystem := "You route a user's message to an AI assistant by what it asks for. " +
		"Given numbered kinds of request and the user's message, answer with the number of the kind " +
		"the message is, or 0 if it is none of them. Answer with the number only."
	if system != wantSystem {
		t.Fatalf("system: %q", system)
	}
	wantUser := "Kinds of request:\n1. a quick question\n2. writing tests\n\nMessage:\n写个测试"
	if user != wantUser {
		t.Fatalf("user: %q", user)
	}
}

func TestClipRunes(t *testing.T) {
	if got := clipRunes("写测试abc", 2); got != "写测" {
		t.Fatalf("clipRunes = %q", got)
	}
	if got := clipRunes("abc", 5); got != "abc" {
		t.Fatalf("clipRunes = %q", got)
	}
}
