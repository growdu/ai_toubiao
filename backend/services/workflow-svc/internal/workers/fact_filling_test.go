package workers

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestExtractJSON(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain", `{"a":1}`, `{"a":1}`},
		{"wrapped in prose", "pre {\"a\":1} post", `{"a":1}`},
		{"fenced", "```json\n{\"a\":1}\n```", `{"a":1}`},
		{"nested", "x {\"a\":1,\"b\":{\"c\":2}} y", `{"a":1,"b":{"c":2}}`},
		{"no braces", "no json here", "no json here"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := extractJSON(c.in); got != c.want {
				t.Errorf("extractJSON(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestFlattenText(t *testing.T) {
	inner := map[string]any{
		"project_name": "智慧城市",
		"industry":     "政务",
		"requirements": []any{"稳定性", "≥99.9%"},
		"empty":        "",
		"unknown":      42,
	}
	got := flattenText(inner)
	for _, want := range []string{"智慧城市", "政务", "稳定性", "≥99.9%"} {
		if !containsStr(got, want) {
			t.Errorf("flattenText missing %q in %q", want, got)
		}
	}
}

func TestExtractViaRegex_PopulatesFacts(t *testing.T) {
	inner := map[string]any{
		"project_name": "数据中心建设",
		"industry":     "IT",
		"issuer":       "X 采购中心",
		"bid_deadline": "2026-09-30",
		"budget":       "1200万元",
		"requirements": []any{"★ 提供等保三级", "实施周期 6 个月"},
		"full_text":    "本项目含 ★ 条款，必须响应；任何志在必得、关系到位 等暗标内容将直接废标。",
	}
	flat := flattenText(inner)
	f := extractViaRegex(inner, flat)
	if f.Source != "regex-fallback" {
		t.Errorf("source = %q", f.Source)
	}
	if f.ProjectName != "数据中心建设" {
		t.Errorf("ProjectName = %q", f.ProjectName)
	}
	if f.Deadline != "2026-09-30" {
		t.Errorf("Deadline = %q", f.Deadline)
	}
	if !contains(f.DarkBidFlags, "志在必得") || !contains(f.DarkBidFlags, "关系到位") {
		t.Errorf("DarkBidFlags = %v", f.DarkBidFlags)
	}
	if !contains(f.StarredClauses, "★") {
		t.Errorf("StarredClauses = %v", f.StarredClauses)
	}
	if len(f.Requirements) != 2 {
		t.Errorf("Requirements = %v", f.Requirements)
	}
	if f.GeneratedAt.IsZero() {
		t.Error("GeneratedAt must be set")
	}
}

func TestExtractViaRegex_DeadlineFromText(t *testing.T) {
	inner := map[string]any{"full_text": "投标截止 2026-12-15 16:00 前提交"}
	f := extractViaRegex(inner, flattenText(inner))
	if f.Deadline != "2026-12-15" {
		t.Errorf("Deadline = %q", f.Deadline)
	}
}

func TestEnqueueFactFill_MarshalsPayload(t *testing.T) {
	// Sanity: payload is encoded as JSON the way Asynq expects.
	payload := FactFillPayload{
		WorkflowID: mustUUID(t, "11111111-1111-1111-1111-111111111111"),
		BidJobID:   mustUUID(t, "22222222-2222-2222-2222-222222222222"),
		TenantID:   mustUUID(t, "33333333-3333-3333-3333-333333333333"),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var round FactFillPayload
	if err := json.Unmarshal(data, &round); err != nil {
		t.Fatal(err)
	}
	if round.WorkflowID != payload.WorkflowID || round.BidJobID != payload.BidJobID {
		t.Errorf("round trip mismatch: %+v", round)
	}
}

// containsStr reports whether sub occurs anywhere in s.
func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// contains reports whether list holds an entry equal to item. The facts
// extractor stores the matched flag verbatim ("★", "志在必得", …), so an
// exact match is what the assertions below are after.
func contains(list []string, item string) bool {
	for _, v := range list {
		if v == item {
			return true
		}
	}
	return false
}

func mustUUID(t *testing.T, s string) uuid.UUID {
	t.Helper()
	u, err := uuid.Parse(s)
	if err != nil {
		t.Fatalf("uuid.Parse(%q): %v", s, err)
	}
	return u
}
