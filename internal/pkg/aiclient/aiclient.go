// Package aiclient adalah klien ke ai-backend (Python): satu-satunya pintu server ini ke STT, LLM, validator,
// pemetaan kode, dan terminologi. Server ini tidak memuat model apa pun; ia mengirim audio/segmen dan menyimpan hasilnya.
//
// Kontrak endpoint (ai-backend, prefix /ai/v1, header X-AI-Service-Key):
//
//	POST /transcribe   multipart file + mode            -> {model, language, segments:[{start_ms,end_ms,text}]}
//	POST /analyze      {segments:[...]}                 -> AnalyzeResult (ekstraksi + validator + kode + draf SOAP)
//	GET  /terminology/{system}/search?q&limit           -> [{code, display}]
//	GET  /terminology/{system}/codes/{code}             -> {code, display} | 404
//	POST /warmup, POST /unload, GET /health
//	WS   /stream       pratinjau transkrip langsung (relay ke layanan STT)
//
// Keamanan: pesan galat HTTP tidak disertakan (bisa memuat isi transkrip); hanya kode singkat.
package aiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"medvoice-server/internal/pkg/config"
)

type Error struct{ Code string }

func (e *Error) Error() string { return "ai: " + e.Code }

// Mode transkripsi: penuh (rekaman utuh), live (pratinjau), partial (teks sementara), refine.
type Mode string

const (
	ModeFull    Mode = ""
	ModeLive    Mode = "1"
	ModePartial Mode = "p"
	ModeRefine  Mode = "r"
)

const HeaderServiceKey = "X-AI-Service-Key"

type Segment struct {
	AudioReview   string `json:"audio_review,omitempty"`
	AlternateText string `json:"alternate_text,omitempty"`
	RawText       string `json:"raw_text,omitempty"`
	Idx           int    `json:"idx"`
	StartMs       int    `json:"start_ms"`
	EndMs         int    `json:"end_ms"`
	Speaker       string `json:"speaker,omitempty"`
	Text          string `json:"text"`
}

type TranscribeResult struct {
	Model    string    `json:"model"`
	Language string    `json:"language"`
	Segments []Segment `json:"segments"`
}

type AnalyzeRequest struct {
	Segments []Segment `json:"segments"`
}

type Item struct {
	Field       string   `json:"field"`
	Status      string   `json:"status"`
	Teks        string   `json:"teks"`
	Nama        string   `json:"nama"`
	Dosis       string   `json:"dosis"`
	Evidence    string   `json:"evidence"`
	SegmentIdxs []int    `json:"segment_idxs"`
	StartMs     int      `json:"start_ms"`
	EndMs       int      `json:"end_ms"`
	Verdict     string   `json:"verdict"`
	Reasons     []string `json:"reasons"`
}

type Missed struct {
	Kind       string `json:"kind"`
	Mention    string `json:"mention"`
	SegmentIdx int    `json:"segment_idx"`
	StartMs    int    `json:"start_ms"`
	EndMs      int    `json:"end_ms"`
}

type Candidate struct {
	Code    string  `json:"code"`
	Display string  `json:"display"`
	Sim     float64 `json:"sim"`
}

type CodeSuggestion struct {
	ItemIndex        int         `json:"item_index"`
	System           string      `json:"system"`
	SystemVersion    string      `json:"system_version"`
	Candidates       []Candidate `json:"candidates"`
	SuggestedCode    string      `json:"suggested_code"`
	SuggestedDisplay string      `json:"suggested_display"`
	Confidence       *float64    `json:"confidence"`
	State            string      `json:"state"`
	Reason           string      `json:"reason"`
	FinalCode        string      `json:"final_code"`
}

type SOAPSentence struct {
	Section             string `json:"section"`
	Idx                 int    `json:"idx"`
	Text                string `json:"text"`
	EvidenceItemIndexes []int  `json:"evidence_item_indexes"`
	IsAISuspicion       bool   `json:"is_ai_suspicion"`
	Flagged             bool   `json:"flagged"`
}

