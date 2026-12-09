package aiclient

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"medvoice-server/internal/pkg/config"
)

func TestInferenceAfterTemporaryOutage(t *testing.T) {
	for _, path := range []string{"/transcribe", "/analyze"} {
		t.Run(path, func(t *testing.T) {
			var first []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || len(body) == 0 || r.URL.Path != "/ai/v1"+path {
					t.Errorf("unexpected inference request at %s", r.URL.Path)
				}
				if first == nil {
					first = body
					if path == "/transcribe" {
						conn, _, err := http.NewResponseController(w).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						conn.Close()
						return
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if !bytes.Equal(first, body) {
					t.Error("inference input changed after reconnect")
				}
				fmt.Fprint(w, `{"model":"test"}`)
			}))
			defer server.Close()
			c := New(config.AI{BaseURL: server.URL, Timeout: 5 * time.Second})
			if path == "/analyze" {
				out, err := c.Analyze(context.Background(), AnalyzeRequest{})
				if err != nil || out.Model != "test" {
					t.Fatalf("analysis failed to recover: %v", err)
				}
				return
			}
			audio := filepath.Join(t.TempDir(), "fixture.wav")
			if err := os.WriteFile(audio, []byte("synthetic audio"), 0600); err != nil {
				t.Fatal(err)
			}
			out, err := c.Transcribe(context.Background(), audio, ModeFull)
			if err != nil || out.Model != "test" {
				t.Fatalf("transcription failed to recover: %v", err)
			}
		})
	}
}
