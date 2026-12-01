// docgen-svc 是 doc-gen 模块的服务化入口（Phase2）。
// 内核与 bidgen CLI 共享同一 Pipeline，仅入口壳不同。
// 提供 HTTP API 供 workflow-svc 和 api-gateway 调用。
//
// 端点：
//
//	POST /api/v1/docgen/generate   { material_dir, rfp_path, options } → { task_id }
//	GET  /api/v1/docgen/tasks/:id  → { status, progress, output_path, issues }
//	POST /api/v1/docgen/assemble   { bid_package_id, format: "word" | "pdf" } -> { download_url, format, output_path } → { download_url }
//	GET  /api/v1/docgen/download/:id  → serves the generated .docx file
//	POST /api/v1/docgen/render        { chapters } → { download_url }  (external integration)
//	POST /api/v1/docgen/learn         { chapters, industry } → { pattern_id, quality_score }
//	GET  /api/v1/docgen/patterns       ?industry=X&rfp_type=Y → { patterns[] }
//	GET  /healthz                  → { status: ok }
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bidwriter/services/doc-gen/internal/analyzer"
	"github.com/bidwriter/services/doc-gen/internal/assembler"
	"github.com/bidwriter/services/doc-gen/internal/auditor"
	"github.com/bidwriter/services/doc-gen/internal/core"
	"github.com/bidwriter/services/doc-gen/internal/generator"
	"github.com/bidwriter/services/doc-gen/internal/illustrator"
	"github.com/bidwriter/services/doc-gen/internal/ingest"
	"github.com/bidwriter/services/doc-gen/internal/learner"
	"github.com/bidwriter/services/doc-gen/internal/llm"
	"github.com/bidwriter/services/doc-gen/internal/pdfexport"
	"github.com/bidwriter/services/doc-gen/internal/planner"
	"github.com/bidwriter/services/doc-gen/internal/safepath"
	"github.com/bidwriter/services/doc-gen/internal/store"
	"github.com/bidwriter/services/doc-gen/internal/taskq"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
)

// TaskRecord 复用 store.TaskRecord 的 JSON 表示。
// 老的 in-memory Task/TaskManager 已删除，状态由 SQLite 持久化，
// 调度由 Asynq 接管（见 internal/taskq）。
type Task = store.TaskRecord

// ---- 服务 ----

type Server struct {
	store        store.Store // 持久化任务状态；其他业务也用同一个 store
	llm          llm.Client
	enqueuer     *taskq.Enqueuer // 可能为 nil（REDIS_ADDR 为空时 dev 模式走 goroutine）
	log          *slog.Logger
	learner      *learner.Learner
	pdfConverter pdfexport.Converter

	// 路径白名单。material_dir / rfp_path 必须落在 readRoots 之内，
	// out_path 必须落在 writeRoot 之内 —— 否则请求方可以让服务读写主机上
	// 的任意路径。
	writeRoot string
	readRoots []string
}

