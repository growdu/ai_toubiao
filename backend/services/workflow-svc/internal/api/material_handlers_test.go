package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// buildParsePrompt 对每个 kind 都应返回非空 schema + 材料原文。
func TestBuildParsePrompt(t *testing.T) {
	cases := []struct {
		kind        string
		placeholder string
	}{
		{"tender", "project_name"},
		{"boq", "items"},
		{"contract", "payment_terms"},
		{"spec", "mandatory_items"},
		{"feasibility", "conclusion"},
		{"other", "key_points"},
		{"unknown", ""}, // 未知 kind 应返回 ""
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			got := buildParsePrompt(c.kind, "材料原文ABC")
			if c.placeholder == "" {
				if got != "" {
					t.Fatalf("unknown kind should return empty prompt, got %q", got)
				}
				return
			}
			if !strings.Contains(got, c.placeholder) {
				t.Fatalf("prompt missing placeholder %q: %q", c.placeholder, got)
			}
			if !strings.Contains(got, "材料原文ABC") {
				t.Fatalf("prompt missing raw material: %q", got)
			}
		})
	}
}

// kindLabel 应返回中文标签，避免硬编码字符串漂移。
func TestKindLabel(t *testing.T) {
	cases := map[string]string{
		"boq":         "工程量清单",
		"contract":    "合同条款",
		"spec":        "技术规范",
		"feasibility": "可行性研究报告",
		"tender":      "招标文件",
		"other":       "其它材料",
		"junk":        "其它材料",
	}
	for k, want := range cases {
		if got := kindLabel(k); got != want {
			t.Errorf("kindLabel(%q)=%q want %q", k, got, want)
		}
	}
}

// RouterURL 为空时，callParserForKind 必须返回 {} 而非 panic，
// 保证 router-svc 不可用时主流程不被中断。
func TestCallParserForKind_NoRouter(t *testing.T) {
	h := &MaterialHandlers{RouterURL: ""}
	out := h.callParserForKind(context.Background(), uuid.New(), "tender", "任意材料")
	if string(out) != "{}" {
		t.Fatalf("expected {}, got %s", string(out))
	}
}

// parseResult / summary 结构体的 JSON 序列化必须保持稳定的字段名。
func TestMaterialSummary_JSONShape(t *testing.T) {
	out := MaterialSummaryOut{
		Total: 3,
		ByKind: map[string]MaterialSummaryItem{
			"tender": {Count: 1, TotalChars: 200, LastUploaded: "2025-01-01T00:00:00+00:00"},
			"boq":    {Count: 2, TotalChars: 500},
		},
	}
	buf, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	s := string(buf)
	for _, key := range []string{`"total":3`, `"by_kind"`, `"count":1`, `"total_chars":200`} {
		if !strings.Contains(s, key) {
			t.Errorf("JSON missing %q: %s", key, s)
		}
	}
}
