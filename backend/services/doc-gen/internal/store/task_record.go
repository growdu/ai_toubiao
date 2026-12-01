package store

import (
	"encoding/json"
	"time"

	"github.com/bidwriter/services/doc-gen/internal/core"
)

// TaskRecord 持久化一条 docgen-svc 异步任务的元数据。
// 该结构在 SQLite `docgen_tasks` 表中保存，用于在服务重启后仍能查询历史
// 任务状态、下载已完成任务的产物，以及驱动 /assemble 重新渲染。
type TaskRecord struct {
	ID         string     `json:"id"`
	Status     string     `json:"status"` // pending / running / done / failed
	OutputPath string     `json:"output_path,omitempty"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Issues 记录审计发现的问题数（非致命）。
	Issues int `json:"issues,omitempty"`
	// ResultJSON 是 core.PipelineResult 的 JSON 序列化结果。
	// 仅当 Status == "done" 时填充，供 /assemble 重建 BidPackage。
	ResultJSON []byte `json:"-"`
}

// HasResult 报告是否保存了完整的 PipelineResult。
func (t *TaskRecord) HasResult() bool {
	return len(t.ResultJSON) > 0
}

// DecodeResult 反序列化 ResultJSON 到 *core.PipelineResult。
// 当 ResultJSON 为空时返回 nil, nil（与"无结果"语义一致）。
func (t *TaskRecord) DecodeResult() (*core.PipelineResult, error) {
	if t == nil || len(t.ResultJSON) == 0 {
		return nil, nil
	}
	var r core.PipelineResult
	if err := json.Unmarshal(t.ResultJSON, &r); err != nil {
		return nil, err
	}
	return &r, nil
}
