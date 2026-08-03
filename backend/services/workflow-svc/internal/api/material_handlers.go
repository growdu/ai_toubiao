package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bidwriter/shared/pkg/httperr"
	"github.com/bidwriter/shared/pkg/logger"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MaterialHandlers 提供多类别材料 (bid_materials) 的 CRUD + 解析入口。
//
// 设计要点：
//   - 5 类材料分别存储：boq/contract/spec/feasibility/tender（+ other）
//   - 每条材料可重复上传（按 kind 维度聚合展示）
//   - 解析（POST /parse）会按材料类别并行调用 router-svc，得到每类的
//     结构化字段，最终合并写入 bid_jobs.parse_result.parsed_by_kind
//   - 旧的"单段 material_text"字段在 parse_result.material_text 里保留
//     用于向后兼容（旧调用方解析器与现有导出链路）
type MaterialHandlers struct {
	Pool      *pgxpool.Pool
	Log       *slog.Logger
	RouterURL string
	DocgenURL string // 可选；为空时 /generate-full-bid 返回 503
}

// MaterialOut 是前端可见的材料 JSON 形状。
type MaterialOut struct {
	ID          string `json:"id"`
	BidJobID    string `json:"bid_job_id"`
	Kind        string `json:"kind"`        // boq/contract/spec/feasibility/tender/other
	SourceType  string `json:"source_type"` // text/file
	ContentText string `json:"content_text"`
	FileName    string `json:"file_name,omitempty"`
	FileMime    string `json:"file_mime,omitempty"`
	FileSize    int64  `json:"file_size,omitempty"`
	FileHash    string `json:"file_hash,omitempty"`
	Note        string `json:"note,omitempty"`
	Status      string `json:"status"`
	Version     int    `json:"version"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// validMaterialKinds 允许的类别（白名单，避免越权写入）
var validMaterialKinds = map[string]bool{
	"boq": true, "contract": true, "spec": true,
	"feasibility": true, "tender": true, "other": true,
}

// MaterialRoutes 把材料相关端点挂到 /bids/{id} 之下。
// 调用方负责确保 h.Pool 非 nil。
func (h *MaterialHandlers) MaterialRoutes(r chi.Router) {
	r.Route("/materials", func(r chi.Router) {
		r.Get("/", h.listMaterials)
		r.Post("/", h.createMaterial)
		r.Route("/{materialId}", func(r chi.Router) {
			r.Get("/", h.getMaterial)
			r.Put("/", h.updateMaterial)
			r.Delete("/", h.deleteMaterial)
		})
	})
	// 单独暴露 summary 与 parse 端点（不挂在 /materials 之下，避免路径冲突）
	r.Get("/materials/summary", h.summaryMaterials)
	r.Post("/parse-materials", h.parseMaterialMulti)
	// 整篇生成（备选路径）：把材料交给 docgen-svc 跑端到端 Pipeline
	r.Post("/generate-full-bid", h.generateFullBid)
}

// bidJobIDFromWorkflow 复用了 ChapterHandlers 的同名方法；这里再写一份以避免耦合。
func (h *MaterialHandlers) bidJobIDFromWorkflow(ctx context.Context, workflowID uuid.UUID) (uuid.UUID, error) {
	var bidJobID uuid.UUID
	err := h.Pool.QueryRow(ctx,
		`SELECT id FROM bid_jobs WHERE workflow_id = $1 LIMIT 1`, workflowID).Scan(&bidJobID)
	return bidJobID, err
}

// bidJobTenantFromWorkflow 取 bid_job 关联的 tenant_id（用于写入隔离校验）。
func (h *MaterialHandlers) bidJobTenantFromWorkflow(ctx context.Context, workflowID uuid.UUID) (uuid.UUID, error) {
	var tenantID uuid.UUID
	err := h.Pool.QueryRow(ctx, `
		SELECT bj.tenant_id FROM bid_jobs bj
		WHERE bj.workflow_id = $1 LIMIT 1`, workflowID).Scan(&tenantID)
	return tenantID, err
}

// scanMaterial 把 pgx 行映射为 MaterialOut。
func scanMaterial(row pgx.Row) (MaterialOut, error) {
	var m MaterialOut
	var fileName, fileMime, fileHash *string
	var fileSize *int64
	err := row.Scan(
		&m.ID, &m.BidJobID, &m.Kind, &m.SourceType, &m.ContentText,
		&fileName, &fileMime, &fileSize, &fileHash,
		&m.Note, &m.Status, &m.Version, &m.CreatedAt, &m.UpdatedAt,
	)
	if err != nil {
		return m, err
	}
	if fileName != nil {
		m.FileName = *fileName
	}
	if fileMime != nil {
		m.FileMime = *fileMime
	}
	if fileSize != nil {
		m.FileSize = *fileSize
	}
	if fileHash != nil {
		m.FileHash = *fileHash
	}
	return m, nil
}

const materialSelectCols = `id, bid_job_id, kind, source_type, content_text,
	COALESCE(file_name, ''), COALESCE(file_mime, ''), file_size, COALESCE(file_hash, ''),
	COALESCE(note, ''), status, version,
	TO_CHAR(created_at, 'YYYY-MM-DD"T"HH24:MI:SSOF'),
	TO_CHAR(updated_at, 'YYYY-MM-DD"T"HH24:MI:SSOF')`

// listMaterials GET /bids/{id}/materials
// 支持 ?kind=boq 等过滤。返回当前 bid_job 的全部未删除材料。
func (h *MaterialHandlers) listMaterials(w http.ResponseWriter, r *http.Request) {
	rid := logger.RequestIDFrom(r.Context())
	wfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httperr.InvalidInput(w, rid, "invalid workflow id", nil)
		return
	}
	bidJobID, err := h.bidJobIDFromWorkflow(r.Context(), wfID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{}})
		return
	}

	q := `SELECT ` + materialSelectCols + ` FROM bid_materials WHERE bid_job_id = $1 AND deleted_at IS NULL`
	args := []any{bidJobID}
	if k := r.URL.Query().Get("kind"); k != "" {
		if !validMaterialKinds[k] {
			httperr.InvalidInput(w, rid, "invalid kind: "+k, nil)
			return
		}
		q += ` AND kind = $2`
		args = append(args, k)
	}
	q += ` ORDER BY created_at DESC`

	rows, err := h.Pool.Query(r.Context(), q, args...)
	if err != nil {
		h.Log.Error("listMaterials", slog.String("err", err.Error()))
		httperr.InternalError(w, rid)
		return
	}
	defer rows.Close()

	out := []MaterialOut{}
	for rows.Next() {
		m, err := scanMaterial(rows)
		if err != nil {
			httperr.InternalError(w, rid)
			return
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": out,
		"meta": map[string]any{"count": len(out)},
	})
}

// createMaterialRequest 是 POST /materials 的请求体。
type createMaterialRequest struct {
	Kind        string `json:"kind"`         // 必填
	SourceType  string `json:"source_type"`  // 可选，默认 text
	ContentText string `json:"content_text"` // 必填
	FileName    string `json:"file_name,omitempty"`
	FileMime    string `json:"file_mime,omitempty"`
	FileSize    int64  `json:"file_size,omitempty"`
	FileHash    string `json:"file_hash,omitempty"`
	Note        string `json:"note,omitempty"`
}

// createMaterial POST /bids/{id}/materials
func (h *MaterialHandlers) createMaterial(w http.ResponseWriter, r *http.Request) {
	rid := logger.RequestIDFrom(r.Context())
	wfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httperr.InvalidInput(w, rid, "invalid workflow id", nil)
		return
	}
	bidJobID, err := h.bidJobIDFromWorkflow(r.Context(), wfID)
	if err != nil {
		httperr.NotFound(w, rid, "bid_job")
		return
	}
	var req createMaterialRequest
	if err := readJSON(r.Body, &req); err != nil {
		httperr.InvalidInput(w, rid, "invalid JSON", nil)
		return
	}
	if !validMaterialKinds[req.Kind] {
		httperr.InvalidInput(w, rid, "kind must be one of: boq/contract/spec/feasibility/tender/other", nil)
		return
	}
	if strings.TrimSpace(req.ContentText) == "" {
		httperr.InvalidInput(w, rid, "content_text 不能为空", nil)
		return
	}
	if req.SourceType == "" {
		req.SourceType = "text"
	}
	if req.SourceType != "text" && req.SourceType != "file" {
		httperr.InvalidInput(w, rid, "source_type must be text or file", nil)
		return
	}
	tenantID, err := h.bidJobTenantFromWorkflow(r.Context(), wfID)
	if err != nil {
		httperr.NotFound(w, rid, "bid_job")
		return
	}
	materialID := uuid.New()
	var actorArg any
	if uid := r.Header.Get("X-User-ID"); uid != "" {
		if u, err := uuid.Parse(uid); err == nil {
			actorArg = u
		}
	}

	var fileName, fileMime, fileHash any
	if req.FileName != "" {
		fileName = req.FileName
	}
	if req.FileMime != "" {
		fileMime = req.FileMime
	}
	if req.FileHash != "" {
		fileHash = req.FileHash
	}
	var fileSize any
	if req.FileSize > 0 {
		fileSize = req.FileSize
	}

	if _, err := h.Pool.Exec(r.Context(), `
		INSERT INTO bid_materials
			(id, tenant_id, bid_job_id, kind, source_type, content_text,
			 file_name, file_mime, file_size, file_hash, note, uploaded_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		materialID, tenantID, bidJobID,
		req.Kind, req.SourceType, req.ContentText,
		fileName, fileMime, fileSize, fileHash, req.Note, actorArg,
	); err != nil {
		h.Log.Error("createMaterial insert", slog.String("err", err.Error()))
		httperr.InternalError(w, rid)
		return
	}

	// 触发 bid_jobs.updated_at
	_, _ = h.Pool.Exec(r.Context(),
		`UPDATE bid_jobs SET updated_at = NOW() WHERE id = $1`, bidJobID)

	row := h.Pool.QueryRow(r.Context(),
		`SELECT `+materialSelectCols+` FROM bid_materials WHERE id = $1`, materialID)
	m, err := scanMaterial(row)
	if err != nil {
		h.Log.Error("createMaterial readback", slog.String("err", err.Error()))
		httperr.InternalError(w, rid)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": m})
}

// getMaterial GET /bids/{id}/materials/{materialId}
func (h *MaterialHandlers) getMaterial(w http.ResponseWriter, r *http.Request) {
	rid := logger.RequestIDFrom(r.Context())
	wfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httperr.InvalidInput(w, rid, "invalid workflow id", nil)
		return
	}
	materialID, err := uuid.Parse(chi.URLParam(r, "materialId"))
	if err != nil {
		httperr.InvalidInput(w, rid, "invalid material id", nil)
		return
	}
	bidJobID, err := h.bidJobIDFromWorkflow(r.Context(), wfID)
	if err != nil {
		httperr.NotFound(w, rid, "bid_job")
		return
	}
	row := h.Pool.QueryRow(r.Context(),
		`SELECT `+materialSelectCols+` FROM bid_materials WHERE id = $1 AND bid_job_id = $2 AND deleted_at IS NULL`,
		materialID, bidJobID)
	m, err := scanMaterial(row)
	if errors.Is(err, pgx.ErrNoRows) {
		httperr.NotFound(w, rid, "material")
		return
	}
	if err != nil {
		httperr.InternalError(w, rid)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": m})
}

// updateMaterialRequest 是 PUT /materials/{id} 的请求体。
type updateMaterialRequest struct {
	ContentText *string `json:"content_text,omitempty"`
	Note        *string `json:"note,omitempty"`
	Status      *string `json:"status,omitempty"`
}

// updateMaterial PUT /bids/{id}/materials/{materialId}
// 允许编辑 content_text / note / status（partial update）。
func (h *MaterialHandlers) updateMaterial(w http.ResponseWriter, r *http.Request) {
	rid := logger.RequestIDFrom(r.Context())
	wfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httperr.InvalidInput(w, rid, "invalid workflow id", nil)
		return
	}
	materialID, err := uuid.Parse(chi.URLParam(r, "materialId"))
	if err != nil {
		httperr.InvalidInput(w, rid, "invalid material id", nil)
		return
	}
	bidJobID, err := h.bidJobIDFromWorkflow(r.Context(), wfID)
	if err != nil {
		httperr.NotFound(w, rid, "bid_job")
		return
	}
	var req updateMaterialRequest
	if err := readJSON(r.Body, &req); err != nil {
		httperr.InvalidInput(w, rid, "invalid JSON", nil)
		return
	}
	if req.ContentText == nil && req.Note == nil && req.Status == nil {
		httperr.InvalidInput(w, rid, "no fields to update", nil)
		return
	}

	sets := []string{"version = version + 1"}
	args := []any{materialID, bidJobID}
	idx := 3
	if req.ContentText != nil {
		sets = append(sets, "content_text = $"+strconv.Itoa(idx))
		args = append(args, *req.ContentText)
		idx++
	}
	if req.Note != nil {
		sets = append(sets, "note = $"+strconv.Itoa(idx))
		args = append(args, *req.Note)
		idx++
	}
	if req.Status != nil {
		if *req.Status != "ready" && *req.Status != "parsed" && *req.Status != "failed" {
			httperr.InvalidInput(w, rid, "status must be ready/parsed/failed", nil)
			return
		}
		sets = append(sets, "status = $"+strconv.Itoa(idx))
		args = append(args, *req.Status)
		idx++
	}
	q := `UPDATE bid_materials SET ` + joinStrings(sets, ", ") +
		` WHERE id = $1 AND bid_job_id = $2 AND deleted_at IS NULL`
	if _, err := h.Pool.Exec(r.Context(), q, args...); err != nil {
		h.Log.Error("updateMaterial", slog.String("err", err.Error()))
		httperr.InternalError(w, rid)
		return
	}

	row := h.Pool.QueryRow(r.Context(),
		`SELECT `+materialSelectCols+` FROM bid_materials WHERE id = $1`, materialID)
	m, err := scanMaterial(row)
	if err != nil {
		httperr.InternalError(w, rid)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": m})
}

// deleteMaterial DELETE /bids/{id}/materials/{materialId}
func (h *MaterialHandlers) deleteMaterial(w http.ResponseWriter, r *http.Request) {
	rid := logger.RequestIDFrom(r.Context())
	wfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httperr.InvalidInput(w, rid, "invalid workflow id", nil)
		return
	}
	materialID, err := uuid.Parse(chi.URLParam(r, "materialId"))
	if err != nil {
		httperr.InvalidInput(w, rid, "invalid material id", nil)
		return
	}
	bidJobID, err := h.bidJobIDFromWorkflow(r.Context(), wfID)
	if err != nil {
		httperr.NotFound(w, rid, "bid_job")
		return
	}
	tag, err := h.Pool.Exec(r.Context(),
		`UPDATE bid_materials SET deleted_at = NOW()
		 WHERE id = $1 AND bid_job_id = $2 AND deleted_at IS NULL`,
		materialID, bidJobID)
	if err != nil {
		h.Log.Error("deleteMaterial", slog.String("err", err.Error()))
		httperr.InternalError(w, rid)
		return
	}
	if tag.RowsAffected() == 0 {
		httperr.NotFound(w, rid, "material")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// 局部使用 strconv.Itoa，避免与 ooxml_bench_test.go 里的同名函数冲突。

// MaterialSummaryOut 是 /bids/{id}/materials/summary 的返回结构：
// 按类别聚合的计数 + 字符总数，便于前端展示"材料齐备度"。
type MaterialSummaryOut struct {
	ByKind map[string]MaterialSummaryItem `json:"by_kind"`
	Total  int                            `json:"total"`
}

// MaterialSummaryItem 单类别汇总。
type MaterialSummaryItem struct {
	Count        int    `json:"count"`
	TotalChars   int    `json:"total_chars"`
	LastUploaded string `json:"last_uploaded,omitempty"`
}

// summaryMaterials GET /bids/{id}/materials/summary
func (h *MaterialHandlers) summaryMaterials(w http.ResponseWriter, r *http.Request) {
	rid := logger.RequestIDFrom(r.Context())
	wfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httperr.InvalidInput(w, rid, "invalid workflow id", nil)
		return
	}
	bidJobID, err := h.bidJobIDFromWorkflow(r.Context(), wfID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"data": MaterialSummaryOut{ByKind: map[string]MaterialSummaryItem{}},
		})
		return
	}
	rows, err := h.Pool.Query(r.Context(), `
		SELECT kind,
		       COUNT(*) AS cnt,
		       COALESCE(SUM(LENGTH(content_text)), 0) AS chars,
		       COALESCE(MAX(TO_CHAR(updated_at, 'YYYY-MM-DD"T"HH24:MI:SSOF')), '') AS last
		FROM bid_materials
		WHERE bid_job_id = $1 AND deleted_at IS NULL
		GROUP BY kind`, bidJobID)
	if err != nil {
		httperr.InternalError(w, rid)
		return
	}
	defer rows.Close()
	out := MaterialSummaryOut{ByKind: map[string]MaterialSummaryItem{}}
	for rows.Next() {
		var kind string
		var cnt, chars int
		var last string
		if err := rows.Scan(&kind, &cnt, &chars, &last); err != nil {
			httperr.InternalError(w, rid)
			return
		}
		out.ByKind[kind] = MaterialSummaryItem{Count: cnt, TotalChars: chars, LastUploaded: last}
		out.Total += cnt
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// parseMaterialMulti 替代 chapter_handlers.go 里的 parseMaterial：
// 读 bid_materials，按类别分别调用 LLM 抽取结构化字段，最终汇总写入
// bid_jobs.parse_result.parsed_by_kind（旧字段 parsed 保留兼容）。
//
// 解析策略：
//   - 每条材料按 kind 分组后合并文本，统一调用一次 LLM（同 kind 多条不重复 IO）
//   - tender 类材料是必填项，没传就拒绝（其它类别可选）
func (h *MaterialHandlers) parseMaterialMulti(w http.ResponseWriter, r *http.Request) {
	rid := logger.RequestIDFrom(r.Context())
	wfID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httperr.InvalidInput(w, rid, "invalid workflow id", nil)
		return
	}
	bidJobID, err := h.bidJobIDFromWorkflow(r.Context(), wfID)
	if err != nil {
		httperr.NotFound(w, rid, "bid_job")
		return
	}
	tenantID, _ := uuid.Parse(r.Header.Get("X-Tenant-ID"))

	rows, err := h.Pool.Query(r.Context(),
		`SELECT kind, content_text FROM bid_materials
		 WHERE bid_job_id = $1 AND deleted_at IS NULL
		 ORDER BY created_at ASC`, bidJobID)
	if err != nil {
		httperr.InternalError(w, rid)
		return
	}
	defer rows.Close()
	grouped := map[string][]string{}
	for rows.Next() {
		var k, t string
		if err := rows.Scan(&k, &t); err != nil {
			httperr.InternalError(w, rid)
			return
		}
		grouped[k] = append(grouped[k], t)
	}

	if len(grouped) == 0 {
		httperr.InvalidInput(w, rid, "请先上传至少一条材料", nil)
		return
	}
	if len(grouped["tender"]) == 0 {
		httperr.InvalidInput(w, rid, "招标文件 (tender) 必填，其它材料可选", nil)
		return
	}

	parsedByKind := map[string]json.RawMessage{}
	for kind, contents := range grouped {
		combined := strings.Join(contents, "\n\n---\n\n")
		parsedByKind[kind] = h.callParserForKind(r.Context(), tenantID, kind, combined)
	}

	tenderText := strings.Join(grouped["tender"], "\n\n---\n\n")
	parsedByKindJSON, _ := json.Marshal(parsedByKind)
	parsedJSON, _ := json.Marshal(parsedByKind["tender"]) // 兼容旧前端字段

	if _, err := h.Pool.Exec(r.Context(), `
		UPDATE bid_jobs
		SET parse_result = parse_result || jsonb_build_object(
		        'material_text', $2::text,
		        'parsed', $3::jsonb,
		        'parsed_by_kind', $4::jsonb,
		        'parsed_at', to_char(NOW(), 'YYYY-MM-DD"T"HH24:MI:SSOF')),
		    updated_at = NOW()
		WHERE id = $1`, bidJobID, tenderText, parsedJSON, parsedByKindJSON); err != nil {
		h.Log.Error("parseMaterialMulti persist", slog.String("err", err.Error()))
		httperr.InternalError(w, rid)
		return
	}

	_, _ = h.Pool.Exec(r.Context(),
		`UPDATE bid_materials SET status = 'parsed' WHERE bid_job_id = $1`, bidJobID)

	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"material_text":  tenderText,
		"parsed":         json.RawMessage(parsedJSON),
		"parsed_by_kind": parsedByKind,
	}})
}

