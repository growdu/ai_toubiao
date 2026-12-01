package generator

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/bidwriter/services/doc-gen/internal/core"
	"github.com/bidwriter/services/doc-gen/internal/store"
	"github.com/google/uuid"
)

// The store interface has 31 methods but the generator only needs
// ListChunks, so the fake embeds the interface and overrides just that
// one. Any other call would panic on the nil embedded value — which is
// exactly what we want from a test double.
type fakeStore struct {
	store.Store
	chunks []core.Chunk
}

func (f *fakeStore) ListChunks(ctx context.Context, category string) ([]core.Chunk, error) {
	return f.chunks, nil
}

// failingLLM always fails, with a message that looks like a real
// upstream error — i.e. one that must never reach the deliverable.
type failingLLM struct{}

const sentinel = "POST https://api.minimaxi.com/v1/messages: 401 unauthorized (key=sk-live-SECRET)"

func (failingLLM) Chat(ctx context.Context, req *core.LLMRequest) (*core.LLMResponse, error) {
	return nil, fmt.Errorf("%s", sentinel)
}
func (failingLLM) Embed(ctx context.Context, text string) ([]float32, error) {
	return nil, fmt.Errorf("%s", sentinel)
}
func (failingLLM) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	return nil, fmt.Errorf("%s", sentinel)
}

func TestGenerateDoesNotLeakProviderErrorsIntoTheChapter(t *testing.T) {
	g := New(failingLLM{}, &fakeStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	g.Concurrency = 1

	outline := &core.Outline{
		Chapters: []core.ChapterSpec{
			{ID: uuid.New(), Title: "技术方案"},
		},
	}

	chapters, err := g.Generate(context.Background(), outline, &core.RFPProfile{})
	if err != nil {
		t.Fatalf("Generate returned error: %v", err)
	}
	if len(chapters) != 1 {
		t.Fatalf("got %d chapters, want 1", len(chapters))
	}

	md := chapters[0].Content.Markdown
	if !strings.Contains(md, "本章节生成失败") {
		t.Errorf("placeholder marker missing from %q", md)
	}
	// The upstream URL, the status code and above all the credential
	// must not be part of a document that is handed to the customer.
	for _, leak := range []string{"sk-live-SECRET", "minimaxi.com", "401", "unauthorized"} {
		if strings.Contains(md, leak) {
			t.Errorf("chapter markdown leaks %q: %s", leak, md)
		}
	}
}

func TestGenerateKeepsTheChapterTitleInThePlaceholder(t *testing.T) {
	g := New(failingLLM{}, &fakeStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	g.Concurrency = 1

	outline := &core.Outline{
		Chapters: []core.ChapterSpec{{ID: uuid.New(), Title: "售后服务方案"}},
	}
	chapters, err := g.Generate(context.Background(), outline, &core.RFPProfile{})
	if err != nil {
		t.Fatalf("Generate returned error: %v", err)
	}
	if !strings.Contains(chapters[0].Content.Markdown, "售后服务方案") {
		t.Errorf("placeholder lost the chapter title: %s", chapters[0].Content.Markdown)
	}
}
