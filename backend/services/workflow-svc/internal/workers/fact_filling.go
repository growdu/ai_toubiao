package workers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/bidwriter/services/workflow-svc/internal/model"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// FactFillPayload is the task payload for the fact-filling stage that sits
// between outlining and generating. It exists so the workflow state machine
// (`docs/architecture/state-machine.md`) can transition through `facts` to
// pre-compute structured facts (issuer, deadline, budget, ★-clauses, dark-bid
// warnings, requirements) once instead of every chapter having to re-derive
// them. The output is written back to `bid_jobs.parse_result.facts` so all
// downstream chapter generation can consume a single source of truth.
type FactFillPayload struct {
	WorkflowID uuid.UUID `json:"workflow_id"`
	BidJobID   uuid.UUID `json:"bid_job_id"`
	TenantID   uuid.UUID `json:"tenant_id"`
}

// Facts is the structured output the worker writes back to bid_jobs.
type Facts struct {
	Issuer         string    `json:"issuer,omitempty"`
	Deadline       string    `json:"deadline,omitempty"`
	Budget         string    `json:"budget,omitempty"`
	ProjectName    string    `json:"project_name,omitempty"`
	Industry       string    `json:"industry,omitempty"`
	StarredClauses []string  `json:"starred_clauses,omitempty"`
	Requirements   []string  `json:"requirements,omitempty"`
	DarkBidFlags   []string  `json:"dark_bid_flags,omitempty"`
	GeneratedAt    time.Time `json:"generated_at"`
	Source         string    `json:"source"` // "router" | "regex-fallback"
}

// darkBidRedFlags mirrors the audit-svc rule set so we surface the same
// vocabulary in the parse-result as the auditor will later flag.
var darkBidRedFlags = []string{"期望中标", "志在必得", "关系到位", "内部消息"}

// FactFillWorker processes the fact-filling task.
type FactFillWorker struct {
	log  *slog.Logger
	pool *pgxpool.Pool
	cfg  Config
}

// NewFactFillWorker creates a new fact-fill worker.
func NewFactFillWorker(log *slog.Logger, pool *pgxpool.Pool, cfg Config) *FactFillWorker {
	return &FactFillWorker{log: log, pool: pool, cfg: cfg}
}

// Process handles the fact-filling task. It is intentionally side-effect only
// on `bid_jobs` (no Asynq transitions inside the worker) — the state machine
// caller is responsible for `outlining -> facts` before and `facts -> generating`
// after enqueueing. The worker is idempotent: re-running overwrites facts with
// a new `generated_at` stamp.
func (w *FactFillWorker) Process(ctx context.Context, task *asynq.Task) error {
	var payload FactFillPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return fmt.Errorf("unmarshal payload: %w", err)
	}
	w.log.Info("fact_fill: start",
		slog.String("bid_job_id", payload.BidJobID.String()))

	// 1. Load the existing parse_result.
	var raw []byte
	err := w.pool.QueryRow(ctx,
		`SELECT parse_result FROM bid_jobs WHERE id = $1`, payload.BidJobID).Scan(&raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("bid_job not found: %w", err)
		}
		return fmt.Errorf("load parse_result: %w", err)
	}
	parsed := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &parsed)
	}
	// parse_result can wrap the real payload under "parsed" (planner does this).
	inner, _ := parsed["parsed"].(map[string]any)
	if inner == nil {
		inner = parsed
	}
	text := flattenText(inner)

	// 2. Try the LLM first, fall back to regex extraction if the router
	//    is unreachable (so fact-filling never blocks the pipeline).
	facts, err := w.extractViaRouter(ctx, payload.TenantID, text, inner)
	if err != nil || facts == nil {
		w.log.Warn("fact_fill: router unavailable, using regex fallback",
			slog.String("err", errString(err)))
		facts = extractViaRegex(inner, text)
	}

	// 3. Persist back into bid_jobs.parse_result.facts (preserve other keys).
	parsed["facts"] = facts
	stored, err := json.Marshal(parsed)
	if err != nil {
		return fmt.Errorf("marshal parse_result: %w", err)
	}
	if _, err := w.pool.Exec(ctx,
		`UPDATE bid_jobs SET parse_result = $1::jsonb, updated_at = NOW()
		 WHERE id = $2`, stored, payload.BidJobID); err != nil {
		return fmt.Errorf("update bid_jobs: %w", err)
	}

	w.log.Info("fact_fill: done",
		slog.String("source", facts.Source),
		slog.Int("requirements", len(facts.Requirements)),
		slog.Int("starred", len(facts.StarredClauses)),
		slog.Int("dark_bid", len(facts.DarkBidFlags)))
	return nil
}