func newServer() (*Server, error) {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	dbPath := os.Getenv("DOCGEN_DB_PATH")
	if dbPath == "" {
		dbPath = "docgen.db"
	}

	st, err := store.NewSQLite(dbPath)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if err := st.Init(context.Background()); err != nil {
		return nil, fmt.Errorf("store init: %w", err)
	}

	// LLM 客户端
	//
	// 默认走本机 MiniMax（Anthropic 兼容协议）：base 指向 MiniMax 的
	// /anthropic 端点，model 用 MiniMax-M3。生产可设 ANTHROPIC_AUTH_TOKEN
	// + ANTHROPIC_BASE_URL 指向任意 Anthropic 兼容网关（包括真 Anthropic
	// 或本地 LLM 代理），ANTHROPIC_MODEL 单独覆盖模型名。
	var client llm.Client
	if key := os.Getenv("ANTHROPIC_AUTH_TOKEN"); key != "" {
		base := os.Getenv("ANTHROPIC_BASE_URL")
		if base == "" {
			base = "https://api.minimaxi.com/anthropic"
		}
		model := os.Getenv("ANTHROPIC_MODEL")
		if model == "" {
			model = "MiniMax-M3"
		}
		client = llm.NewAnthropicClient(key, base, model)
		log.Info("LLM: Anthropic 兼容", "base", base, "model", model)
	} else if key := os.Getenv("LLM_API_KEY"); key != "" {
		base := os.Getenv("LLM_API_BASE")
		if base == "" {
			base = "https://api.openai.com/v1"
		}
		model := os.Getenv("LLM_MODEL")
		if model == "" {
			model = "gpt-4o"
		}
		client = llm.NewDirectClient(key, base, model, "text-embedding-3-small")
		log.Info("LLM: OpenAI 直连", "base", base, "model", model)
	} else {
		client = llm.NoopClient{}
		log.Warn("LLM: noop（未配置）")
	}
	client = llm.NewRetryClient(client, 3, log)

	// PDF converter: prefer explicit PDF_SOFFICE_BIN, fall back to PATH
	// lookup. When neither is available we still start — the assemble
	// handler will return 503 on format=pdf, but word-only callers
	// are unaffected.
	pdfBin := os.Getenv("PDF_SOFFICE_BIN")
	conv := pdfexport.New(pdfBin)
	if conv.Available() {
		log.Info("PDF converter: enabled")
	} else {
		log.Warn("PDF converter: disabled (libreoffice not found); /assemble format=pdf will return 503")
	}

	// 异步任务派发：REDIS_ADDR 非空时走 Asynq + worker；空时 handleGenerate
	// 退化到 in-process goroutine（dev/test 用），重启会丢任务是已知限制。
	redisAddr := os.Getenv("REDIS_ADDR")
	enq := taskq.NewEnqueuer(redisAddr, log)
	if enq != nil {
		log.Info("taskq: Asynq enqueuer ready", "redis", redisAddr)
	} else {
		log.Warn("taskq: REDIS_ADDR empty; /generate will run in-process (no persistence on restart)")
	}

	// 路径白名单：写根默认放在 SQLite 库旁边的 output/ 下；读根默认是系统
	// 临时目录（workflow-svc 用 os.MkdirTemp 落材料，再把路径传过来）。
	writeRoot := os.Getenv("DOCGEN_OUTPUT_DIR")
	if writeRoot == "" {
		writeRoot = filepath.Join(filepath.Dir(dbPath), "output")
	}
	if err := safepath.EnsureDir(writeRoot); err != nil {
		return nil, fmt.Errorf("output dir: %w", err)
	}
	var readRoots []string
	for _, d := range strings.Split(os.Getenv("DOCGEN_INPUT_DIRS"), ",") {
		if d = strings.TrimSpace(d); d != "" {
			readRoots = append(readRoots, d)
		}
	}
	// 系统临时目录始终可读：本进程自己建的临时目录（内联材料落盘处）
	// 就在下面，不能被配置挡掉。
	readRoots = append(readRoots, os.TempDir())
	if len(readRoots) == 1 {
		readRoots = append(readRoots, writeRoot)
	}
	log.Info("path allowlist", "write_root", writeRoot, "read_roots", readRoots)

	return &Server{
		store:        st,
		llm:          client,
		enqueuer:     enq,
		log:          log,
		learner:      learner.New(st, log),
		pdfConverter: conv,
		writeRoot:    writeRoot,
		readRoots:    readRoots,
	}, nil
}

// inlineMaterial 是 workflow-svc 直接传过来的材料内容。
type inlineMaterial struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// resolveInputPaths keeps the caller-supplied read paths inside the
// configured roots.
func (s *Server) resolveInputPaths(materialDir, rfpPath string) (string, string, error) {
	materialDir, err := safepath.ResolveUnderAnyRoot(s.readRoots, materialDir)
	if err != nil {
		return "", "", fmt.Errorf("material_dir: %w", err)
	}
	if rfpPath != "" {
		rfpPath, err = safepath.ResolveUnderAnyRoot(s.readRoots, rfpPath)
		if err != nil {
			return "", "", fmt.Errorf("rfp_path: %w", err)
		}
	}
	return materialDir, rfpPath, nil
}

// resolveOutputPath keeps the output path inside the write root.
func (s *Server) resolveOutputPath(outPath string) (string, error) {
	outPath, err := safepath.ResolveUnderRoot(s.writeRoot, outPath)
	if err != nil {
		return "", fmt.Errorf("out_path: %w", err)
	}
	return outPath, nil
}

// validatePaths keeps every caller-supplied path inside the configured
// roots and returns the resolved absolute paths.
//
// It runs twice: once when the request arrives (so the caller gets a 400
// instead of a task that fails later) and once when the task executes —
// a queued payload may have been enqueued by an older build, or forged
// by anything that can write to Redis.
func (s *Server) validatePaths(materialDir, rfpPath, outPath string) (string, string, string, error) {
	materialDir, rfpPath, err := s.resolveInputPaths(materialDir, rfpPath)
	if err != nil {
		return "", "", "", err
	}
	outPath, err = s.resolveOutputPath(outPath)
	if err != nil {
		return "", "", "", err
	}
	return materialDir, rfpPath, outPath, nil
}

