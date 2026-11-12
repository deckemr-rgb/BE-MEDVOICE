package observability_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/observability"
	"medvoice-server/internal/pkg/response"
)

// capture adalah transport Sentry palsu yang menampung event yang akan dikirim.
type capture struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (c *capture) Flush(time.Duration) bool              { return true }
func (c *capture) FlushWithContext(context.Context) bool { return true }
func (c *capture) Configure(sentry.ClientOptions)        {}
func (c *capture) Close()                                {}
func (c *capture) SendEvent(e *sentry.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}
func (c *capture) all() []*sentry.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*sentry.Event(nil), c.events...)
}

// withSentry memasang klien Sentry global dengan BeforeSend produksi dan transport palsu; dipulihkan saat tes selesai.
func withSentry(t *testing.T) *capture {
	t.Helper()
	tr := &capture{}
	require.NoError(t, observability.InitForTest(observability.Config{DSN: "https://public@example.invalid/1", Environment: "test"}, tr))
	t.Cleanup(func() { sentry.CurrentHub().BindClient(nil) })
	return tr
}

func logger(t *testing.T) (*slog.Logger, *strings.Builder) {
	t.Helper()
	var out strings.Builder
	base := slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})
	return slog.New(observability.NewSlogHandler(base)), &out
}

func TestInit(t *testing.T) {
	assert.NoError(t, observability.Init(observability.Config{}), "tanpa DSN: nonaktif, bukan error")
	assert.Empty(t, sentry.CurrentHub().Client().Options().Dsn, "dan tidak memasang klien berDSN")

	err := observability.Init(observability.Config{DSN: "bukan-dsn"})
	require.Error(t, err, "DSN salah format = kesalahan konfigurasi, gagal cepat")
	assert.Contains(t, err.Error(), "SENTRY_DSN")
}

func TestSlogBridge_SendsErrorsOnlyAndStillWritesTheLog(t *testing.T) {
	tr := withSentry(t)
	log, out := logger(t)
	ctx := context.Background()

	log.InfoContext(ctx, "info biasa")
	log.WarnContext(ctx, "peringatan")
	assert.Empty(t, tr.all(), "info dan warn tidak dikirim")

	log.ErrorContext(ctx, "request gagal", "request_id", "req-1", "code", "INTERNAL_ERROR", "error", errors.New("koneksi db putus"))

	events := tr.all()
	require.Len(t, events, 1)
	e := events[0]
	require.Len(t, e.Exception, 1)
	assert.Equal(t, "koneksi db putus", e.Exception[0].Value)
	assert.Equal(t, "req-1", e.Tags["request_id"])
	assert.Equal(t, "INTERNAL_ERROR", e.Tags["code"])
	assert.Equal(t, "request gagal", e.Tags["log"])
	assert.Equal(t, []string{"request gagal", "INTERNAL_ERROR"}, e.Fingerprint, "dikelompokkan menurut pesan + kode")
	assert.Equal(t, sentry.LevelError, e.Level)
	assert.Contains(t, out.String(), "request gagal", "log asli tetap tertulis")
	assert.Contains(t, out.String(), "info biasa")
}

func TestSlogBridge_DropsNonAllowlistedAttributes(t *testing.T) {
	tr := withSentry(t)
	log, _ := logger(t)

	log.ErrorContext(context.Background(), "gagal menyimpan",
		"patient_name", "Budi Santoso", "nik", "3201010101010001", "key", "documents/rm-001.pdf", "request_id", "req-2",
		"error", errors.New("boom"))

	events := tr.all()
	require.Len(t, events, 1)
	raw := fmt.Sprintf("%+v", events[0])
	for _, secret := range []string{"Budi Santoso", "3201010101010001", "rm-001.pdf"} {
		assert.NotContains(t, raw, secret, "atribut di luar daftar putih tidak boleh ikut")
	}
	assert.Equal(t, "req-2", events[0].Tags["request_id"])
}

func TestSlogBridge_MessageOnlyCanceledAndSkipped(t *testing.T) {
	tr := withSentry(t)
	log, _ := logger(t)
	ctx := context.Background()

	log.ErrorContext(ctx, "audit: entri tidak tersimpan di database", "component", "audit")
	require.Len(t, tr.all(), 1, "tanpa atribut error: dikirim sebagai pesan")
	assert.Equal(t, "audit: entri tidak tersimpan di database", tr.all()[0].Message)
	assert.Equal(t, "audit", tr.all()[0].Tags["component"])

	log.ErrorContext(ctx, "request gagal", "error", fmt.Errorf("query: %w", context.Canceled))
	assert.Len(t, tr.all(), 1, "klien memutus koneksi bukan kesalahan server")

	log.ErrorContext(ctx, "panic", observability.AttrSkip, true)
	assert.Len(t, tr.all(), 1, "catatan yang ditandai skip tidak dikirim lagi")

	child := log.With("component", "writer").With("error", errors.New("dari With"))
	child.ErrorContext(ctx, "gagal tulis")
	require.Len(t, tr.all(), 2, "atribut dari With ikut diproses")
	assert.Equal(t, "writer", tr.all()[1].Tags["component"])

	grouped := log.WithGroup("g").With("code", "RAHASIA")
	grouped.ErrorContext(ctx, "dalam grup")
	require.Len(t, tr.all(), 3)
	assert.NotContains(t, tr.all()[2].Tags, "code", "atribut dalam grup tidak pernah jadi tag")
}

func TestSlogBridge_DisabledSentryIsAPassThrough(t *testing.T) {
	sentry.CurrentHub().BindClient(nil)
	log, out := logger(t)
	assert.NotPanics(t, func() { log.Error("tetap tertulis", "error", errors.New("x")) })
	assert.Contains(t, out.String(), "tetap tertulis")
}

