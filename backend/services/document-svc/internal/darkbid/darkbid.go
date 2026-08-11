// Package darkbid provides cheap, deterministic pre-audit detection of "暗标"
// (dark-bid) red-flag phrases that the LLM is likely to inject when asked
// to write enthusiastic copy. The audit-svc has the canonical rule set;
// this package duplicates the same vocabulary so the parser layer can surface
// warnings *during* RFP ingestion instead of waiting for the audit stage.
//
// Keep this in sync with audit-svc/internal/rules/compliance_rules.go
// ("暗标违规" rule). When the canonical list changes, update both.
package darkbid

import "strings"

// Phrases is the canonical red-flag list. Strings here are the SAME list the
// audit-svc will later flag, so downstream consumers (parser, fact-filling,
// chapter generation) can short-circuit before the LLM writes them.
var Phrases = []string{
	"期望中标",
	"志在必得",
	"关系到位",
	"内部消息",
	"有内部关系",
	"老板已经打过招呼",
	"和 XX 关系铁",
	"已经内定",
	"我们有人",
	"找对人",
	"打包票",
	"保过",
}

// Warning is one detected dark-bid phrase occurrence.
type Warning struct {
	Phrase string `json:"phrase"`
	Count  int    `json:"count"`
}

// Scan returns the phrases that appear at least once in `text`. The match is
// case-sensitive and substring-based (Chinese phrases don't have casing).
func Scan(text string) []Warning {
	if text == "" {
		return nil
	}
	var out []Warning
	for _, p := range Phrases {
		c := strings.Count(text, p)
		if c > 0 {
			out = append(out, Warning{Phrase: p, Count: c})
		}
	}
	return out
}

// HasAny reports whether any of the Phrases appear in text. Used by callers
// that only need a yes/no answer (e.g. parser wants to set a top-level flag).
func HasAny(text string) bool {
	for _, p := range Phrases {
		if strings.Contains(text, p) {
			return true
		}
	}
	return false
}