// writeMaterialFiles writes inline materials into a temporary directory
// owned by this process, and returns the directory plus the tender file.
//
// The directory lives under the system temp dir (ephemeral inside a
// container), so workflow-svc and docgen-svc never need to share a
// filesystem — which is what broke the compose deployment.
//
// The kind comes from the caller and ends up in a file name, so it is
// sanitized: a kind of "../../etc/passwd" must not be able to place a
// file outside the directory.
func (s *Server) writeMaterialFiles(materials []inlineMaterial) (string, string, error) {
	dir, err := os.MkdirTemp("", "docgen-materials-")
	if err != nil {
		return "", "", err
	}
	counts := map[string]int{}
	var tenderPath string
	for _, m := range materials {
		kind := sanitizeKind(m.Kind)
		counts[kind]++
		path := filepath.Join(dir, fmt.Sprintf("%s_%d.txt", kind, counts[kind]))
		if err := os.WriteFile(path, []byte(m.Text), 0o600); err != nil {
			return "", "", err
		}
		if m.Kind == "tender" && tenderPath == "" {
			tenderPath = path
		}
	}
	if tenderPath == "" {
		return "", "", errors.New("招标文件 (tender) 必填")
	}
	return dir, tenderPath, nil
}

// sanitizeKind reduces a material kind to something safe to use as a file
// name component.
func sanitizeKind(kind string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(kind) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "material"
	}
	return b.String()
}

func (s *Server) buildPipeline() *core.Pipeline {
	st := s.store
	client := s.llm

	ing := ingest.New(st, client, s.log)
	ana := analyzer.New(client, s.log)
	pln := planner.New(client, s.log)
	gen := generator.New(client, st, s.log)

	mmdcPath := os.Getenv("MMDC_PATH")
	if mmdcPath == "" {
		mmdcPath = "mmdc"
	}
	pythonPath := os.Getenv("PYTHON_PATH")
	if pythonPath == "" {
		pythonPath = "python3"
	}
	ppConfig := os.Getenv("PUPPETEER_CONFIG")

	var renderers []illustrator.Renderer
	renderers = append(renderers, &illustrator.MermaidRenderer{MmdcPath: mmdcPath, PuppeteerConfig: ppConfig, LLM: client})
	renderers = append(renderers, &illustrator.DataChartRenderer{PythonPath: pythonPath, LLM: client})
	renderers = append(renderers, &illustrator.AIImageRenderer{LLM: client})
	renderers = append(renderers, &illustrator.TableRenderer{})

	il := illustrator.New(renderers, &illustrator.Beautifier{})
	aud := auditor.New(s.log)
	asm := assembler.New(s.log)
	lrn := learner.New(st, s.log)
	pln.Learner = lrn

	return &core.Pipeline{
		Ingestor:    ing,
		Analyzer:    ana,
		Planner:     pln,
		Generator:   gen,
		Illustrator: il,
		Auditor:     aud,
		Assembler:   asm,
		Learner:     lrn,
		Log:         s.log,
	}
}

// ---- HTTP 处理器 ----

