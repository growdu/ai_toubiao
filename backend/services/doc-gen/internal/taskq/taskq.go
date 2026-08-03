// Package taskq 把 docgen-svc 的异步任务派发接入 Asynq 队列。
//
// 设计要点：
//   - 任务调度和重试交给 Asynq（用 Redis 作 broker），进程重启不丢任务。
//   - 任务的状态、输出路径、PipelineResult 由 store.TaskRecord 持久化，
//     HTTP handler 通过 store 查询而不是依赖进程内 map。
//   - Pipeline 仍然在 docgen-svc 进程内执行（payload 走 Asynq，
//     中间结果走 store），不引入跨进程通信。
package taskq

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/hibiken/asynq"
)

// 任务类型与队列常量。
const (
	// TypeGenerate 是"完整生成"任务（ingest → analyzer → planner →
	// generator → illustrator → auditor → assembler），由 POST
	// /api/v1/docgen/generate 触发。
	TypeGenerate = "docgen:generate"

	// QueueDocgen 是 docgen-svc 专属队列，与 workflow-svc 的队列隔离。
	QueueDocgen = "docgen"
)

// GeneratePayload 是 TypeGenerate 任务的载荷。
// 字段集与 POST /api/v1/docgen/generate 的请求体一一对应，避免重复定义。
type GeneratePayload struct {
	TaskID       string `json:"task_id"`         // UUID，handler 落库时复用
	MaterialDir  string `json:"material_dir"`    // 必填
	RFPPath      string `json:"rfp_path"`        // 可选
	OutPath      string `json:"out_path"`        // 可选
	NoIllustrate bool   `json:"no_illustrate"`   // 跳过图表
	NoAudit      bool   `json:"no_audit"`        // 跳过审计
	Concurrency  int    `json:"concurrency"`     // 章节并发，默认 10
	Budget       int    `json:"budget"`          // 字数预算，默认 60000
}

// Enqueuer 把任务投递到 Asynq。
type Enqueuer struct {
	client *asynq.Client
	log    *slog.Logger
}

// NewEnqueuer 构造 Enqueuer。若 redisAddr 为空则返回 nil，方便 dev/test
// 在没起 Redis 的场景下不立即报错（docgen-svc 会 fallback 到 in-process）。
func NewEnqueuer(redisAddr string, log *slog.Logger) *Enqueuer {
	if redisAddr == "" {
		return nil
	}
	return &Enqueuer{
		client: asynq.NewClient(asynq.RedisClientOpt{Addr: redisAddr}),
		log:    log,
	}
}

// Close 释放 Redis 连接。
func (e *Enqueuer) Close() error {
	if e == nil || e.client == nil {
		return nil
	}
	return e.client.Close()
}

// Enabled 报告 enqueuer 是否就绪。
func (e *Enqueuer) Enabled() bool {
	return e != nil && e.client != nil
}

// EnqueueGenerate 把 GeneratePayload 投递到 docgen 队列。
// 返回 Asynq 分配的 task info；调用方在 dev（无 Redis）时需先检查 Enabled。
func (e *Enqueuer) EnqueueGenerate(ctx context.Context, p GeneratePayload) (*asynq.TaskInfo, error) {
	if e == nil || e.client == nil {
		return nil, fmt.Errorf("taskq: enqueuer not configured (REDIS_ADDR empty)")
	}
	body, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}
	task := asynq.NewTask(TypeGenerate, body,
		asynq.Queue(QueueDocgen),
		asynq.TaskID(p.TaskID), // 用业务 UUID 作 Asynq ID，便于对账
		asynq.MaxRetry(2),      // 限 2 次重试，避免 LLM 限流时反复打
		asynq.Timeout(30*60*1e9), // 30 分钟（与原 goroutine context 超时一致）
	)
	info, err := e.client.EnqueueContext(ctx, task)
	if err != nil {
		return nil, fmt.Errorf("enqueue: %w", err)
	}
	e.log.Info("taskq: enqueued",
		"task_id", p.TaskID,
		"queue", info.Queue,
		"asynq_id", info.ID,
	)
	return info, nil
}
