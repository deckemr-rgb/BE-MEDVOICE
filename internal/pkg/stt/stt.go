// Package stt adalah klien layanan speech-to-text (folder stt/, faster-whisper): unggah berkas -> segmen berwaktu,
// serta perintah warmup/unload dan alamat WebSocket streaming. Galat tidak membawa isi respons.
package stt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"medvoice-server/internal/pkg/config"
)

type Error struct{ Code string }

func (e *Error) Error() string { return "stt: " + e.Code }

// Mode menentukan model yang dipakai STT: penuh (rekaman utuh), live (pratinjau), partial (teks sementara), refine.
type Mode string

const (
	ModeFull    Mode = ""
	ModeLive    Mode = "1"
	ModePartial Mode = "p"
	ModeRefine  Mode = "r"
)

type Segment struct {
	StartMs int    `json:"start_ms"`
	EndMs   int    `json:"end_ms"`
	Text    string `json:"text"`
}

type Result struct {
	Model    string    `json:"model"`
	Language string    `json:"language"`
	Segments []Segment `json:"segments"`
}

// Status adalah isi GET /health layanan STT.
type Status struct {
	Reachable        bool     `json:"reachable"`
	Device           string   `json:"device,omitempty"`
	Model            string   `json:"model,omitempty"`
	StreamFinalModel string   `json:"stream_final_model,omitempty"`
	Loaded           []string `json:"loaded,omitempty"`
}

type Client struct {
	cfg  config.STT
	http *http.Client
}

func New(cfg config.STT) *Client {
	return &Client{cfg: cfg, http: &http.Client{}}
}

// Transcribe mengirim satu berkas audio. Pratinjau (mode selain penuh) memakai batas waktu pendek.
func (c *Client) Transcribe(ctx context.Context, path, initialPrompt string, mode Mode) (Result, error) {
	timeout := c.cfg.Timeout
	if mode != ModeFull {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	f, err := os.Open(path)
	if err != nil {
		return Result{}, &Error{Code: "open_audio"}
	}
	defer f.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		return Result{}, &Error{Code: "multipart"}
	}
	if _, err := io.Copy(part, f); err != nil {
		return Result{}, &Error{Code: "read_audio"}
	}
	for k, v := range map[string]string{"language": c.cfg.Language, "initial_prompt": initialPrompt, "live": string(mode)} {
		if err := mw.WriteField(k, v); err != nil {
			return Result{}, &Error{Code: "multipart"}
		}
	}
	if err := mw.Close(); err != nil {
		return Result{}, &Error{Code: "multipart"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL+"/transcribe", &buf)
	if err != nil {
		return Result{}, &Error{Code: "request"}
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return Result{}, &Error{Code: "timeout"}
		}
		return Result{}, &Error{Code: "connect"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Result{}, &Error{Code: fmt.Sprintf("http_%d", resp.StatusCode)}
	}
	var out Result
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return Result{}, &Error{Code: "decode"}
	}
	return out, nil
}

// Warmup meminta STT memuat model (galat diabaikan; pratinjau bersifat opsional).
func (c *Client) Warmup(ctx context.Context) { c.postQuiet(ctx, "/warmup") }

// Unload meminta STT membebaskan VRAM sebelum LLM bekerja (galat diabaikan).
func (c *Client) Unload(ctx context.Context) { c.postQuiet(ctx, "/unload") }

func (c *Client) postQuiet(ctx context.Context, path string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL+path, nil)
	if err != nil {
		return
	}
	if resp, err := c.http.Do(req); err == nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck
		resp.Body.Close()
	}
}

// Health membaca status layanan; Reachable false bila tidak terjangkau.
func (c *Client) Health(ctx context.Context) Status {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.URL+"/health", nil)
	if err != nil {
		return Status{}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Status{}
	}
	defer resp.Body.Close()
	var st Status
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&st) != nil {
		return Status{}
	}
	st.Reachable = true
	return st
}

func (c *Client) Ping(ctx context.Context) error {
	if !c.Health(ctx).Reachable {
		return errors.New("stt tidak terjangkau")
	}
	return nil
}

// StreamURL: alamat WebSocket /stream layanan STT (ws:// atau wss:// mengikuti skema HTTP-nya).
func (c *Client) StreamURL() string {
	u := c.cfg.URL
	scheme := "ws"
	if strings.HasPrefix(u, "https://") {
		scheme = "wss"
	}
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	return scheme + "://" + u + "/stream"
}

func (c *Client) Language() string { return c.cfg.Language }
