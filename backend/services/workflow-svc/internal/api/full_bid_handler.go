package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/bidwriter/shared/pkg/httperr"
	"github.com/bidwriter/shared/pkg/logger"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// generateFullBid 把当前 bid_job 已上传的所有材料落到一个临时目录，
// 然后调用 docgen-svc 的端到端 Pipeline（ingest → analyze → plan →
// generate → illustrate → audit → assemble）。
//
// 这是"逐章生成"之外的备选路径：逐章走 workflow-svc 自己的 Asynq
// 队列，整篇走 docgen-svc。两条路互不影响，前端可自行选择。
//
// 返回 docgen 的 task_id，前端应轮询
// GET /api/v1/docgen/tasks/{id} 直到 status==done|failed。
func (h *MaterialHandlers) generateFullBid(w http.ResponseWriter, r *http.Request) {
	rid := logger.RequestIDFrom(r.Context())
	if h.DocgenURL == "" {
		httperr.Write(w, http.StatusServiceUnavailable, httperr.CodeInternalError,
			"docgen-svc 未配置 (DOCGEN_URL)", rid, nil)
		return
	}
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

	var req struct {
		NoIllustrate bool `json:"no_illustrate"`
		NoAudit      bool `json:"no_audit"`
		Concurrency  int  `json:"concurrency"`
		Budget       int  `json:"budget"`
	}
	// body 可选：没传就用 docgen-svc 的默认值。
	if r.Body != nil {
		_ = readJSON(r.Body, &req)
	}

	mats, err := h.collectMaterials(r.Context(), bidJobID)
	if err != nil {
		h.Log.Error("collect materials", slog.String("err", err.Error()))
		httperr.InvalidInput(w, rid, err.Error(), nil)
		return
	}

	tenantID := r.Header.Get("X-Tenant-ID")
	taskID, err := h.callDocgenGenerate(r.Context(), tenantID, map[string]any{
		"materials":     mats,
		"no_illustrate": req.NoIllustrate,
		"no_audit":      req.NoAudit,
		"concurrency":   req.Concurrency,
		"budget":        req.Budget,
	})
	if err != nil {
		h.Log.Error("docgen generate", slog.String("err", err.Error()))
		httperr.Write(w, http.StatusBadGateway, httperr.CodeInternalError,
			"docgen-svc 调用失败: "+err.Error(), rid, nil)
		return
	}

	h.Log.Info("full bid generation dispatched",
		slog.String("workflow_id", wfID.String()),
		slog.String("task_id", taskID),
		slog.Int("materials", len(mats)))

	writeJSON(w, http.StatusAccepted, map[string]any{"data": map[string]any{
		"task_id":   taskID,
		"status":    "pending",
		"materials": len(mats),
	}})
}

// materialDirMarker 是 workflow-svc 在材料临时目录里写的标记文件。
// docgen-svc 只清理带这个标记的目录。
const materialDirMarker = ".bid-materials"

// materialPayload 是 workflow-svc 传给 docgen-svc 的材料内容。
//
// 走内联而不是传目录路径：compose 模式下 workflow-svc 与 docgen-svc 是两个
// 容器，/tmp 不共享，传过去的路径在 docgen-svc 那边根本不存在。内容内联
// 过来、由 docgen-svc 落到它自己的临时目录，两种部署形态都不需要共享
// 文件系统。
type materialPayload struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// collectMaterials 读取该 bid_job 已上传的所有材料内容。
func (h *MaterialHandlers) collectMaterials(ctx context.Context, bidJobID uuid.UUID) ([]materialPayload, error) {
	rows, err := h.Pool.Query(ctx,
		`SELECT kind, content_text FROM bid_materials
		 WHERE bid_job_id = $1 AND deleted_at IS NULL
		 ORDER BY created_at ASC`, bidJobID)
	if err != nil {
		return nil, fmt.Errorf("查询材料失败: %w", err)
	}
	defer rows.Close()

	var mats []materialPayload
	hasTender := false
	for rows.Next() {
		var kind, text string
		if err := rows.Scan(&kind, &text); err != nil {
			return nil, fmt.Errorf("读取材料失败: %w", err)
		}
		mats = append(mats, materialPayload{Kind: kind, Text: text})
		if kind == "tender" {
			hasTender = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取材料失败: %w", err)
	}
	if len(mats) == 0 {
		return nil, fmt.Errorf("请先上传至少一条材料")
	}
	if !hasTender {
		return nil, fmt.Errorf("招标文件 (tender) 必填")
	}
	return mats, nil
}

// callDocgenGenerate POST /api/v1/docgen/generate，返回 task_id。
func (h *MaterialHandlers) callDocgenGenerate(ctx context.Context, tenantID string, body map[string]any) (string, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		h.DocgenURL+"/api/v1/docgen/generate", bytes.NewReader(buf))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if tenantID != "" {
		req.Header.Set("X-Tenant-ID", tenantID)
	}

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("docgen-svc 返回 %d", resp.StatusCode)
	}
	var out struct {
		TaskID string `json:"task_id"`
		Data   struct {
			TaskID string `json:"task_id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("解析 docgen 响应失败: %w", err)
	}
	if out.TaskID != "" {
		return out.TaskID, nil
	}
	if out.Data.TaskID != "" {
		return out.Data.TaskID, nil
	}
	return "", fmt.Errorf("docgen-svc 未返回 task_id")
}