func (w *FactFillWorker) extractViaRouter(ctx context.Context, tenantID uuid.UUID, text string, inner map[string]any) (*Facts, error) {
	if w.cfg.RouterURL == "" || strings.TrimSpace(text) == "" {
		return nil, errors.New("router disabled or no text")
	}
	client := NewRouterClient(w.cfg.RouterURL)
	prompt := "从以下招标文件文本中抽取结构化事实，仅返回 JSON。" +
		"字段：issuer, deadline(YYYY-MM-DD), budget(原值字符串), project_name, industry, starred_clauses[], requirements[], dark_bid_flags[]。\n\n" +
		truncate(text, 6000)
	resp, err := client.Chat(ctx, tenantID, "fact_fill", []chatMessage{{Role: "user", Content: prompt}}, 1024)
	if err != nil {
		return nil, err
	}
	var f Facts
	if err := json.Unmarshal([]byte(extractJSON(resp.Content)), &f); err != nil {
		return nil, fmt.Errorf("decode router response: %w", err)
	}
	if f.Source == "" {
		f.Source = "router"
	}
	f.GeneratedAt = time.Now().UTC()
	return &f, nil
}

// extractJSON grabs the first {...} block in the response (defensive against
// the LLM wrapping JSON with prose or fences).
func extractJSON(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}

// flattenText concatenates the string fields in the parse_result so we can
// pass the full RFP context to the LLM.
func flattenText(m map[string]any) string {
	var b strings.Builder
	for _, k := range []string{"project_name", "industry", "issuer", "full_text", "text", "summary", "requirements"} {
		if v, ok := m[k].(string); ok && v != "" {
			b.WriteString(v)
			b.WriteString("\n")
		}
	}
	if arr, ok := m["requirements"].([]any); ok {
		for _, it := range arr {
			if s, ok := it.(string); ok {
				b.WriteString(s)
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// extractViaRegex is the deterministic fallback. It does not try to be clever —
// it re-uses the strings already present in parse_result and pattern-matches
// for the few high-signal fields the bid flow needs.
func extractViaRegex(inner map[string]any, text string) *Facts {
	f := &Facts{Source: "regex-fallback", GeneratedAt: time.Now().UTC()}
	if v, ok := inner["project_name"].(string); ok {
		f.ProjectName = v
	}
	if v, ok := inner["industry"].(string); ok {
		f.Industry = v
	}
	if v, ok := inner["issuer"].(string); ok {
		f.Issuer = v
	}
	if v, ok := inner["bid_deadline"].(string); ok {
		f.Deadline = v
	} else {
		// best-effort: YYYY-MM-DD in the text
		re := regexp.MustCompile(`20\d{2}-\d{2}-\d{2}`)
		if m := re.FindString(text); m != "" {
			f.Deadline = m
		}
	}
	if v, ok := inner["budget"].(string); ok {
		f.Budget = v
	}
	if arr, ok := inner["requirements"].([]any); ok {
		for _, it := range arr {
			if s, ok := it.(string); ok {
				f.Requirements = append(f.Requirements, s)
			}
		}
	}
	// Surface ★条款 & 暗标 as if they were always known.
	for _, flag := range []string{"★", "必须", "实质性", "废标"} {
		if strings.Contains(text, flag) {
			f.StarredClauses = append(f.StarredClauses, flag)
		}
	}
	for _, flag := range darkBidRedFlags {
		if strings.Contains(text, flag) {
			f.DarkBidFlags = append(f.DarkBidFlags, flag)
		}
	}
	return f
}

// EnqueueFactFill enqueues a fact-filling task. Callers (e.g. the
// outlining-complete handler) should invoke this BEFORE transitioning
// `outlining -> facts`.
func EnqueueFactFill(ctx context.Context, client *asynq.Client, workflowID, bidJobID, tenantID uuid.UUID) error {
	payload := FactFillPayload{
		WorkflowID: workflowID,
		BidJobID:   bidJobID,
		TenantID:   tenantID,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal payload: %w", err)
	}
	task := asynq.NewTask(TaskFactFill, data)
	_, err = client.EnqueueContext(ctx, task,
		asynq.MaxRetry(3),
		asynq.Timeout(15*time.Minute),
		asynq.Queue(QueueFacts))
	return err
}

// keep import used; otherwise compiler complains in some Go versions.
var _ = model.StateFacts
