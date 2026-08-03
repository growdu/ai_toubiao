package store

import (
	"context"
	"testing"
	"time"

	"github.com/bidwriter/services/doc-gen/internal/core"
	"github.com/google/uuid"
)

func newTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	s, err := NewSQLite(":memory:")
	if err != nil {
		t.Fatalf("NewSQLite: %v", err)
	}
	if err := s.Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSQLiteStore_ChunkCRUD(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	chunks := []core.Chunk{
		{ID: uuid.New(), FilePath: "/test/a.txt", Category: "rfp", Offset: 0, Text: "招标文件内容"},
		{ID: uuid.New(), FilePath: "/test/a.txt", Category: "rfp", Offset: 1, Text: "第二段"},
		{ID: uuid.New(), FilePath: "/test/b.txt", Category: "technical", Offset: 0, Text: "技术方案"},
	}
	if err := s.SaveChunks(ctx, chunks); err != nil {
		t.Fatalf("SaveChunks: %v", err)
	}

	// ListChunks 全部
	all, err := s.ListChunks(ctx, "")
	if err != nil {
		t.Fatalf("ListChunks: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 chunks, got %d", len(all))
	}

	// ListChunks 按分类
	rfp, _ := s.ListChunks(ctx, "rfp")
	if len(rfp) != 2 {
		t.Fatalf("expected 2 rfp chunks, got %d", len(rfp))
	}

	// DeleteChunksByFile
	if err := s.DeleteChunksByFile(ctx, "/test/a.txt"); err != nil {
		t.Fatalf("DeleteChunksByFile: %v", err)
	}
	remaining, _ := s.ListChunks(ctx, "")
	if len(remaining) != 1 {
		t.Fatalf("expected 1 remaining, got %d", len(remaining))
	}
}

