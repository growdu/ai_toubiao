package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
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

	dir, rfpPath, err := h.materializeMaterials(r.Context(), bidJobID)
	if err != nil {
		if dir != "" {
			os.RemoveAll(dir)
		}
		h.Log.Error("materialize materials", slog.String("err", err.Error()))
		httperr.InvalidInput(w, rid, err.Error(), nil)
		return
	}

	tenantID := r.Header.Get("X-Tenant-ID")
	taskID, err := h.callDocgenGenerate(r.Context(), tenantID, map[string]any{
		"material_dir":  dir,
		"rfp_path":      rfpPath,
		"no_illustrate": req.NoIllustrate,
		"no_audit":      req.NoAudit,
		"concurrency":   req.Concurrency,
		"budget":        req.Budget,
	})
	if err != nil {
		os.RemoveAll(dir)
		h.Log.Error("docgen generate", slog.String("err", err.Error()))
		httperr.Write(w, http.StatusBadGateway, httperr.CodeInternalError,
			"docgen-svc 调用失败: "+err.Error(), rid, nil)
		return
	}

	h.Log.Info("full bid generation dispatched",
		slog.String("workflow_id", wfID.String()),
		slog.String("task_id", taskID),
		slog.String("material_dir", dir))

	writeJSON(w, http.StatusAccepted, map[string]any{"data": map[string]any{
		"task_id":      taskID,
		"status":       "pending",
		"material_dir": dir,
	}})
}

// materializeMaterials 把 bid_materials 的 content_text 写成临时目录下的
// 若干 .txt 文件，docgen-svc 的 ingest 阶段会扫描这个目录。
// 返回目录路径与招标文件（tender）的路径。
func (h *MaterialHandlers) materializeMaterials(ctx context.Context, bidJobID uuid.UUID) (string, string, error) {
	rows, err := h.Pool.Query(ctx,
		`SELECT kind, content_text FROM bid_materials
		 WHERE bid_job_id = $1 AND deleted_at IS NULL
		 ORDER BY created_at ASC`, bidJobID)
	if err != nil {
		return "", "", fmt.Errorf("查询材料失败: %w", err)
	}
	defer rows.Close()

	type material struct{ kind, text string }
	var mats []material
	for rows.Next() {
		var m material
		if err := rows.Scan(&m.kind, &m.text); err != nil {
			return "", "", fmt.Errorf("读取材料失败: %w", err)
		}
		mats = append(mats, m)
	}
	if err := rows.Err(); err != nil {
		return "", "", fmt.Errorf("读取材料失败: %w", err)
	}
	if len(mats) == 0 {
		return "", "", fmt.Errorf("请先上传至少一条材料")
	}

	dir, err := os.MkdirTemp("", "bid-"+bidJobID.String()+"-")
	if err != nil {
		return "", "", fmt.Errorf("创建临时目录失败: %w", err)
	}

	var rfpPath string
	counts := map[string]int{}
	for _, m := range mats {
		counts[m.kind]++
		name := fmt.Sprintf("%s_%d.txt", m.kind, counts[m.kind])
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(m.text), 0o600); err != nil {
			return dir, "", fmt.Errorf("写入材料失败: %w", err)
		}
		if m.kind == "tender" && rfpPath == "" {
			rfpPath = path
		}
	}
	if rfpPath == "" {
		return dir, "", fmt.Errorf("招标文件 (tender) 必填")
	}
	return dir, rfpPath, nil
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