// AnalyzeResult adalah seluruh keluaran AI untuk satu transkrip. Manual = JSON LLM rusak total (dokter mengisi sendiri).
type AnalyzeResult struct {
	ExtractionError string           `json:"extraction_error"`
	Model           string           `json:"model"`
	PromptVersion   string           `json:"prompt_version"`
	Attempts        int              `json:"attempts"`
	Manual          bool             `json:"manual"`
	Dropped         int              `json:"dropped"`
	LowQuality      bool             `json:"low_quality"`
	Items           []Item           `json:"items"`
	Missed          []Missed         `json:"missed"`
	Codes           []CodeSuggestion `json:"codes"`
	// CodesError: pemetaan kode gagal (mis. terminology_not_loaded); SOAP tetap dibuat.
	CodesError string         `json:"codes_error"`
	SOAP       []SOAPSentence `json:"soap"`
}

type CodeRef struct {
	Code    string `json:"code"`
	Display string `json:"display"`
}

// Status adalah isi GET /health ai-backend untuk halaman sistem.
type Status struct {
	Knowledge   map[string]any `json:"knowledge,omitempty"`
	Reachable   bool           `json:"reachable"`
	STT         map[string]any `json:"stt,omitempty"`
	LLM         map[string]any `json:"llm,omitempty"`
	Terminology []struct {
		Code    string `json:"code"`
		Version string `json:"version"`
		Count   int    `json:"count"`
	} `json:"terminology,omitempty"`
}

type Client struct {
	cfg  config.AI
	http *http.Client
}

func New(cfg config.AI) *Client {
	return &Client{cfg: cfg, http: &http.Client{Timeout: cfg.Timeout}}
}

func (c *Client) url(path string) string { return c.cfg.BaseURL + "/ai/v1" + path }

func (c *Client) do(ctx context.Context, req *http.Request, out any) error {
	req.Header.Set(HeaderServiceKey, c.cfg.ServiceKey)
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return &Error{Code: "timeout"}
		}
		return &Error{Code: "connect"}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck
		return &Error{Code: "not_found"}
	}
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

// Only replay inference requests: they compute a result without changing the session.
// The original deadline bounds all attempts, including the wait for a local AI restart.
func (c *Client) infer(ctx context.Context, req *http.Request, out any) error {
	for attempt := 0; ; attempt++ {
		err := c.do(ctx, req, out)
		var failure *Error
		if attempt >= 7 || ctx.Err() != nil || !errors.As(err, &failure) {
			return err
		}
		switch failure.Code {
		case "connect", "http_502", "http_503", "http_504":
		default:
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second << min(attempt, 4)):
		}
		body, err := req.GetBody()
		if err != nil {
			return &Error{Code: "read_request"}
		}
		req = req.Clone(ctx)
		req.Body = body
	}
}

func (c *Client) postJSON(ctx context.Context, path string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return &Error{Code: "encode"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(path), bytes.NewReader(b))
	if err != nil {
		return &Error{Code: "request"}
	}
	req.Header.Set("Content-Type", "application/json")
	return c.infer(ctx, req, out)
}

