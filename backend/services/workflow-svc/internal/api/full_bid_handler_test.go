package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/go-chi/chi/v5"
)

// 503 路径：DocgenURL 没配，整个 handler 应在没碰 DB 之前就退出。
func TestGenerateFullBid_DocgenURLUnset_Returns503(t *testing.T) {
	h := &MaterialHandlers{
		Pool:      nil, // 期望 503 在 DB 调用之前先返
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		DocgenURL: "",
	}
	r := newMaterialHandlerRouter(h)
	w := doPost(t, r, "/api/v1/bids/"+validUUID()+"/generate-full-bid", nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d body=%s", w.Code, w.Body.String())
	}
}

// 顶层：直接调 docgen-svc 的 HTTP 客户端。返回的 task_id 必须从
// {"data":{"task_id":"..."}} 或顶层 task_id 字段里抽出来。
func TestCallDocgenGenerate_ReadsTaskIDTopLevel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/docgen/generate" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("X-Tenant-ID"); got != "tenant-1" {
			t.Errorf("expected X-Tenant-ID tenant-1, got %q", got)
		}
		_, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"task_id":"t-1","status":"pending"}`))
	}))
	defer srv.Close()

	h := &MaterialHandlers{
		DocgenURL: srv.URL,
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	taskID, err := h.callDocgenGenerate(context.Background(), "tenant-1", map[string]any{"material_dir": "/tmp/x"})
	if err != nil {
		t.Fatalf("callDocgenGenerate: %v", err)
	}
	if taskID != "t-1" {
		t.Fatalf("expected task_id t-1, got %q", taskID)
	}
}

func TestCallDocgenGenerate_FallsBackToNestedData(t *testing.T) {
	// 兼容 {data:{task_id:...}} 包装结构
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"task_id":"t-nested","status":"pending"}}`))
	}))
	defer srv.Close()

	h := &MaterialHandlers{DocgenURL: srv.URL}
	got, err := h.callDocgenGenerate(context.Background(), "", map[string]any{})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if got != "t-nested" {
		t.Fatalf("expected t-nested, got %q", got)
	}
}

func TestCallDocgenGenerate_NonOKStatus_PropagatesError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"message":"queued"}`))
	}))
	defer srv.Close()

	h := &MaterialHandlers{DocgenURL: srv.URL}
	_, err := h.callDocgenGenerate(context.Background(), "", map[string]any{})
	if err == nil {
		t.Fatal("expected error on 409")
	}
}

func TestCallDocgenGenerate_MissingTaskID_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"pending"}`))
	}))
	defer srv.Close()

	h := &MaterialHandlers{DocgenURL: srv.URL}
	_, err := h.callDocgenGenerate(context.Background(), "", map[string]any{})
	if err == nil {
		t.Fatal("expected error when task_id missing")
	}
}

func TestCallDocgenGenerate_DocgenUnreachable_WrappedError(t *testing.T) {
	// 用一个不会有人监听的端口——httptest 关闭后再次访问会连接失败。
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	base, _ := url.Parse(srv.URL)
	srv.Close()

	h := &MaterialHandlers{DocgenURL: base.String()}
	_, err := h.callDocgenGenerate(context.Background(), "", map[string]any{})
	if err == nil {
		t.Fatal("expected error when docgen-svc unreachable")
	}
}

// ---------- helpers ----------

func newMaterialHandlerRouter(mh *MaterialHandlers) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/v1/bids/{id}", func(r chi.Router) {
		mh.MaterialRoutes(r)
	})
	return r
}

func doPost(t *testing.T, h http.Handler, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var bodyReader io.Reader
	if body != nil {
		bodyReader = ioReader(body)
	}
	req := httptest.NewRequest(http.MethodPost, path, bodyReader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func ioReader(b []byte) io.Reader {
	return &byteSliceReader{b: b}
}

type byteSliceReader struct {
	b []byte
	o int
}

func (r *byteSliceReader) Read(p []byte) (int, error) {
	if r.o >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.o:])
	r.o += n
	return n, nil
}

func validUUID() string {
	return "00000000-0000-0000-0000-000000000000"
}

// 契约：workflow-svc 必须把材料**内容**内联传给 docgen-svc，不能传目录
// 路径 —— compose 模式下两者是两个容器，/tmp 不共享，路径在对面根本不存在。
func TestCallDocgenGenerate_SendsMaterialsInline(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_, _ = w.Write([]byte(`{"task_id":"t-1"}`))
	}))
	defer srv.Close()

	h := &MaterialHandlers{DocgenURL: srv.URL}
	mats := []materialPayload{{Kind: "tender", Text: "招标正文"}, {Kind: "boq", Text: "清单"}}
	if _, err := h.callDocgenGenerate(context.Background(), "tenant-1", map[string]any{
		"materials": mats,
	}); err != nil {
		t.Fatalf("callDocgenGenerate: %v", err)
	}

	if _, ok := got["material_dir"]; ok {
		t.Error("request still carries material_dir; the path would not resolve on the other side")
	}
	raw, ok := got["materials"].([]any)
	if !ok || len(raw) != 2 {
		t.Fatalf("materials = %#v, want 2 entries", got["materials"])
	}
	first, _ := raw[0].(map[string]any)
	if first["kind"] != "tender" || first["text"] != "招标正文" {
		t.Errorf("first material = %#v", first)
	}
}
