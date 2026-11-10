// Package testutil berisi helper bersama untuk unit test.
package testutil

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"medvoice-server/internal/pkg/middleware"
)

// Envelope mencerminkan response.Envelope dengan Data bertipe untuk assertion.
type Envelope[T any] struct {
	Data  T `json:"data"`
	Error *struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	} `json:"error"`
}

// NewRouter membuat engine Gin mode test dengan middleware dasar.
func NewRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.RequestID())
	return r
}

// WithPrincipal menyuntik principal (menggantikan Authenticate di test).
func WithPrincipal(p middleware.Principal) gin.HandlerFunc {
	return func(c *gin.Context) {
		middleware.SetPrincipal(c, p)
		c.Next()
	}
}

// UserPrincipal: pengguna login pada RS acak dengan peran tertentu.
func UserPrincipal(role string) middleware.Principal {
	return middleware.Principal{Kind: middleware.KindUser, ClientID: uuid.New(), ClientName: "rs-uji", Adapter: "mock",
		UserID: uuid.New(), Username: "tester", SimrsUserID: "D-1", Role: role, RateLimit: 1000}
}

// APIKeyPrincipal: server RS lewat kunci API.
func APIKeyPrincipal() middleware.Principal {
	return middleware.Principal{Kind: middleware.KindAPIKey, ClientID: uuid.New(), ClientName: "rs-uji", Adapter: "mock", RateLimit: 1000}
}

// Do mengirim request ke handler tanpa membuka port.
func Do(t *testing.T, h http.Handler, method, path string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// DoJSON meng-encode payload sebagai JSON lalu mengirim request.
func DoJSON(t *testing.T, h http.Handler, method, path string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		body = bytes.NewReader(b)
	}
	return Do(t, h, method, path, body, "application/json")
}

// Decode mem-parse body respons ke Envelope[T].
func Decode[T any](t *testing.T, rec *httptest.ResponseRecorder) Envelope[T] {
	t.Helper()
	var env Envelope[T]
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode respons %q: %v", rec.Body.String(), err)
	}
	return env
}
