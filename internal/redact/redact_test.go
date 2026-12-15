package redact

import (
	"strings"
	"testing"

	"github.com/husanpao/llmgate/internal/config"
)

func TestLegacyConfigDerivesFromSettings(t *testing.T) {
	cfg := config.New(config.WithEnvLookup(func(string) (string, bool) { return "", false }))
	svc := New(cfg)
	source, doc := svc.Get()
	if source != "legacy" {
		t.Fatalf("source = %s", source)
	}
	types := doc["types"].(map[string]any)
	if _, ok := types["PHONE"]; !ok {
		t.Fatalf("legacy types: %v", types)
	}
	if len(Types(doc)) != len(Catalog())+len(asList(doc["custom_types"])) {
		t.Fatalf("types length mismatch")
	}
}

func TestValidateRejectsUnknownType(t *testing.T) {
	if _, err := Validate(map[string]any{"types": map[string]any{"NOPE": map[string]any{}}}); err == nil {
		t.Fatal("unknown type must be rejected")
	}
	if _, err := Validate(map[string]any{"scope": "sometimes"}); err == nil {
		t.Fatal("bad scope must be rejected")
	}
}

func TestValidateCustomTypes(t *testing.T) {
	doc := map[string]any{
		"custom_types": []any{map[string]any{
			"code": "EMPLOYEE_ID", "name": "工号", "regex": []any{
				map[string]any{"pattern": `EMP-\d{6}`, "group": 0},
			},
		}},
	}
	normalized, err := Validate(doc)
	if err != nil {
		t.Fatal(err)
	}
	customs := asList(normalized["custom_types"])
	if len(customs) != 1 {
		t.Fatalf("custom types: %v", customs)
	}
	if got := customs[0].(map[string]any)["format"]; got != "placeholder" {
		t.Fatalf("format = %v", got)
	}
	types := Types(normalized)
	last := types[len(types)-1]
	if last["kind"] != "EMPLOYEE_ID" || last["custom"] != true || last["effective"] != true {
		t.Fatalf("custom type listing: %v", last)
	}
}

func TestPreviewMasksAndRestores(t *testing.T) {
	cfg := Default()
	eng := Build(cfg)
	text := "mail a@b.com and call 13800138000"
	out := eng.RunPreview(text)
	if !strings.Contains(out.Masked, "[[LG_EMAIL_1]]") {
		t.Fatalf("masked = %q", out.Masked)
	}
	if strings.Contains(out.Masked, "a@b.com") {
		t.Fatalf("email leaked: %q", out.Masked)
	}
	if out.Restored != text {
		t.Fatalf("restored = %q", out.Restored)
	}
	if out.Stats.Types["EMAIL"] != 1 {
		t.Fatalf("stats = %v", out.Stats.Map())
	}
	segs := out.Segments
	found := false
	for _, seg := range segs {
		if seg["kind"] == "EMAIL" && seg["placeholder"] == "[[LG_EMAIL_1]]" && seg["source"] == "rule" {
			found = true
		}
	}
	if !found {
		t.Fatalf("segments = %v", segs)
	}
}

func TestPreviewHonoursWarnAction(t *testing.T) {
	doc := Default()
	doc["types"] = map[string]any{"EMAIL": map[string]any{"enabled": true, "action": "warn"}}
	normalized, err := Validate(doc)
	if err != nil {
		t.Fatal(err)
	}
	out := Build(normalized).RunPreview("a@b.com")
	if out.Masked != "a@b.com" || out.Stats.Warned["EMAIL"] != 1 {
		t.Fatalf("warn preview: %+v", out)
	}
}

func TestPlaceholderIsStablePerValue(t *testing.T) {
	eng := Build(Default())
	out := eng.RunPreview("a@b.com then a@b.com")
	if strings.Count(out.Masked, "[[LG_EMAIL_1]]") != 2 {
		t.Fatalf("masked = %q", out.Masked)
	}
	if out.Stats.Types["EMAIL"] != 2 {
		t.Fatalf("stats = %v", out.Stats.Map())
	}
}