// callParserForKind 按材料类型定制 prompt。router-svc 不可用时回退为 {}。
func (h *MaterialHandlers) callParserForKind(ctx context.Context, tenantID uuid.UUID, kind, content string) json.RawMessage {
	if h.RouterURL == "" {
		return json.RawMessage(`{}`)
	}
	prompt := buildParsePrompt(kind, content)
	if prompt == "" {
		return json.RawMessage(`{}`)
	}
	body := map[string]any{
		"tenant_id":  tenantID,
		"task":       "rfp_parse",
		"messages": []map[string]string{
			{"role": "system", "content": "你是标书材料解析助手，只输出 JSON。"},
			{"role": "user", "content": prompt},
		},
		"max_tokens": 4096,
	}
	buf, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost,
		h.RouterURL+"/api/v1/router/chat", strings.NewReader(string(buf)))
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		h.Log.Warn("callParserForKind: router call failed",
			slog.String("kind", kind), slog.String("err", err.Error()))
		return json.RawMessage(`{}`)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return json.RawMessage(`{}`)
	}
	var wrapper struct {
		Data struct {
			Content string `json:"content"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&wrapper)
	if strings.TrimSpace(wrapper.Data.Content) == "" {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(extractJSON(wrapper.Data.Content))
}

// buildParsePrompt 返回每类材料的 LLM 抽取 schema + 材料原文。
func buildParsePrompt(kind, material string) string {
	var schema string
	switch kind {
	case "tender":
		schema = `{"project_name":"项目名称","bid_no":"招标编号","industry":"行业","rfp_type":"招标类型","issuer":"招标人","deadline":"投标截止时间","budget":"预算金额","overview":"项目概述(100字内)","requirements":["采购需求要点"],"technical_specs":["技术参数"],"scoring_criteria":["评分标准要点"],"qualifications":["资质要求"]}`
	case "boq":
		schema = `{"title":"清单标题","currency":"币种","total_amount":"合计金额(原文)","items":[{"code":"项目编码","name":"项目名称","unit":"单位","quantity":"数量","unit_price":"单价","amount":"合价","note":"备注"}],"summary":"摘要(200字内)"}`
	case "contract":
		schema = `{"title":"合同名称","parties":[{"role":"甲方/乙方/丙方","name":"名称"}],"effective_date":"生效日期","expiry_date":"到期日期","value":"合同金额","payment_terms":"付款条款","delivery_terms":"交付条款","warranty_terms":"质保条款","penalty_terms":"违约条款","key_clauses":["关键条款1"],"termination":"终止条款"}`
	case "spec":
		schema = `{"title":"规范名称","version":"版本号","scope":"适用范围","parameters":[{"name":"参数名","value":"参数值","tolerance":"允差","mandatory":true}],"mandatory_items":["★号强制项"],"test_methods":"检测方法"}`
	case "feasibility":
		schema = `{"title":"报告标题","project_background":"项目背景(200字内)","scope":"研究范围","alternatives":[{"name":"方案名","summary":"简介","estimated_cost":"估算成本","pros":["优势"],"cons":["劣势"]}],"recommended":"推荐方案","estimated_investment":"估算总投资","conclusion":"结论(200字内)"}`
	case "other":
		schema = `{"title":"资料标题","summary":"摘要(200字内)","key_points":["要点1","要点2"]}`
	default:
		return ""
	}
	return "请从以下" + kindLabel(kind) + "中提取结构化信息，严格只返回 JSON（不要任何解释文字），字段如下：\n" + schema + "\n材料：\n" + material
}

// kindLabel 返回类别的人类可读名称（用于 prompt）。
func kindLabel(kind string) string {
	switch kind {
	case "boq":
		return "工程量清单"
	case "contract":
		return "合同条款"
	case "spec":
		return "技术规范"
	case "feasibility":
		return "可行性研究报告"
	case "tender":
		return "招标文件"
	default:
		return "其它材料"
	}
}
