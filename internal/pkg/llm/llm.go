// Package llm adalah satu-satunya pintu ke model bahasa (dan embedding). Backend dipilih lewat LLM_BACKEND.
// LLM tidak punya akses alat/DB: fungsi di sini hanya mengembalikan teks, yang selalu divalidasi kode sesudahnya.
//
// Keamanan: pesan galat HTTP TIDAK pernah disertakan (bisa memuat isi transkrip); hanya jenis galatnya.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"medvoice-server/internal/pkg/config"
)

// Error membawa kode galat singkat tanpa isi permintaan.
type Error struct{ Code string }

func (e *Error) Error() string { return "llm: " + e.Code }

var ErrModelNotSet = &Error{Code: "llm_model_not_set"}

type Client struct {
	cfg  config.LLM
	emb  config.Embedding
	http *http.Client
}

func New(cfg config.LLM, emb config.Embedding) *Client {
	return &Client{cfg: cfg, emb: emb, http: &http.Client{Timeout: cfg.Timeout}}
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Chat mengirim prompt sistem + pengguna dan mengembalikan isi balasan. jsonMode meminta keluaran JSON ke backend.
// model kosong = LLM_MODEL.
func (c *Client) Chat(ctx context.Context, system, user string, jsonMode bool, model string) (string, error) {
	if model == "" {
		model = c.cfg.Model
	}
	if model == "" {
		return "", ErrModelNotSet
	}
	msgs := []message{{Role: "system", Content: system}, {Role: "user", Content: user}}
	switch c.cfg.Backend {
	case "ollama":
		body := map[string]any{"model": model, "stream": false, "messages": msgs,
			"options": map[string]any{"temperature": 0, "num_ctx": c.cfg.NumCtx, "num_predict": c.cfg.MaxTokens}}
		if jsonMode {
			body["format"] = "json"
		}
		var out struct {
			Message message `json:"message"`
		}
		if err := c.post(ctx, c.cfg.BaseURL+"/api/chat", body, nil, &out); err != nil {
			return "", err
		}
		return out.Message.Content, nil
	case "openai":
		body := map[string]any{"model": model, "temperature": 0, "max_tokens": c.cfg.MaxTokens, "messages": msgs}
		if jsonMode {
			body["response_format"] = map[string]string{"type": "json_object"}
		}
		var hdr map[string]string
		if c.cfg.APIKey != "" {
			hdr = map[string]string{"Authorization": "Bearer " + c.cfg.APIKey}
		}
		var out struct {
			Choices []struct {
				Message message `json:"message"`
			} `json:"choices"`
		}
		if err := c.post(ctx, c.cfg.BaseURL+"/v1/chat/completions", body, hdr, &out); err != nil {
			return "", err
		}
		if len(out.Choices) == 0 {
			return "", &Error{Code: "empty_choices"}
		}
		return out.Choices[0].Message.Content, nil
	}
	return "", &Error{Code: "llm_backend_unknown"}
}

// Embed menghitung embedding lewat Ollama (bge-m3). Dijalankan di CPU bila EMBEDDING_CPU agar tidak menggusur LLM dari VRAM.
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	numGPU := 99
	if c.emb.CPU {
		numGPU = 0
	}
	body := map[string]any{"model": c.emb.Model, "input": texts, "keep_alive": "30m",
		"options": map[string]any{"num_gpu": numGPU, "num_ctx": 512}}
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	if err := c.post(ctx, c.cfg.BaseURL+"/api/embed", body, nil, &out); err != nil {
		return nil, err
	}
	if len(out.Embeddings) != len(texts) {
		return nil, &Error{Code: "bad_dimension"}
	}
	for _, v := range out.Embeddings {
		if len(v) != c.emb.Dim {
			return nil, &Error{Code: "bad_dimension"}
		}
	}
	return out.Embeddings, nil
}

// Unload membongkar LLM dan model embedding dari VRAM (hanya Ollama; galat diabaikan).
func (c *Client) Unload(ctx context.Context) {
	if c.cfg.Backend != "ollama" {
		return
	}
	for _, m := range []string{c.cfg.Model, c.emb.Model} {
		if m == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_ = c.post(ctx, c.cfg.BaseURL+"/api/generate", map[string]any{"model": m, "keep_alive": 0}, nil, nil)
		cancel()
	}
}

// Status adalah hasil pemeriksaan ringan untuk halaman sistem.
type Status struct {
	Backend   string `json:"backend"`
	Model     string `json:"model"`
	Reachable bool   `json:"reachable"`
	// Installed: model terpasang di Ollama (nil bila backend bukan Ollama atau tidak terjangkau).
	Installed *bool `json:"installed"`
}

func (c *Client) Probe(ctx context.Context) Status {
	st := Status{Backend: c.cfg.Backend, Model: c.cfg.Model}
	if c.cfg.Backend != "ollama" {
		return st
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.BaseURL+"/api/tags", nil)
	if err != nil {
		return st
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return st
	}
	defer resp.Body.Close()
	var out struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil {
		return st
	}
	st.Reachable = true
	installed := false
	for _, m := range out.Models {
		if m.Name == c.cfg.Model {
			installed = true
		}
	}
	st.Installed = &installed
	return st
}

// Ping untuk readiness: backend terjangkau.
func (c *Client) Ping(ctx context.Context) error {
	st := c.Probe(ctx)
	if c.cfg.Backend == "ollama" && !st.Reachable {
		return errors.New("llm tidak terjangkau")
	}
	return nil
}

func (c *Client) post(ctx context.Context, url string, body any, headers map[string]string, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return &Error{Code: "encode"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return &Error{Code: "request"}
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return &Error{Code: "timeout"}
		}
		return &Error{Code: "connect"}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck
		return &Error{Code: fmt.Sprintf("http_%d", resp.StatusCode)}
	}
	if out == nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return &Error{Code: "decode"}
	}
	return nil
}
