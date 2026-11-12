package middleware

import (
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/observability"
)

// Logger mencatat setiap request. Query string tidak dicatat karena bisa berisi data pasien. Pemanggil dikenali lewat
// ID (pengguna dan RS), bukan nama atau email.
func Logger(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		status := c.Writer.Status()
		level := slog.LevelInfo
		switch {
		case status >= 500:
			level = slog.LevelError
		case status >= 400:
			level = slog.LevelWarn
		}
		attrs := []slog.Attr{
			slog.String("request_id", GetRequestID(c)),
			slog.String("method", c.Request.Method),
			slog.String("route", c.FullPath()),
			slog.Int("status", status),
			slog.Duration("latency", time.Since(start)),
			slog.String("client_ip", c.ClientIP()),
		}
		if observability.Enabled() {
			// Log akses bukan error tersendiri: penyebabnya sudah dikirim ke Sentry oleh response.Error atau Recovery.
			// Tanpa penanda ini setiap respons 5xx terhitung dua kali.
			attrs = append(attrs, slog.Bool(observability.AttrSkip, true))
		}
		if p, ok := PrincipalFrom(c); ok { // kosong untuk rute publik dan request yang ditolak sebelum dikenali
			attrs = append(attrs, slog.String("client_id", p.ClientID.String()), slog.String("auth", p.Kind))
			if p.IsUser() {
				attrs = append(attrs, slog.String("user_id", p.UserID.String()))
			}
		}
		log.LogAttrs(c.Request.Context(), level, "http request", attrs...)
	}
}

// Sentry menyiapkan hub per request (tag request_id, method, route; nama transaksi "METHOD /rute/:param"). Pasang
// setelah RequestID dan sebelum Recovery. Tidak menempelkan data request apa pun: hanya metadata di atas.
func Sentry() gin.HandlerFunc {
	return func(c *gin.Context) {
		route := c.FullPath() // pola rute (sudah terpetakan saat handler berjalan); kosong untuk 404
		if route == "" {
			route = "unmatched"
		}
		ctx := observability.WithRequestHub(c.Request.Context(), map[string]string{
			"request_id": GetRequestID(c), "method": c.Request.Method, "route": route,
		}, c.Request.Method+" "+route)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// Recovery menangkap panic dan mengembalikan 500 dengan format respons standar.
func Recovery(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				// Panic dikirim ke Sentry dengan stack-nya sendiri; catatan log di bawah ditandai agar tidak ikut
				// terkirim lagi lewat handler slog.
				sent := observability.RecoverPanic(c.Request.Context(), rec)
				log.ErrorContext(c.Request.Context(), "panic", "request_id", GetRequestID(c), "panic", rec, "stack", string(debug.Stack()),
					observability.AttrSkip, sent)
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": gin.H{
					"code":       "INTERNAL_ERROR",
					"message":    "terjadi kesalahan pada server",
					"request_id": GetRequestID(c),
				}})
			}
		}()
		c.Next()
	}
}