func (s *Server) handleGenerate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MaterialDir  string           `json:"material_dir"`
		Materials    []inlineMaterial `json:"materials"`
		RFPPath      string           `json:"rfp_path"`
		OutPath      string           `json:"out_path"`
		NoIllustrate bool             `json:"no_illustrate"`
		NoAudit      bool             `json:"no_audit"`
		Concurrency  int              `json:"concurrency"`
		Budget       int              `json:"budget"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error()})
		return
	}
	if req.MaterialDir == "" && len(req.Materials) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "material_dir or materials is required"})
		return
	}

	// 路径白名单：先校验再建任务，避免留下一个永远 pending 的孤儿任务。
	//
	// 未指定 out_path 时落到 <writeRoot>/<task_id>/标书.docx —— 不能沿用
	// core 里的 filepath.Join(material_dir, "标书.docx")，那会把写位置交给
	// 调用方提供的 material_dir。
	task := &store.TaskRecord{
		ID:        uuid.New().String(),
		Status:    "pending",
		StartedAt: time.Now(),
	}
	outPath := req.OutPath
	if outPath == "" {
		outPath = filepath.Join(s.writeRoot, task.ID, "标书.docx")
	}
	var materialDir, rfpPath string
	var err error
	if len(req.Materials) > 0 {
		// 内联材料：workflow-svc 把内容直接传过来（compose 模式下两个服务
		// 是不同容器，/tmp 不共享，传路径过去根本读不到）。由本进程落到
		// 自己的临时目录，路径可信，不需要再过读根校验。
		materialDir, rfpPath, err = s.writeMaterialFiles(req.Materials)
		if err != nil {
			s.log.Error("generate: write materials failed", "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "write materials: " + err.Error()})
			return
		}
	} else {
		materialDir, rfpPath, err = s.resolveInputPaths(req.MaterialDir, req.RFPPath)
		if err != nil {
			s.log.Warn("generate: rejected path", "err", err.Error())
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	outPath, err = s.resolveOutputPath(outPath)
	if err != nil {
		s.log.Warn("generate: rejected out_path", "err", err.Error())
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if err := safepath.EnsureDir(filepath.Dir(outPath)); err != nil {
		s.log.Error("generate: create output dir failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "create output dir: " + err.Error()})
		return
	}

	// 创建任务记录（先落库再派发，避免派发成功但落库失败导致 ghost task）。
	if err := s.store.SaveTask(r.Context(), task); err != nil {
		s.log.Error("generate: save task failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "save task: " + err.Error()})
		return
	}

	payload := taskq.GeneratePayload{
		TaskID:       task.ID,
		MaterialDir:  materialDir,
		RFPPath:      rfpPath,
		OutPath:      outPath,
		NoIllustrate: req.NoIllustrate,
		NoAudit:      req.NoAudit,
		Concurrency:  req.Concurrency,
		Budget:       req.Budget,
	}

	// 优先 Asynq；dev 模式（无 Redis）退化到 in-process goroutine。
	if s.enqueuer != nil && s.enqueuer.Enabled() {
		if _, err := s.enqueuer.EnqueueGenerate(r.Context(), payload); err != nil {
			s.log.Error("generate: enqueue failed", "task_id", task.ID, "err", err)
			// 任务状态置为 failed 让客户端能查到
			failed := *task
			failed.Status = "failed"
			failed.Error = "enqueue: " + err.Error()
			now := time.Now()
			failed.FinishedAt = &now
			_ = s.store.UpdateTask(r.Context(), &failed)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "enqueue: " + err.Error()})
			return
		}
	} else {
		// dev 模式：直接后台跑；任务在重启后会丢
		s.log.Warn("generate: running in-process (no REDIS_ADDR); task will be lost on restart", "task_id", task.ID)
		go s.runTaskLocal(task.ID, payload)
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"task_id": task.ID,
		"status":  task.Status,
	})
}

// RunPipeline 实现 taskq.PipelineRunner 接口，被 Asynq worker 调用。
// 也被 handleGenerate 在 dev 模式（无 Redis）下通过 runTaskLocal 调用。
// 返回的 error 会让 Asynq 决定是否重试（与 MaxRetry 配合）。
func (s *Server) RunPipeline(ctx context.Context, p taskq.GeneratePayload) (*core.PipelineResult, error) {
	return s.runPipeline(ctx, p.TaskID, p)
}

// runTaskLocal 是 dev 模式（REDIS_ADDR 空）下的 fallback：直接同步
// 跑 pipeline，不走 Asynq。重启会丢任务是已知限制。
func (s *Server) runTaskLocal(taskID string, p taskq.GeneratePayload) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	_, _ = s.runPipeline(ctx, taskID, p)
}

// runPipeline 是 handleGenerate / Asynq handler 共同的核心流程。
// 把状态写回 store 的 docgen_tasks 表（持久化），OutputPath 和
// ResultJSON 一并落库，供 /tasks/:id /download/:id /assemble 查询。
func (s *Server) runPipeline(ctx context.Context, taskID string, p taskq.GeneratePayload) (*core.PipelineResult, error) {
	// 标记为 running
	if rec, err := s.store.GetTask(ctx, taskID); err == nil && rec != nil {
		rec.Status = "running"
		_ = s.store.UpdateTask(ctx, rec)
	}

	// 再校验一次：队列里的 payload 可能来自旧版本，或者任何能写 Redis 的
	// 东西都能伪造一个任务。请求入口已经拦过一次，这里是最后一道闸。
	materialDir, rfpPath, outPath, perr := s.validatePaths(p.MaterialDir, p.RFPPath, p.OutPath)
	if perr != nil {
		s.log.Error("runPipeline: rejected path in payload", "task_id", taskID, "err", perr)
		return nil, perr
	}

	pipe := s.buildPipeline()
	opts := &core.GenerateOptions{
		MaterialDir:  materialDir,
		RFPPath:      rfpPath,
		OutPath:      outPath,
		Theme:        core.DefaultTheme(),
		Concurrency:  p.Concurrency,
		TotalBudget:  p.Budget,
		NoIllustrate: p.NoIllustrate,
		NoAudit:      p.NoAudit,
	}
	if opts.Concurrency == 0 {
		opts.Concurrency = 10
	}
	if opts.TotalBudget == 0 {
		opts.TotalBudget = 60000
	}

	result, err := pipe.Run(ctx, opts)
	now := time.Now()

	rec, gerr := s.store.GetTask(ctx, taskID)
	if gerr != nil || rec == nil {
		// 极端情况：记录丢了，至少要把错误打日志
		s.log.Error("runPipeline: cannot load task record", "task_id", taskID, "get_err", gerr)
		if err != nil {
			return nil, err
		}
		return result, nil
	}
	rec.FinishedAt = &now

	if err != nil {
		rec.Status = "failed"
		rec.Error = err.Error()
		_ = s.store.UpdateTask(ctx, rec)
		s.log.Error("task failed", "task_id", taskID, "err", err)
		return nil, err
	}

	rec.Status = "done"
	rec.OutputPath = result.OutputPath
	rec.Issues = len(result.Issues)
	if data, jerr := json.Marshal(result); jerr == nil {
		rec.ResultJSON = data
	} else {
		s.log.Warn("task done but marshal result failed; /assemble will be unavailable", "task_id", taskID, "err", jerr)
	}
	if uerr := s.store.UpdateTask(ctx, rec); uerr != nil {
		s.log.Error("task done but update store failed", "task_id", taskID, "err", uerr)
	}
	s.log.Info("task done", "task_id", taskID, "output", result.OutputPath, "issues", rec.Issues)
	return result, nil
}

func (s *Server) handleTaskStatus(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimPrefix(r.URL.Path, "/api/v1/docgen/tasks/")
	if taskID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "task id required"})
		return
	}
	rec, err := s.store.GetTask(r.Context(), taskID)
	if err != nil {
		s.log.Error("task status: get failed", "task_id", taskID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "get task: " + err.Error()})
		return
	}
	if rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "task not found"})
		return
	}
	// 返回时脱掉 ResultJSON（太大，且 /assemble 不需要走它）；
	// 客户端需要重新组装时调用 /assemble，handler 自己从 store 读。
	out := *rec
	out.ResultJSON = nil
	writeJSON(w, http.StatusOK, &out)
}

// handleLearn accepts a completed bid's result (chapters + metadata)
// and feeds it to the learner, which extracts a reusable BidPattern
// and updates the Prompt Bandit posterior. This is the feedback loop
// that lets the system improve over time.
//
// POST /api/v1/docgen/learn
//
//	{ "chapters": [{"title","content","word_count"}],
//	  "industry": "IT", "rfp_type": "货物", "label": "won" }
func (s *Server) handleLearn(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Chapters []struct {
			Title     string `json:"title"`
			Content   string `json:"content"`
			WordCount int    `json:"word_count"`
		} `json:"chapters"`
		Industry string `json:"industry"`
		RFPType  string `json:"rfp_type"`
		Label    string `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error()})
		return
	}
	if len(req.Chapters) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "chapters is required"})
		return
	}

	// Build a minimal BidPackage from the external data.
	pkg := &core.BidPackage{
		ID:        uuid.New(),
		RFPID:     uuid.New(),
		OutlineID: uuid.New(),
		Label:     req.Label,
		CreatedAt: time.Now(),
	}
	for _, ch := range req.Chapters {
		wc := ch.WordCount
		if wc == 0 {
			wc = len([]rune(ch.Content))
		}
		chapterID := uuid.New()
		pkg.Chapters = append(pkg.Chapters, core.Chapter{
			Spec: core.ChapterSpec{ID: chapterID, Title: ch.Title},
			Content: core.ChapterContent{
				ID:        uuid.New(),
				ChapterID: chapterID,
				Markdown:  ch.Content,
				WordCount: wc,
			},
		})
	}

	// Build a minimal RFPProfile.
	profile := &core.RFPProfile{
		ID:       uuid.New(),
		Industry: req.Industry,
		RFPType:  req.RFPType,
	}

	// Run the learner.
	if err := s.learner.Learn(r.Context(), pkg, profile); err != nil {
		s.log.Error("learn: failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "learn failed: " + err.Error()})
		return
	}

	s.log.Info("learn: pattern saved", "chapters", len(req.Chapters), "quality", pkg.QualityScore)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "learned",
		"quality_score": pkg.QualityScore,
		"pattern_id":    pkg.PatternID,
	})
}

