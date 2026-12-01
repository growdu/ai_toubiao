package taskq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bidwriter/services/doc-gen/internal/core"
	"github.com/hibiken/asynq"
)

// mockRunner 满足 PipelineRunner 接口；调用次数、payload、错误都可断言。
type mockRunner struct {
	calls   atomic.Int32
	payload GeneratePayload
	err     error
	result  *core.PipelineResult
}

func (m *mockRunner) RunPipeline(_ context.Context, p GeneratePayload) (*core.PipelineResult, error) {
	m.calls.Add(1)
	m.payload = p
	return m.result, m.err
}

func newTestLogger() (*slog.Logger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	h := slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	return slog.New(h), buf
}

// ---------- Enqueuer / lifecycle ----------

func TestNewEnqueuer_NilWhenRedisEmpty(t *testing.T) {
	log, _ := newTestLogger()
	if e := NewEnqueuer("", log); e != nil {
		t.Fatalf("expected nil enqueuer for empty redis addr, got %+v", e)
	}
}

func TestEnqueuer_EnabledAndClose(t *testing.T) {
	log, _ := newTestLogger()

	var nilE *Enqueuer
	if nilE.Enabled() {
		t.Fatal("nil enqueuer must report Enabled()==false")
	}
	if err := nilE.Close(); err != nil {
		t.Fatalf("nil enqueuer Close should be a no-op, got %v", err)
	}

	e := NewEnqueuer("", log) // also nil
	if e != nil {
		t.Fatal("expected nil")
	}
	if e.Enabled() {
		t.Fatal("empty-redis enqueuer must not be enabled")
	}
	if err := e.Close(); err != nil {
		t.Fatalf("empty-redis enqueuer Close should be a no-op, got %v", err)
	}
}

func TestEnqueuer_EnqueueGenerate_NilEnqueuer(t *testing.T) {
	var e *Enqueuer
	_, err := e.EnqueueGenerate(context.Background(), GeneratePayload{TaskID: "t-1"})
	if err == nil {
		t.Fatal("expected error when enqueuer is nil")
	}
	if !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("expected 'not configured' error, got %v", err)
	}
}

// ---------- Payload round-trip ----------

func TestGeneratePayload_RoundTrip(t *testing.T) {
	// Asynq 走 JSON marshal/unmarshal，把 GeneratePayload 跑一遍确保字段
	// 不丢、不变形（字段顺序、空字符串、零值都要保留）。
	orig := GeneratePayload{
		TaskID:       "uuid-1",
		MaterialDir:  "/var/data",
		RFPPath:      "/var/data/rfp.pdf",
		OutPath:      "",
		NoIllustrate: true,
		NoAudit:      false,
		Concurrency:  7,
		Budget:       12345,
	}
	body, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got GeneratePayload
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got != orig {
		t.Fatalf("payload round-trip mismatch:\n got=%+v\nwant=%+v", got, orig)
	}
}

// ---------- handleGenerate ----------

func TestHandleGenerate_Success(t *testing.T) {
	runner := &mockRunner{
		result: &core.PipelineResult{OutputPath: "/tmp/x.docx"},
	}
	log, _ := newTestLogger()

	body, _ := json.Marshal(GeneratePayload{TaskID: "t-ok", MaterialDir: "/data"})
	task := asynq.NewTask(TypeGenerate, body)

	if err := handleGenerate(context.Background(), task, runner, log); err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if runner.calls.Load() != 1 {
		t.Fatalf("expected 1 runner call, got %d", runner.calls.Load())
	}
	if runner.payload.TaskID != "t-ok" {
		t.Fatalf("payload.TaskID not propagated: %+v", runner.payload)
	}
}

func TestHandleGenerate_RunnerErrorPropagates(t *testing.T) {
	wantErr := errors.New("pipeline boom")
	runner := &mockRunner{err: wantErr}
	log, _ := newTestLogger()

	body, _ := json.Marshal(GeneratePayload{TaskID: "t-fail"})
	task := asynq.NewTask(TypeGenerate, body)

	err := handleGenerate(context.Background(), task, runner, log)
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected wrapped %v, got %v", wantErr, err)
	}
}

func TestHandleGenerate_BadJSON_WrapsSkipRetry(t *testing.T) {
	runner := &mockRunner{}
	log, _ := newTestLogger()

	// 非 JSON 负载应直接归到死信队列，不能再去打 runner。
	task := asynq.NewTask(TypeGenerate, []byte("not-json{{{"))

	err := handleGenerate(context.Background(), task, runner, log)
	if err == nil {
		t.Fatal("expected error for malformed payload")
	}
	if !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("expected error to wrap asynq.SkipRetry, got %v", err)
	}
	if runner.calls.Load() != 0 {
		t.Fatalf("runner must not be invoked on bad payload, got %d calls", runner.calls.Load())
	}
}

// ---------- Mux ----------

func TestMux_HandlerRegisteredForGenerate(t *testing.T) {
	runner := &mockRunner{result: &core.PipelineResult{}}
	log, _ := newTestLogger()
	mux := Mux(runner, log)
	if mux == nil {
		t.Fatal("Mux returned nil")
	}
	// Mux 内部注册由 asynq 维护，外部只能通过 HandleFunc 的注册路径做
	// 行为校验（上面的 handleGenerate 测试覆盖了），这里只断言非空。
}

// ---------- AsynqLogger adapter ----------

func TestAsynqLogger_DispatchesToSlog(t *testing.T) {
	log, buf := newTestLogger()
	adapter := NewAsynqLogger(log)

	adapter.Debug("d-msg", "k", "v")
	adapter.Info("i-msg")
	adapter.Warn("w-msg")
	adapter.Error("e-msg")
	adapter.Fatal("f-msg")

	out := buf.String()
	for _, want := range []string{"d-msg", "i-msg", "w-msg", "e-msg", "[fatal] f-msg"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in log output, got:\n%s", want, out)
		}
	}
}

func TestAsynqLogger_NewWithNilLogger_DoesNotPanic(t *testing.T) {
	// NewAsynqLogger(nil) 不 panic；调用方法时是否 panic 由调用方约定。
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("NewAsynqLogger(nil) must not panic, got %v", r)
		}
	}()
	_ = NewAsynqLogger(nil)
}

// ---------- NewServer / Stop ----------

func TestNewServer_NilWhenRedisEmpty(t *testing.T) {
	log, _ := newTestLogger()
	runner := &mockRunner{}
	srv, err := NewServer("", 1, runner, log)
	if err != nil {
		t.Fatalf("expected nil error for empty redis, got %v", err)
	}
	if srv != nil {
		t.Fatalf("expected nil server for empty redis, got %+v", srv)
	}
}

func TestNewServer_NilRunnerRejected(t *testing.T) {
	log, _ := newTestLogger()
	_, err := NewServer("127.0.0.1:6379", 1, nil, log)
	if err == nil {
		t.Fatal("expected error when runner is nil")
	}
	if !strings.Contains(err.Error(), "PipelineRunner") {
		t.Fatalf("expected PipelineRunner error, got %v", err)
	}
}

func TestStop_NilSafe(t *testing.T) {
	// Stop(nil) 必须不 panic（main 在 dev 模式会持 nil 调用它）。
	var srv *asynq.Server
	Stop(srv) // should be a no-op
}

// 静默未使用导入警告（io 在 slog text handler 间接需要）。
var _ = io.Discard
