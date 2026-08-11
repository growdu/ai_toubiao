package darkbid

import (
	"reflect"
	"testing"
)

func TestScan_DetectsPhrases(t *testing.T) {
	text := "我们 志在必得；同时关系到位；再次志在必得。"
	got := Scan(text)
	if len(got) != 2 {
		t.Fatalf("expected 2 warnings, got %d: %+v", len(got), got)
	}
	want := map[string]int{"志在必得": 2, "关系到位": 1}
	for _, w := range got {
		if want[w.Phrase] != w.Count {
			t.Errorf("phrase %q count=%d want %d", w.Phrase, w.Count, want[w.Phrase])
		}
	}
}

func TestScan_Empty(t *testing.T) {
	if got := Scan(""); got != nil {
		t.Errorf("empty text should return nil, got %+v", got)
	}
}

func TestScan_NoMatch(t *testing.T) {
	got := Scan("本项目依据政府采购法公开招标")
	if len(got) != 0 {
		t.Errorf("no phrase should match, got %+v", got)
	}
}

func TestHasAny(t *testing.T) {
	if !HasAny("志在必得 拿下这个项目") {
		t.Error("HasAny should be true")
	}
	if HasAny("公开招标 综合评分") {
		t.Error("HasAny should be false")
	}
}

func TestScan_StableOrder(t *testing.T) {
	text := "内部消息 + 志在必得 + 关系到位"
	got := Scan(text)
	want := []string{"志在必得", "关系到位", "内部消息"}
	if !reflect.DeepEqual(phrasesOf(got), want) {
		t.Errorf("order changed: got %v want %v", phrasesOf(got), want)
	}
}

func phrasesOf(ws []Warning) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.Phrase
	}
	return out
}