// handlePatterns retrieves historical bid patterns matching the given
// industry/RFP type. workflow-svc's planner can use these as reference
// when generating a new outline.
//
// GET /api/v1/docgen/patterns?industry=X&rfp_type=Y&top_k=5
func (s *Server) handlePatterns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	industry := q.Get("industry")
	rfpType := q.Get("rfp_type")
	topK := 5
	if v := q.Get("top_k"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			topK = n
		}
	}

	patterns, err := s.learner.RetrievePatterns(r.Context(), industry, rfpType, topK)
	if err != nil {
		s.log.Warn("patterns: retrieve failed", "err", err)
		patterns = nil // graceful: return empty list
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"patterns": patterns,
		"count":    len(patterns),
	})
}

// handleRender accepts chapter data from an external source (e.g.
// workflow-svc), renders any mermaid code blocks into images, and
// assembles a richly-formatted .docx. This is the integration point
// between the workflow-svc pipeline and docgen-svc's assembler.
//
// POST /api/v1/docgen/render
//
//	{ "title": "投标文件", "format": "word",
//	  "chapters": [{"title","content","level","sort_order"}] }
func (s *Server) handleRender(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title    string `json:"title"`
		Format   string `json:"format"`
		Chapters []struct {
			Title     string `json:"title"`
			Content   string `json:"content"`
			Level     int    `json:"level"`
			SortOrder int    `json:"sort_order"`
		} `json:"chapters"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error()})
		return
	}
	if len(req.Chapters) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "chapters is required"})
		return
	}
	format := strings.ToLower(req.Format)
	if format == "" {
		format = "word"
	}
	if format != "word" {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "format not supported: " + format})
		return
	}
	if req.Title == "" {
		req.Title = "投标文件"
	}

	// Build a BidPackage from the external chapter data.
	theme := core.DefaultTheme()
	pkg := &core.BidPackage{
		ID:        uuid.New(),
		RFPID:     uuid.New(),
		OutlineID: uuid.New(),
		CreatedAt: time.Now(),
	}

	// Set up renderers for code-block rendering.
	mmdcPath := os.Getenv("MMDC_PATH")
	if mmdcPath == "" {
		mmdcPath = "mmdc"
	}
	pythonPath := os.Getenv("PYTHON_PATH")
	if pythonPath == "" {
		pythonPath = "python3"
	}
	mermaidRenderer := &illustrator.MermaidRenderer{MmdcPath: mmdcPath, LLM: s.llm}
	chartRenderer := &illustrator.DataChartRenderer{PythonPath: pythonPath, LLM: s.llm}

	for idx, ch := range req.Chapters {
		level := ch.Level
		if level == 0 {
			level = 1
		}
		content := ch.Content

		// Extract and render mermaid code blocks.
		content, figs := s.renderFigureBlocks(r.Context(), content, idx, mermaidRenderer, chartRenderer, theme)
		pkg.Figures = append(pkg.Figures, figs...)

		chapterID := uuid.New()
		pkg.Chapters = append(pkg.Chapters, core.Chapter{
			Spec: core.ChapterSpec{
				ID:    chapterID,
				Title: ch.Title,
				Level: level,
				Order: ch.SortOrder,
			},
			Content: core.ChapterContent{
				ID:        uuid.New(),
				ChapterID: chapterID,
				Markdown:  content,
			},
		})
	}

	// Assemble the document.
	outPath := fmt.Sprintf("标书_render_%s.docx", time.Now().Format("20060102_150405"))
	pkg.OutputPath = outPath
	asm := assembler.New(s.log)
	path, err := asm.Assemble(r.Context(), pkg, theme)
	if err != nil {
		s.log.Error("render: assemble failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "assemble failed: " + err.Error()})
		return
	}

	// 同步路径：直接落库一个 "done" 任务，download 端点就能服务它。
	now := time.Now()
	renderTask := &store.TaskRecord{
		ID:         uuid.New().String(),
		Status:     "done",
		OutputPath: path,
		StartedAt:  now,
		FinishedAt: &now,
	}
	if err := s.store.SaveTask(r.Context(), renderTask); err != nil {
		s.log.Error("render: save task failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "save task: " + err.Error()})
		return
	}

	s.log.Info("render: done", "task_id", renderTask.ID, "chapters", len(req.Chapters), "figures", len(pkg.Figures))
	writeJSON(w, http.StatusOK, map[string]any{
		"download_url": "/api/v1/docgen/download/" + renderTask.ID,
		"task_id":      renderTask.ID,
		"chapters":     len(req.Chapters),
		"figures":      len(pkg.Figures),
	})
}

// renderFigureBlocks scans markdown for ```mermaid and ```chart fenced
// code blocks, renders each to PNG via the appropriate renderer, and
// replaces the block with a [!figure:ID caption=...] placeholder that
// the assembler recognises. Rendered illustrations are returned so the
// caller can attach them to the BidPackage.
func (s *Server) renderFigureBlocks(ctx context.Context, md string, chapterIdx int, mr *illustrator.MermaidRenderer, cr *illustrator.DataChartRenderer, theme *core.Theme) (string, []core.Illustration) {
	var figs []core.Illustration
	lines := strings.Split(md, "\n")
	var out strings.Builder
	i := 0
	figCount := 0
	for i < len(lines) {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		isMermaid := trimmed == "```mermaid" || strings.HasPrefix(trimmed, "```mermaid")
		isChart := trimmed == "```chart" || strings.HasPrefix(trimmed, "```chart")
		if isMermaid || isChart {
			// Collect code block content.
			var codeLines []string
			i++
			for i < len(lines) && strings.TrimSpace(lines[i]) != "```" {
				codeLines = append(codeLines, lines[i])
				i++
			}
			i++ // skip closing ```

			source := strings.Join(codeLines, "\n")
			figCount++
			caption := fmt.Sprintf("图%d-%d", chapterIdx+1, figCount)
			specID := uuid.New()

			var spec core.FigureSpec
			var ill *core.Illustration
			var err error
			if isMermaid {
				spec = core.FigureSpec{ID: specID, Type: core.FigureMermaid, Source: source, Caption: caption}
				ill, err = mr.Render(ctx, spec, theme)
			} else {
				spec = core.FigureSpec{ID: specID, Type: core.FigureDataChart, Source: source, Caption: caption}
				ill, err = cr.Render(ctx, spec, theme)
			}
			if err != nil {
				s.log.Warn("render: figure failed, using placeholder", "type", spec.Type, "err", err)
				ill = &core.Illustration{
					ID:            uuid.New(),
					SpecID:        specID,
					Status:        "placeholder",
					FallbackChain: "render_failed->placeholder",
				}
			} else {
				ill.SpecID = specID
			}
			figs = append(figs, *ill)
			// Replace code block with figure placeholder.
			out.WriteString(fmt.Sprintf("[!figure:%s caption=%s]\n", specID.String(), caption))
			continue
		}
		out.WriteString(line)
		if i < len(lines)-1 {
			out.WriteString("\n")
		}
		i++
	}
	return out.String(), figs
}