// ---- end-to-end lewat Gin: middleware Sentry + Recovery + response.Error ----

func newRouter(t *testing.T) (*gin.Engine, *capture) {
	t.Helper()
	tr := withSentry(t)
	log, _ := logger(t)
	slog.SetDefault(log) // response.Error memakai slog default
	t.Cleanup(func() { slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil))) })

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.RequestID(), middleware.Sentry(), middleware.Recovery(log), middleware.Logger(log)) // rantai seperti produksi
	r.POST("/api/v1/patients/:id/boom", func(c *gin.Context) {
		observability.SetUser(c.Request.Context(), "user-123")
		response.Error(c, errors.New("insert gagal untuk pasien 3201010101010001"))
	})
	r.GET("/api/v1/panic", func(c *gin.Context) { panic("meledak") })
	r.GET("/api/v1/notfound", func(c *gin.Context) {
		response.Error(c, errors.Join(errors.New("tidak ada")))
	})
	return r, tr
}

func do(r *gin.Engine, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestEndToEnd_ServerErrorIsReportedWithoutAnyRequestData(t *testing.T) {
	r, tr := newRouter(t)

	rec := do(r, http.MethodPost, "/api/v1/patients/abc-123/boom?nik=3201010101010001",
		`{"name":"Budi Santoso","nik":"3201010101010001"}`,
		map[string]string{"Authorization": "Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abcdefgh", "Cookie": "sid=rahasia", "X-Request-ID": "req-e2e"})

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	events := tr.all()
	require.Len(t, events, 1, "tepat satu event")
	e := events[0]

	assert.Equal(t, "req-e2e", e.Tags["request_id"])
	assert.Equal(t, "POST", e.Tags["method"])
	assert.Equal(t, "/api/v1/patients/:id/boom", e.Tags["route"], "pola rute, bukan URL berisi ID")
	assert.Equal(t, "POST /api/v1/patients/:id/boom", e.Transaction)
	assert.Equal(t, "user-123", e.User.ID)
	assert.Empty(t, e.User.Username+e.User.Email+e.User.IPAddress, "pengguna hanya ID")
	assert.Nil(t, e.Request, "tidak ada data request")

	raw := fmt.Sprintf("%+v", e)
	for _, leak := range []string{"3201010101010001", "Budi Santoso", "abc-123", "rahasia", "eyJhbGci", "Bearer"} {
		assert.NotContains(t, raw, leak, "tidak boleh bocor: "+leak)
	}
	require.Len(t, e.Exception, 1)
	assert.Contains(t, e.Exception[0].Value, "[REDACTED]", "NIK di pesan error disamarkan")
}

func TestEndToEnd_PanicIsReportedExactlyOnceWithAStack(t *testing.T) {
	r, tr := newRouter(t)

	rec := do(r, http.MethodGet, "/api/v1/panic", "", map[string]string{"X-Request-ID": "req-panic"})

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "INTERNAL_ERROR", "respons klien tidak berubah")
	assert.NotContains(t, rec.Body.String(), "meledak", "detail panic tidak bocor ke klien")
	events := tr.all()
	require.Len(t, events, 1, "panic tidak terkirim dua kali (jalur panic + jalur slog)")
	require.NotEmpty(t, events[0].Exception)
	assert.Contains(t, events[0].Exception[0].Value, "meledak")
	assert.Contains(t, events[0].Exception[0].Value, "panic:", "panic non-error dibungkus agar jelas asalnya")
	assert.NotNil(t, events[0].Exception[0].Stacktrace, "panic membawa stack")
	assert.Equal(t, "req-panic", events[0].Tags["request_id"])
	assert.Equal(t, "/api/v1/panic", events[0].Tags["route"])
}

func TestEndToEnd_ClientErrorsAreNotReported(t *testing.T) {
	r, tr := newRouter(t)
	r.GET("/api/v1/invalid", func(c *gin.Context) { response.Error(c, apperror.Invalid("VALIDATION_ERROR", "input salah")) })
	r.GET("/api/v1/missing", func(c *gin.Context) {
		response.Error(c, apperror.NotFound("PATIENT_NOT_FOUND", "pasien tidak ditemukan"))
	})
	r.GET("/api/v1/conflict", func(c *gin.Context) { response.Error(c, apperror.Conflict("X_CONFLICT", "bentrok")) })

	assert.Equal(t, http.StatusBadRequest, do(r, http.MethodGet, "/api/v1/invalid", "", nil).Code)
	assert.Equal(t, http.StatusNotFound, do(r, http.MethodGet, "/api/v1/missing", "", nil).Code)
	assert.Equal(t, http.StatusConflict, do(r, http.MethodGet, "/api/v1/conflict", "", nil).Code)
	assert.Equal(t, http.StatusNotFound, do(r, http.MethodGet, "/tidak/ada", "", nil).Code)

	assert.Empty(t, tr.all(), "400/404/409 adalah kesalahan klien, bukan server: tidak dikirim")
}

func TestEndToEnd_RequestHubsDoNotLeakBetweenRequests(t *testing.T) {
	r, tr := newRouter(t)
	do(r, http.MethodPost, "/api/v1/patients/1/boom", "", map[string]string{"X-Request-ID": "req-a"})
	r.GET("/api/v1/other", func(c *gin.Context) { response.Error(c, errors.New("lain")) })
	do(r, http.MethodGet, "/api/v1/other", "", map[string]string{"X-Request-ID": "req-b"})

	events := tr.all()
	require.Len(t, events, 2)
	assert.Equal(t, "req-b", events[1].Tags["request_id"])
	assert.Empty(t, events[1].User.ID, "pengguna request pertama tidak terbawa ke request kedua")
	assert.Equal(t, "/api/v1/other", events[1].Tags["route"])
}
