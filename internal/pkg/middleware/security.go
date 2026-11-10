package middleware

import (
	"fmt"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// apiCSP untuk respons JSON: tidak ada sumber daya apa pun yang boleh dimuat atau di-frame.
	apiCSP = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

	// docsCSP untuk Swagger UI (skrip dan gaya inline).
	docsCSP = "default-src 'self'; script-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net; " +
		"style-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net; font-src 'self' data:; img-src 'self' data: blob: https:; " +
		"connect-src 'self'; worker-src 'self' blob:; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
)

type SecurityHeadersConfig struct {
	// HSTS mengaktifkan Strict-Transport-Security pada request HTTPS; aktifkan di production.
	HSTS       bool
	HSTSMaxAge time.Duration
	// DocsPrefixes: path yang memakai CSP longgar (mis. "/swagger").
	DocsPrefixes []string
	// UIPrefix: path UI yang dilayani server sendiri (widget boleh disematkan oleh origin RS yang terdaftar).
	UIPrefix string
	// FrameAncestors mengembalikan origin yang boleh menyematkan UI (dibaca per request karena daftar RS berubah).
	FrameAncestors func() []string
}

// SecurityHeaders menambahkan header pengamanan standar ke setiap respons; dipasang sebelum handler agar ikut pada error.
func SecurityHeaders(cfg SecurityHeadersConfig) gin.HandlerFunc {
	maxAge := cfg.HSTSMaxAge
	if maxAge <= 0 {
		maxAge = 365 * 24 * time.Hour
	}
	hsts := fmt.Sprintf("max-age=%d", int64(maxAge.Seconds()))

	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Permitted-Cross-Domain-Policies", "none")

		path := c.Request.URL.Path
		switch {
		case isPrefixed(path, cfg.DocsPrefixes):
			h.Set("Content-Security-Policy", docsCSP)
		case cfg.UIPrefix != "" && isPrefixed(path, []string{cfg.UIPrefix}):
			ancestors := "'self'"
			if cfg.FrameAncestors != nil {
				if list := cfg.FrameAncestors(); len(list) > 0 {
					ancestors += " " + strings.Join(list, " ")
				}
			}
			host := c.Request.Host
			h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; "+
				"media-src 'self' blob:; connect-src 'self' ws://"+host+" wss://"+host+"; frame-ancestors "+ancestors)
			h.Set("Cache-Control", "no-store")
		default:
			h.Set("Content-Security-Policy", apiCSP)
			h.Set("X-Frame-Options", "DENY")
			h.Set("Cache-Control", "no-store")
			h.Set("Pragma", "no-cache")
		}
		if cfg.HSTS && isHTTPS(c) {
			h.Set("Strict-Transport-Security", hsts)
		}
		c.Next()
	}
}

func isPrefixed(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

func isHTTPS(c *gin.Context) bool {
	return c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")
}
