package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bidwriter/services/doc-gen/internal/core"
	"github.com/bidwriter/services/doc-gen/internal/llm"
	"github.com/bidwriter/services/doc-gen/internal/store"
)

// fakeStore only needs SaveTask for the request path we exercise; the
// embedded interface covers the rest (any other call would panic, which
// is what we want from a test double).
type fakeStore struct {
	store.Store
	saved []*store.TaskRecord
}

func (f *fakeStore) SaveTask(ctx context.Context, r *store.TaskRecord) error {
	f.saved = append(f.saved, r)
	return nil
}

// The pipeline's ingest step touches these before it reaches the LLM.
// Without them the background goroutine would panic on the nil embedded
// interface and take the whole test binary down.
func (f *fakeStore) SaveChunks(ctx context.Context, chunks []core.Chunk) error { return nil }
func (f *fakeStore) ListChunksByFile(ctx context.Context, filePath string) ([]core.Chunk, error) {
	return nil, nil
}
func (f *fakeStore) GetFileMeta(ctx context.Context, filePath string) (*core.FileMeta, error) {
	return nil, errors.New("not found")
}
func (f *fakeStore) SaveFileMeta(ctx context.Context, meta *core.FileMeta) error { return nil }
func (f *fakeStore) GetTask(ctx context.Context, id string) (*store.TaskRecord, error) {
	for _, r := range f.saved {
		if r.ID == id {
			return r, nil
		}
	}
	return nil, nil
}
func (f *fakeStore) UpdateTask(ctx context.Context, r *store.TaskRecord) error { return nil }

func newTestServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	writeRoot := t.TempDir()
	readRoot := t.TempDir()
	srv := &Server{
		store: &fakeStore{},
		// A no-op client makes the background pipeline fail with an error
		// instead of dereferencing a nil interface.
		llm:       llm.NoopClient{},
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		writeRoot: writeRoot,
		readRoots: []string{readRoot},
	}
	return srv, writeRoot, readRoot
}

func postGenerate(t *testing.T, s *Server, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/docgen/generate", bytes.NewReader(raw))
	w := httptest.NewRecorder()
	s.handleGenerate(w, req)
	return w
}

// docgen-svc used to take material_dir / rfp_path / out_path straight
// from the request body: any authenticated caller could make the service
// read any directory on the host and write a .docx anywhere the process
// could write.
func TestGenerateRejectsMaterialDirOutsideTheAllowedRoots(t *testing.T) {
	s, _, _ := newTestServer(t)

	for _, dir := range []string{"/etc", "/", os.TempDir()} {
		w := postGenerate(t, s, map[string]any{"material_dir": dir})
		if w.Code != http.StatusBadRequest {
			t.Errorf("material_dir %q: status = %d, want 400; body=%s", dir, w.Code, w.Body.String())
		}
	}
}

func TestGenerateRejectsMaterialDirEscapingViaDotDot(t *testing.T) {
	s, _, readRoot := newTestServer(t)

	w := postGenerate(t, s, map[string]any{
		"material_dir": filepath.Join(readRoot, "..", "..", "..", "etc"),
	})
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400; body=%s", w.Code, w.Body.String())
	}
}

func TestGenerateRejectsRFPPathOutsideTheAllowedRoots(t *testing.T) {
	s, _, readRoot := newTestServer(t)

	w := postGenerate(t, s, map[string]any{
		"material_dir": readRoot,
		"rfp_path":     "/etc/passwd",
	})
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400; body=%s", w.Code, w.Body.String())
	}
}

func TestGenerateRejectsOutPathOutsideTheWriteRoot(t *testing.T) {
	s, _, readRoot := newTestServer(t)

	w := postGenerate(t, s, map[string]any{
		"material_dir": readRoot,
		"out_path":     "/tmp/evil.docx",
	})
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400; body=%s", w.Code, w.Body.String())
	}
}

