package taskq

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/bidwriter/services/doc-gen/internal/core"
	"github.com/hibiken/asynq"
)

// PipelineRunner 抽象"如何运行一条 Pipeline"。
// docgen-svc 的 Server 实现了此接口；测试时可注入 mock。
type PipelineRunner interface {
	RunPipeline(ctx context.Context, p GeneratePayload) (*core.PipelineResult, error)
}

// NewServer 构造 Asynq worker server。
//
// concurrency 决定同时处理几个 generate 任务；redisAddr 为空时返回 nil
// （dev/test 用 noop 模式）。queueName 留空时使用 QueueDocgen 默认值。
func NewServer(redisAddr string, concurrency int, runner PipelineRunner, log *slog.Logger) (*asynq.Server, error) {
	if redisAddr == "" {
		return nil, nil
	}
	if runner == nil {
		return nil, fmt.Errorf("taskq: PipelineRunner is nil")
	}
	srv := asynq.NewServer(
		asynq.RedisClientOpt{Addr: redisAddr},
		asynq.Config{
			Concurrency: concurrency,
			Queues:      map[string]int{QueueDocgen: concurrency},
			ErrorHandler: asynq.ErrorHandlerFunc(func(ctx context.Context, t *asynq.Task, err error) {
				log.Error("taskq: task error",
					"type", t.Type(),
					"payload", string(t.Payload()),
					"err", err,
				)
			}),
			Logger: NewAsynqLogger(log),
		},
	)
	// bind handler
	_ = srv // server 由调用方 Serve()，handler 通过 mux 注册
	return srv, nil
}

// Mux 返回注册了 docgen 任务 handler 的 ServeMux。
// 与 NewServer 拆开便于单测时单独测试 handler。
func Mux(runner PipelineRunner, log *slog.Logger) *asynq.ServeMux {
	mux := asynq.NewServeMux()
	mux.HandleFunc(TypeGenerate, func(ctx context.Context, t *asynq.Task) error {
		return handleGenerate(ctx, t, runner, log)
	})
	return mux
}

func handleGenerate(ctx context.Context, t *asynq.Task, runner PipelineRunner, log *slog.Logger) error {
	var p GeneratePayload
	if err := json.Unmarshal(t.Payload(), &p); err != nil {
		// 载荷损坏，重试无意义：用 SkipRetry 包一下让 Asynq 跳过重试，
		// 直接归档到死信队列。
		return fmt.Errorf("unmarshal payload: %w: %w", err, asynq.SkipRetry)
	}
	log.Info("taskq: handle generate", "task_id", p.TaskID)
	result, err := runner.RunPipeline(ctx, p)
	if err != nil {
		log.Error("taskq: run pipeline failed", "task_id", p.TaskID, "err", err)
		return err
	}
	// 任务成功完成，handler 返回 nil；调用方（docgen-svc）已把 result
	// 写进 store，因此这里只负责 ack。
	_ = result
	return nil
}

// AsynqLogger 把 *slog.Logger 适配成 asynq.Logger，供 main 包在
// asynq.Config 里设置 Logger 字段。
type AsynqLogger struct{ log *slog.Logger }

// NewAsynqLogger 构造适配器。
func NewAsynqLogger(log *slog.Logger) AsynqLogger { return AsynqLogger{log: log} }

func (l AsynqLogger) Debug(args ...any) { l.log.Debug(fmt.Sprint(args...)) }
func (l AsynqLogger) Info(args ...any)  { l.log.Info(fmt.Sprint(args...)) }
func (l AsynqLogger) Warn(args ...any)  { l.log.Warn(fmt.Sprint(args...)) }
func (l AsynqLogger) Error(args ...any) { l.log.Error(fmt.Sprint(args...)) }
func (l AsynqLogger) Fatal(args ...any) { l.log.Error("[fatal] " + fmt.Sprint(args...)) }

// Stop 是优雅关闭的辅助函数（不阻塞；调用方持有 server 自己用 Shutdown）。
func Stop(srv *asynq.Server) {
	if srv == nil {
		return
	}
	srv.Shutdown()
}

// AsynqStartTime 暴露 asynq.Server 的内部启动时间，仅用于测试。
// 由于 asynq.Server 没有公开方法，这里用一个 sentinel 防止无引用编译错误。
var _ = time.Now
