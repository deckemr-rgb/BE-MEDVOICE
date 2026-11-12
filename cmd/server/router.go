package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	_ "medvoice-server/docs" // spesifikasi OpenAPI hasil generate Swaggo (make swag)

	"medvoice-server/internal/features/audit"
	"medvoice-server/internal/features/auth"
	"medvoice-server/internal/features/consult"
	"medvoice-server/internal/features/health"
	"medvoice-server/internal/features/tenant"
	"medvoice-server/internal/features/users"
	"medvoice-server/internal/features/visits"
	"medvoice-server/internal/pkg/aiclient"
	"medvoice-server/internal/pkg/config"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/swagger"
)

// newRouter merakit middleware dan semua fitur. Fitur baru didaftarkan di sini.
func newRouter(cfg config.Config, log *slog.Logger, pool *pgxpool.Pool, ai *aiclient.Client, a *app) (*gin.Engine, error) {
	if cfg.IsProduction() {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	// Tanpa daftar ini gin mempercayai X-Forwarded-For dari siapa pun: IP di audit trail dan pembatas login bisa dipalsukan.
	if err := r.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		log.Error("TRUSTED_PROXIES tidak valid, tidak ada proxy yang dipercaya", "error", err)
		_ = r.SetTrustedProxies(nil)
	}
	r.MaxMultipartMemory = 8 << 20 // bagian multipart di atas ini ditulis ke berkas sementara, bukan memori

	r.Use(
		middleware.RequestID(),
		middleware.Sentry(), // hub per request; tidak berefek bila SENTRY_DSN kosong
		middleware.SecurityHeaders(middleware.SecurityHeadersConfig{
			HSTS: cfg.IsProduction(), DocsPrefixes: []string{"/swagger"}, UIPrefix: "/ui",
			FrameAncestors: func() []string { return a.origins.List(nil) },
		}),
		middleware.Recovery(log),
		middleware.Logger(log),
		// Sebelum Authenticate: preflight dijawab di sini karena browser tidak mengirim kredensial.
		middleware.CORS(a.origins, 10*time.Minute),
	)

	health.RegisterRoutes(r, health.NewHandler(map[string]health.Checker{"postgres": pool}, map[string]health.Checker{"ai_backend": ai}))
	if cfg.DocsEnabled {
		swagger.Register(r)
	}

	v1 := r.Group("/api/v1") // publik: login, WebSocket pratinjau (autentikasi lewat pesan pertama)
	// Kata sandi sementara: hanya profil, ganti kata sandi, dan logout yang boleh sampai pengguna menggantinya.
	authed := v1.Group("", middleware.Authenticate(a.auth, a.origins, a.limiter),
		middleware.RequirePasswordChanged("/api/v1/me", "/api/v1/me/password", "/api/v1/auth/logout"))

	auth.RegisterRoutes(v1, authed, auth.NewHandler(a.auth))
	users.RegisterRoutes(v1, authed, users.NewHandler(a.users))
	tenant.RegisterRoutes(authed, tenant.NewHandler(a.tenant))
	consult.RegisterRoutes(authed, consult.NewHandler(a.consult))
	visits.RegisterRoutes(authed, visits.NewHandler(a.visits))
	consult.RegisterLiveRoutes(v1, consult.NewLiveHandler(a.consult, ai, a.auth, a.origins, a.limiter))
	audit.RegisterRoutes(authed, audit.NewHandler(a.audit))

	// UI (frontend/dist) biasanya dilayani nginx; di sini hanya bila UI_DIR di-set (dev tanpa nginx) agar UI dan API satu origin.
	if cfg.UIDir != "" {
		if st, err := os.Stat(filepath.Join(cfg.UIDir, "index.html")); err == nil && !st.IsDir() {
			r.Static("/ui", cfg.UIDir)
		} else {
			log.Warn("UI_DIR tidak berisi index.html; UI tidak dilayani", "dir", cfg.UIDir)
		}
	}
	return r, nil
}