func TestGenerateDoesNotCreateATaskForARejectedPath(t *testing.T) {
	s, _, _ := newTestServer(t)
	fs := s.store.(*fakeStore)

	postGenerate(t, s, map[string]any{"material_dir": "/etc"})

	if len(fs.saved) != 0 {
		t.Errorf("%d task(s) saved for a rejected path, want 0", len(fs.saved))
	}
}

func TestValidatePathsAcceptsPathsInsideTheRoots(t *testing.T) {
	s, writeRoot, readRoot := newTestServer(t)

	material, rfp, out, err := s.validatePaths(
		readRoot,
		filepath.Join(readRoot, "tender.txt"),
		filepath.Join(writeRoot, "标书.docx"),
	)
	if err != nil {
		t.Fatalf("validatePaths: %v", err)
	}
	if material != readRoot {
		t.Errorf("material = %q, want %q", material, readRoot)
	}
	if rfp == "" || out == "" {
		t.Errorf("resolved paths are empty: rfp=%q out=%q", rfp, out)
	}
}

// ---------------------------------------------------------------------------
// Inline materials
// ---------------------------------------------------------------------------

// workflow-svc passes the material contents inline because compose runs the
// two services in separate containers — a path would not resolve on the
// other side. docgen-svc therefore writes them into a temp dir it owns.
func TestWriteMaterialFilesWritesToItsOwnTempDir(t *testing.T) {
	s, _, _ := newTestServer(t)

	dir, tender, err := s.writeMaterialFiles([]inlineMaterial{
		{Kind: "tender", Text: "招标文件正文"},
		{Kind: "boq", Text: "工程量清单"},
	})
	if err != nil {
		t.Fatalf("writeMaterialFiles: %v", err)
	}
	defer os.RemoveAll(dir)

	if !strings.HasPrefix(dir, os.TempDir()) {
		t.Errorf("dir = %q, want it under the system temp dir %q", dir, os.TempDir())
	}
	body, err := os.ReadFile(tender)
	if err != nil {
		t.Fatalf("read tender: %v", err)
	}
	if string(body) != "招标文件正文" {
		t.Errorf("tender content = %q", string(body))
	}
	// The boq material must be there too, under a sanitized name.
	if _, err := os.Stat(filepath.Join(dir, "boq_1.txt")); err != nil {
		t.Errorf("boq file missing: %v", err)
	}
}

// The kind comes from the caller and ends up in a file name — a traversal
// attempt must not place a file outside the temp directory.
func TestWriteMaterialFilesSanitizesTheKind(t *testing.T) {
	s, _, _ := newTestServer(t)

	dir, _, err := s.writeMaterialFiles([]inlineMaterial{
		{Kind: "tender", Text: "x"},
		{Kind: "../../etc/passwd", Text: "evil"},
	})
	if err != nil {
		t.Fatalf("writeMaterialFiles: %v", err)
	}
	defer os.RemoveAll(dir)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "..") || strings.Contains(e.Name(), "/") {
			t.Errorf("unsafe file name created: %q", e.Name())
		}
	}
	if sanitizeKind("../../etc/passwd") != "etcpasswd" {
		t.Errorf("sanitizeKind = %q", sanitizeKind("../../etc/passwd"))
	}
}

func TestWriteMaterialFilesRequiresATender(t *testing.T) {
	s, _, _ := newTestServer(t)

	_, _, err := s.writeMaterialFiles([]inlineMaterial{{Kind: "boq", Text: "x"}})
	if err == nil {
		t.Fatal("expected an error when no tender material is present")
	}
}

// Inline materials bypass the read-root check: the directory is created by
// this process, so it is trusted by construction.
func TestGenerateAcceptsInlineMaterialsOutsideTheReadRoots(t *testing.T) {
	s, _, _ := newTestServer(t)

	w := postGenerate(t, s, map[string]any{
		"materials": []map[string]string{
			{"kind": "tender", "text": "正文"},
		},
	})
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", w.Code, w.Body.String())
	}
}