// handleDownload serves the output file of a completed task.
// The path parameter is a task ID (UUID), not a filesystem path, so
// there is no path-traversal risk - we look up the task and serve
// whatever OutputPath it recorded.
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimPrefix(r.URL.Path, "/api/v1/docgen/download/")
	if taskID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "task id required"})
		return
	}
	rec, err := s.store.GetTask(r.Context(), taskID)
	if err != nil {
		s.log.Error("download: get failed", "task_id", taskID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "get task: " + err.Error()})
		return
	}
	if rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "task not found: " + taskID})
		return
	}
	if rec.OutputPath == "" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "task has no output file", "status": rec.Status})
		return
	}
	// 记录里的输出路径也必须在写根之内：老记录可能是在没有白名单的时候
	// 写进去的，ServeFile 会老老实实地把那个文件吐出来。
	outPath, err := safepath.ResolveUnderRoot(s.writeRoot, rec.OutputPath)
	if err != nil {
		s.log.Warn("download: rejected output path", "task_id", taskID, "err", err)
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "output file is outside the allowed directory"})
		return
	}
	rec.OutputPath = outPath
	s.log.Info("download", "task_id", taskID, "path", rec.OutputPath)
	// Pick the right Content-Type so curl / browsers / the web client
	// open the file with the correct handler. http.ServeFile does its
	// own MIME detection but only from the file's first 512 bytes; for
	// .pdf / .docx that is usually enough, but explicitly setting it
	// here keeps the contract obvious for new clients.
	if strings.HasSuffix(strings.ToLower(rec.OutputPath), ".pdf") {
		w.Header().Set("Content-Type", "application/pdf")
	} else if strings.HasSuffix(strings.ToLower(rec.OutputPath), ".docx") {
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
	}
	http.ServeFile(w, r, rec.OutputPath)
}

