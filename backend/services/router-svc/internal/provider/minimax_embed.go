package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// MiniMaxEmbedProvider implements Provider against MiniMax's /v1/embeddings API
// (https://api.minimaxi.com/v1/embeddings). It ONLY supports embeddings; Chat
// returns an error. The embo-01 model returns 1536-dim vectors, matching the
// vector(1536) column used by knowledge-svc.
//
// MiniMax's embedding API is NOT OpenAI-compatible: it takes a "texts" array and
// a "type" ("db" for storing documents, "query" for searching), and returns
// {"vectors":[[...]], "base_resp":{"status_code":0,...}}.
type MiniMaxEmbedProvider struct {
	apiKey  string
	baseURL string // e.g. https://api.minimaxi.com
	model   string // embo-01
	client  *http.Client
}

// NewMiniMaxEmbedProvider builds a provider. anthropicBaseURL is the value of
// ANTHROPIC_BASE_URL (e.g. https://api.minimaxi.com/anthropic); the "/anthropic"
// suffix is stripped to derive the MiniMax API root.
func NewMiniMaxEmbedProvider(apiKey, anthropicBaseURL, model string) *MiniMaxEmbedProvider {
	base := strings.TrimRight(anthropicBaseURL, "/")
	base = strings.TrimSuffix(base, "/anthropic")
	if base == "" {
		base = "https://api.minimaxi.com"
	}
	if model == "" {
		model = "embo-01"
	}
	return &MiniMaxEmbedProvider{
		apiKey:  apiKey,
		baseURL: base,
		model:   model,
		client:  &http.Client{Timeout: 60 * time.Second},
	}
}

// Name implements Provider.
func (p *MiniMaxEmbedProvider) Name() string { return "minimax-embed" }

// Chat is not supported; this provider only produces embeddings.
func (p *MiniMaxEmbedProvider) Chat(context.Context, ChatInput) (*ChatOutput, error) {
	return nil, fmt.Errorf("minimax-embed: chat not supported, use the anthropic provider")
}

type minimaxEmbedRequest struct {
	Model string   `json:"model"`
	Texts []string `json:"texts"`
	Type  string   `json:"type"`
}

type minimaxEmbedResponse struct {
	Vectors  [][]float64 `json:"vectors"`
	BaseResp struct {
		StatusCode int    `json:"status_code"`
		StatusMsg  string `json:"status_msg"`
	} `json:"base_resp"`
}

// Embed implements Provider.
func (p *MiniMaxEmbedProvider) Embed(ctx context.Context, in EmbeddingInput) (*EmbeddingOutput, error) {
	if len(in.Texts) == 0 {
		return &EmbeddingOutput{Embeddings: [][]float32{}, Model: p.model}, nil
	}
	// Default to "db" (store) type. Using one consistent type keeps query and
	// document vectors comparable for cosine similarity; a proper query/db split
	// can be added later via an EmbeddingInput.Type field.
	embType := "db"
	if in.Type != "" {
		embType = in.Type
	}
	body, err := json.Marshal(minimaxEmbedRequest{Model: p.model, Texts: in.Texts, Type: embType})
	if err != nil {
		return nil, fmt.Errorf("minimax-embed: marshal: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("minimax-embed: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.apiKey)

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("minimax-embed: http: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("minimax-embed: read: %w", err)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("minimax-embed: HTTP %d: %s", resp.StatusCode, truncate(string(respBody), 500))
	}

	var parsed minimaxEmbedResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("minimax-embed: decode: %w", err)
	}
	if parsed.BaseResp.StatusCode != 0 {
		return nil, fmt.Errorf("minimax-embed: %s", parsed.BaseResp.StatusMsg)
	}

	embeddings := make([][]float32, len(parsed.Vectors))
	for i, v := range parsed.Vectors {
		row := make([]float32, len(v))
		for j, f := range v {
			row[j] = float32(f)
		}
		embeddings[i] = row
	}
	return &EmbeddingOutput{
		Embeddings: embeddings,
		Model:      p.model,
		Usage:      EmbeddingUsage{TotalTokens: len(in.Texts) * 10},
	}, nil
}

// EstimateCost implements Provider (embeddings cost is negligible here).
func (p *MiniMaxEmbedProvider) EstimateCost(ChatInput) float64 { return 0 }

// HealthCheck implements Provider.
func (p *MiniMaxEmbedProvider) HealthCheck(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		p.baseURL+"/v1/embeddings",
		bytes.NewReader([]byte(`{"model":"`+p.model+`","texts":["ping"],"type":"db"}`)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("minimax-embed: health: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("minimax-embed: unhealthy HTTP %d", resp.StatusCode)
	}
	return nil
}