// Transcribe mengunggah satu berkas audio. Pratinjau (mode selain penuh) memakai batas waktu pendek.
func (c *Client) Transcribe(ctx context.Context, path string, mode Mode) (TranscribeResult, error) {
	timeout := c.cfg.Timeout
	if mode != ModeFull {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	f, err := os.Open(path)
	if err != nil {
		return TranscribeResult{}, &Error{Code: "open_audio"}
	}
	defer f.Close()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		return TranscribeResult{}, &Error{Code: "multipart"}
	}
	if _, err := io.Copy(part, f); err != nil {
		return TranscribeResult{}, &Error{Code: "read_audio"}
	}
	if err := mw.WriteField("mode", string(mode)); err != nil {
		return TranscribeResult{}, &Error{Code: "multipart"}
	}
	if err := mw.Close(); err != nil {
		return TranscribeResult{}, &Error{Code: "multipart"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/transcribe"), &buf)
	if err != nil {
		return TranscribeResult{}, &Error{Code: "request"}
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	var out TranscribeResult
	send := c.do
	if mode == ModeFull {
		send = c.infer
	}
	if err := send(ctx, req, &out); err != nil {
		return TranscribeResult{}, err
	}
	return out, nil
}

// Analyze menjalankan ekstraksi + validator + pemetaan kode + draf SOAP di ai-backend.
func (c *Client) Analyze(ctx context.Context, req AnalyzeRequest) (AnalyzeResult, error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	var out AnalyzeResult
	if err := c.postJSON(ctx, "/analyze", req, &out); err != nil {
		return AnalyzeResult{}, err
	}
	return out, nil
}

func (c *Client) SearchCodes(ctx context.Context, system, q string, limit int) ([]CodeRef, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/terminology/"+url.PathEscape(system)+"/search?q="+url.QueryEscape(q)+"&limit="+strconv.Itoa(limit)), nil)
	if err != nil {
		return nil, &Error{Code: "request"}
	}
	var out []CodeRef
	if err := c.do(ctx, req, &out); err != nil {
		return nil, err
	}
	return out, nil
}

type GuidelineExcerpt struct {
	Quote   string `json:"quote"`
	Page    int    `json:"page"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Version string `json:"version"`
}
type CodeReference struct {
	Title      string             `json:"title"`
	Notation   string             `json:"notation"`
	Chapter    string             `json:"chapter"`
	URL        string             `json:"url"`
	VerifiedAt string             `json:"verified_at"`
	Guidelines []GuidelineExcerpt `json:"guidelines"`
}

func (c *Client) Reference(ctx context.Context, system, code string) (*CodeReference, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/terminology/"+url.PathEscape(system)+"/reference/"+url.PathEscape(code)), nil)
	if err != nil {
		return nil, err
	}
	var result CodeReference
	if err = c.do(ctx, req, &result); err != nil {
		var ae *Error
		if errors.As(err, &ae) && ae.Code == "not_found" {
			return nil, nil
		}
		return nil, err
	}
	return &result, nil
}

// CodeExists mengembalikan nil bila kode tidak ada di tabel resmi.
func (c *Client) CodeExists(ctx context.Context, system, code string) (*CodeRef, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/terminology/"+url.PathEscape(system)+"/codes/"+url.PathEscape(code)), nil)
	if err != nil {
		return nil, &Error{Code: "request"}
	}
	var out CodeRef
	err = c.do(ctx, req, &out)
	var ae *Error
	if errors.As(err, &ae) && ae.Code == "not_found" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Warmup meminta STT memuat model (galat diabaikan; pratinjau bersifat opsional).
func (c *Client) Warmup(ctx context.Context) { c.postQuiet(ctx, "/warmup") }

// Unload meminta ai-backend membebaskan VRAM (galat diabaikan).
func (c *Client) Unload(ctx context.Context) { c.postQuiet(ctx, "/unload") }

func (c *Client) postQuiet(ctx context.Context, path string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(path), nil)
	if err != nil {
		return
	}
	_ = c.do(ctx, req, nil)
}

// Health membaca status ai-backend; Reachable false bila tidak terjangkau.
func (c *Client) Health(ctx context.Context) Status {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/health"), nil)
	if err != nil {
		return Status{}
	}
	var st Status
	if err := c.do(ctx, req, &st); err != nil {
		return Status{}
	}
	st.Reachable = true
	return st
}

func (c *Client) Ping(ctx context.Context) error {
	if !c.Health(ctx).Reachable {
		return errors.New("ai-backend tidak terjangkau")
	}
	return nil
}

// StreamURL: alamat WebSocket pratinjau transkrip di ai-backend (ws:// atau wss:// mengikuti skema HTTP-nya).
func (c *Client) StreamURL() string {
	u := c.cfg.BaseURL
	scheme := "ws"
	if strings.HasPrefix(u, "https://") {
		scheme = "wss"
	}
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	return scheme + "://" + u + "/ai/v1/stream"
}

// StreamHeader: header autentikasi untuk dial WebSocket.
func (c *Client) StreamHeader() http.Header {
	return http.Header{HeaderServiceKey: {c.cfg.ServiceKey}}
}