// handleAssemble 重新组装一个已完成任务的标书包为指定格式文档。
// 目前支持 word(.docx)；pdf 需 LibreOffice headless，暂未实现(501)。
func (s *Server) handleAssemble(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID       string `json:"task_id"`
		BidPackageID string `json:"bid_package_id"`
		Format       string `json:"format"` // word (default) | pdf
		OutPath      string `json:"out_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error()})
		return
	}

	// 解析任务：优先 task_id，回退 bid_package_id。
	id := req.TaskID
	if id == "" {
		id = req.BidPackageID
	}
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "task_id or bid_package_id is required"})
		return
	}
	rec, err := s.store.GetTask(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "get task: " + err.Error()})
		return
	}
	if rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "task not found: " + id})
		return
	}
	if rec.Status != "done" || !rec.HasResult() {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "task not ready for assemble", "status": rec.Status})
		return
	}
	result, err := rec.DecodeResult()
	if err != nil || result == nil || result.Package == nil {
		s.log.Error("assemble: decode result failed", "task_id", id, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "decode task result: " + errString(err)})
		return
	}

	format := strings.ToLower(req.Format)
	if format == "" {
		format = "word"
	}
	if format != "word" && format != "pdf" {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "format not supported: " + format + " (only 'word' or 'pdf')"})
		return
	}

	// DOCX path: assemble directly into the target file. We always go
	// through Word first because the source BidPackage is rich with
	// ooxml-only structures (numbering, custom styles) that would
	// be lossy to skip.
	docxPath, err := safepath.ResolveUnderRoot(s.writeRoot, req.OutPath)
	if err != nil {
		s.log.Warn("assemble: rejected out_path", "err", err.Error())
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if err := safepath.EnsureDir(filepath.Dir(docxPath)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "create output dir: " + err.Error()})
		return
	}
	if docxPath == "" {
		docxPath = fmt.Sprintf("标书_%s.docx", time.Now().Format("20060102_150405"))
	}
	if !strings.HasSuffix(strings.ToLower(docxPath), ".docx") {
		docxPath += ".docx"
	}
	pkg := result.Package
	pkg.OutputPath = docxPath

	asm := assembler.New(s.log)
	if _, err := asm.Assemble(r.Context(), pkg, core.DefaultTheme()); err != nil {
		s.log.Error("assemble failed", "task_id", id, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "assemble failed: " + err.Error()})
		return
	}
	s.log.Info("assemble done", "task_id", id, "output", docxPath)

	finalPath := docxPath
	if format == "pdf" {
		if s.pdfConverter == nil || !s.pdfConverter.Available() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error":     "pdf conversion not available on this host; install libreoffice (soffice) or set PDF_SOFFICE_BIN",
				"hint":      "apt-get install -y libreoffice",
				"word_path": docxPath,
				"task_id":   id,
			})
			return
		}
		pdfPath := strings.TrimSuffix(docxPath, filepathExt(docxPath)) + ".pdf"
		if err := s.pdfConverter.ConvertFile(r.Context(), docxPath, pdfPath); err != nil {
			s.log.Error("pdf convert failed", "task_id", id, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "pdf conversion failed: " + err.Error(), "word_path": docxPath, "task_id": id})
			return
		}
		finalPath = pdfPath
		s.log.Info("pdf converted", "task_id", id, "output", pdfPath)
	}

	// Store the assembled (or converted) path so the download
	// endpoint serves the right file regardless of format.
	rec.OutputPath = finalPath
	_ = s.store.UpdateTask(r.Context(), rec)
	writeJSON(w, http.StatusOK, map[string]any{
		"download_url": "/api/v1/docgen/download/" + id,
		"format":       format,
		"task_id":      id,
		"output_path":  finalPath,
	})
}

// filepathExt returns the lowercase file extension (including the
// leading dot), or empty string when there is none. Tiny shim so we
// don't pull in path/filepath for one call.
func filepathExt(p string) string {
	i := strings.LastIndex(p, ".")
	if i < 0 || i == len(p)-1 {
		return ""
	}
	return strings.ToLower(p[i:])
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// errString 把 error 转字符串，nil 时返回空串；用于把 error 拼到响应体。
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// envInt 解析整型环境变量；空 / 解析失败时返回 def。
func envInt(name string, def int) int {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// ---- main ----

func main() {
	srv, err := newServer()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/docgen/generate", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.handleGenerate(w, r)
	})
	mux.HandleFunc("/api/v1/docgen/tasks/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.handleTaskStatus(w, r)
	})
	mux.HandleFunc("/api/v1/docgen/learn", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.handleLearn(w, r)
	})
	mux.HandleFunc("/api/v1/docgen/patterns", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.handlePatterns(w, r)
	})
	mux.HandleFunc("/api/v1/docgen/render", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.handleRender(w, r)
	})
	mux.HandleFunc("/api/v1/docgen/download/", func(w http.ResponseWriter, r *http.Request) {
		srv.handleDownload(w, r)
	})
	mux.HandleFunc("/api/v1/docgen/assemble", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.handleAssemble(w, r)
	})
	mux.HandleFunc("/healthz", srv.handleHealthz)

	addr := os.Getenv("HTTP_ADDR")
	if addr == "" {
		addr = ":8090"
	}

	httpSrv := &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// 启动 Asynq worker server（如已配置 REDIS_ADDR）。它和 HTTP server
	// 并行运行；任何一方报错都会让 main 退出。
	redisAddr := os.Getenv("REDIS_ADDR")
	concurrency := envInt("ASYNQ_CONCURRENCY", 4)
	workerErr := make(chan error, 1)
	if redisAddr != "" {
		asynqSrv := asynq.NewServer(
			asynq.RedisClientOpt{Addr: redisAddr},
			asynq.Config{
				Concurrency: concurrency,
				Queues:      map[string]int{taskq.QueueDocgen: concurrency},
				ErrorHandler: asynq.ErrorHandlerFunc(func(ctx context.Context, t *asynq.Task, err error) {
					srv.log.Error("asynq: task error",
						slog.String("type", t.Type()),
						slog.Any("err", err),
					)
				}),
				Logger: taskq.NewAsynqLogger(srv.log),
			},
		)
		go func() {
			srv.log.Info("asynq: worker started", slog.String("queue", taskq.QueueDocgen), slog.Int("concurrency", concurrency))
			mux := taskq.Mux(srv, srv.log)
			if err := asynqSrv.Run(mux); err != nil {
				workerErr <- fmt.Errorf("asynq worker: %w", err)
			}
		}()
	} else {
		srv.log.Warn("asynq: REDIS_ADDR empty; worker not started, /generate runs in-process")
	}

	serverErr := make(chan error, 1)
	go func() {
		srv.log.Info("docgen-svc listening", "addr", addr)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			serverErr <- err
		}
	}()

	select {
	case err := <-serverErr:
		srv.log.Error("server error", "err", err)
		os.Exit(1)
	case err := <-workerErr:
		srv.log.Error("worker error", "err", err)
		os.Exit(1)
	case <-ctx.Done():
		srv.log.Info("shutdown signal received")
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	httpSrv.Shutdown(shutdownCtx)
	srv.store.Close()
	srv.log.Info("shutdown complete")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