func TestSQLiteStore_SearchChunks(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	chunks := []core.Chunk{
		{ID: uuid.New(), FilePath: "/a.txt", Category: "tech", Offset: 0, Text: "Go语言开发",
			Embedding: []float32{1.0, 0.0, 0.0}},
		{ID: uuid.New(), FilePath: "/b.txt", Category: "tech", Offset: 0, Text: "Python数据分析",
			Embedding: []float32{0.0, 1.0, 0.0}},
		{ID: uuid.New(), FilePath: "/c.txt", Category: "tech", Offset: 0, Text: "Go微服务架构",
			Embedding: []float32{0.9, 0.1, 0.0}},
	}
	s.SaveChunks(ctx, chunks)

	// 搜索与 [1,0,0] 最相似的
	results, err := s.SearchChunks(ctx, []float32{1.0, 0.0, 0.0}, 2)
	if err != nil {
		t.Fatalf("SearchChunks: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	// 第一条应该是 "Go语言开发"（完全匹配）
	if results[0].Text != "Go语言开发" {
		t.Fatalf("expected first result 'Go语言开发', got %q", results[0].Text)
	}
}

func TestSQLiteStore_RFPProfile(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	profile := &core.RFPProfile{
		ID:          uuid.New(),
		ProjectName: "测试项目",
		Industry:    "IT",
		Issuer:      "测试采购人",
		ScoringTree: []core.ScoringItem{
			{ID: "s1", Name: "技术", Weight: 60},
		},
		StarClauses: []core.StarClause{
			{ID: "st1", Clause: "废标条款1", Severity: "critical"},
		},
		DarkRules: []string{"暗标规则1"},
	}
	if err := s.SaveRFPProfile(ctx, profile); err != nil {
		t.Fatalf("SaveRFPProfile: %v", err)
	}

	got, err := s.GetRFPProfile(ctx, profile.ID)
	if err != nil {
		t.Fatalf("GetRFPProfile: %v", err)
	}
	if got.ProjectName != "测试项目" {
		t.Fatalf("expected project '测试项目', got %q", got.ProjectName)
	}
	if len(got.ScoringTree) != 1 || got.ScoringTree[0].Name != "技术" {
		t.Fatalf("scoring tree mismatch: %+v", got.ScoringTree)
	}
	if len(got.StarClauses) != 1 {
		t.Fatalf("expected 1 star clause, got %d", len(got.StarClauses))
	}
	if len(got.DarkRules) != 1 || got.DarkRules[0] != "暗标规则1" {
		t.Fatalf("dark rules mismatch: %+v", got.DarkRules)
	}
}

func TestSQLiteStore_PatternSearch(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// 存 3 个模式
	patterns := []core.BidPattern{
		{ID: uuid.New(), Industry: "IT", RFPType: "公开招标", QualityScore: 90, Label: "won"},
		{ID: uuid.New(), Industry: "IT", RFPType: "公开招标", QualityScore: 70, Label: "lost"},
		{ID: uuid.New(), Industry: "建筑", RFPType: "公开招标", QualityScore: 80, Label: "won"},
	}
	for _, p := range patterns {
		s.SavePattern(ctx, &p)
	}

	// 搜索 IT 行业
	results, err := s.SearchPatterns(ctx, "IT", "公开招标", 5)
	if err != nil {
		t.Fatalf("SearchPatterns: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 IT patterns, got %d", len(results))
	}
	// won 应排在 lost 前面
	if results[0].Label != "won" {
		t.Fatalf("expected first result label 'won', got %q", results[0].Label)
	}
}

func TestSQLiteStore_BidPackage(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	pkg := &core.BidPackage{
		ID:           uuid.New(),
		RFPID:        uuid.New(),
		OutlineID:    uuid.New(),
		QualityScore: 85.5,
		Label:        "draft",
		OutputPath:   "/tmp/test.docx",
	}
	if err := s.SaveBidPackage(ctx, pkg); err != nil {
		t.Fatalf("SaveBidPackage: %v", err)
	}

	got, err := s.GetBidPackage(ctx, pkg.ID)
	if err != nil {
		t.Fatalf("GetBidPackage: %v", err)
	}
	if got.QualityScore != 85.5 {
		t.Fatalf("expected quality 85.5, got %f", got.QualityScore)
	}

	list, _ := s.ListBidPackages(ctx)
	if len(list) != 1 {
		t.Fatalf("expected 1 package, got %d", len(list))
	}
}

// TestTaskCRUD 验证 docgen_tasks 表的 Save/Update/Get 三个方法。
// 重点覆盖：
//   - UpdateTask 不会清空未设置的字段（partial update）
//   - ResultJSON 的 round-trip（保存时 JSON marshal，读取时 DecodeResult 反序列化）
//   - GetTask 对不存在的 ID 返回 (nil, nil)
func TestTaskCRUD(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// 1) SaveTask 创建 pending 任务
	task := &TaskRecord{
		ID:        "t-1",
		Status:    "pending",
		StartedAt: time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC),
	}
	if err := s.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	got, err := s.GetTask(ctx, "t-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got == nil || got.Status != "pending" {
		t.Fatalf("expected pending task, got %+v", got)
	}
	if !got.StartedAt.Equal(task.StartedAt) {
		t.Fatalf("started_at round-trip mismatch: %v vs %v", got.StartedAt, task.StartedAt)
	}
	if got.FinishedAt != nil {
		t.Fatalf("finished_at should be nil, got %v", got.FinishedAt)
	}

	// 2) UpdateTask partial: 改成 running + 加 issues，output_path/error 不动
	running := *got
	running.Status = "running"
	running.Issues = 3
	if err := s.UpdateTask(ctx, &running); err != nil {
		t.Fatalf("UpdateTask running: %v", err)
	}
	got, _ = s.GetTask(ctx, "t-1")
	if got.Status != "running" || got.Issues != 3 {
		t.Fatalf("partial update broke status/issues: %+v", got)
	}
	if got.OutputPath != "" {
		t.Fatalf("OutputPath should remain empty, got %q", got.OutputPath)
	}

	// 3) UpdateTask to done: 写 output_path + finished_at + result_json
	now := time.Date(2026, 8, 1, 12, 5, 0, 0, time.UTC)
	// PipelineResult 没有 JSON tag，序列化时用 PascalCase 字段名。
	// 质量分 75.34，模拟一次成功。
	resultJSON := []byte(`{"Package":{"ID":"00000000-0000-0000-0000-000000000001","RFPID":"00000000-0000-0000-0000-000000000002","OutlineID":"00000000-0000-0000-0000-000000000003","QualityScore":75.34,"Label":"draft","CreatedAt":"2026-08-01T12:05:00Z"},"OutputPath":"/tmp/out.docx","Issues":[],"Duration":0,"Steps":[]}`)

	done := &TaskRecord{
		ID:         "t-1",
		Status:     "done",
		OutputPath: "/tmp/out.docx",
		StartedAt:  task.StartedAt,
		FinishedAt: &now,
		ResultJSON: resultJSON,
	}
	if err := s.UpdateTask(ctx, done); err != nil {
		t.Fatalf("UpdateTask done: %v", err)
	}
	got, _ = s.GetTask(ctx, "t-1")
	if got.Status != "done" || got.OutputPath != "/tmp/out.docx" {
		t.Fatalf("done state wrong: %+v", got)
	}
	if got.FinishedAt == nil || !got.FinishedAt.Equal(now) {
		t.Fatalf("finished_at round-trip failed: %v", got.FinishedAt)
	}
	if !got.HasResult() {
		t.Fatalf("HasResult should be true")
	}
	decoded, err := got.DecodeResult()
	if err != nil {
		t.Fatalf("DecodeResult: %v", err)
	}
	if decoded == nil || decoded.OutputPath != "/tmp/out.docx" {
		t.Fatalf("decode round-trip failed: %+v", decoded)
	}

	// 4) GetTask 找不到时返回 (nil, nil)
	miss, err := s.GetTask(ctx, "nope")
	if err != nil {
		t.Fatalf("GetTask miss: %v", err)
	}
	if miss != nil {
		t.Fatalf("expected nil for missing task, got %+v", miss)
	}
}

// TestUpdateTask_PreservesEmptyString 验证"不传 output_path 就保留旧值"。
// 这条性质很关键：handleAssemble 更新 rec.OutputPath 后，
// 其它字段（如 status）不能被无脑置空。
func TestUpdateTask_PreservesEmptyString(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	rec := &TaskRecord{
		ID:         "t-2",
		Status:     "done",
		OutputPath: "/tmp/x.docx",
		StartedAt:  time.Now(),
	}
	if err := s.SaveTask(ctx, rec); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// Update 时只改 issues，其他保持。
	update := &TaskRecord{
		ID:     "t-2",
		Status: "done",
		Issues: 7,
	}
	if err := s.UpdateTask(ctx, update); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	got, _ := s.GetTask(ctx, "t-2")
	if got.OutputPath != "/tmp/x.docx" {
		t.Fatalf("output_path was clobbered: got %q want %q", got.OutputPath, "/tmp/x.docx")
	}
	if got.Issues != 7 {
		t.Fatalf("issues not updated: %d", got.Issues)
	}
}
