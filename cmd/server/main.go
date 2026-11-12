// Command server menjalankan HTTP API MedVoice (backend Go): auth, rumah sakit & pengguna, sesi konsultasi,
// review/persetujuan SOAP, integrasi SIMRS, webhook, dan audit. Kecerdasan (STT, LLM, validator, kode) ada di ai-backend.
//
//	@title						MedVoice API
//	@version					0.1.0
//	@description				Pengelola platform dapat bekerja di dalam sebuah RS dengan header `X-MedVoice-Hospital: <id RS>` (lihat README).
//	@description				Backend MedVoice: auth, rumah sakit, sesi konsultasi, review SOAP, integrasi SIMRS. Memanggil ai-backend untuk STT/LLM.
//	@BasePath					/
//	@schemes					http https
//	@securityDefinitions.apikey	BearerAuth
//	@in							header
//	@name						Authorization
//	@description				Format: "Bearer {access_token}" (login pengguna atau token widget)
//	@securityDefinitions.apikey	ApiKeyAuth
//	@in							header
//	@name						X-API-Key
//	@description				Kunci API server rumah sakit (integrasi SIMRS)
//	@tag.name					auth
//	@tag.description			Login, logout, dan pengajuan lupa kata sandi
//	@tag.name					users
//	@tag.description			Profil dan manajemen pengguna (izin user:manage; pengelola platform untuk RS mana pun)
//	@tag.name					sessions
//	@tag.description			Sesi konsultasi: consent, audio, pipeline, review, SOAP, kode, kirim ke SIMRS
//	@tag.name					roles
//	@tag.description			Peran dan izin (RBAC): peran bawaan dan peran buatan rumah sakit
//	@tag.name					visits
//	@tag.description			Unit/poli dan antrean kunjungan pasien (admin RS; sinkronisasi dari SIMRS lewat kunci API)
//	@tag.name					terminology
//	@tag.description			Pencarian kode (diteruskan ke ai-backend)
//	@tag.name					admin
//	@tag.description			Admin RS: integrasi SIMRS, kunci API, webhook, pengaturan, pengiriman
//	@tag.name					platform
//	@tag.description			Superadmin: rumah sakit, pengguna RS mana pun, dan status sistem
//	@tag.name					audit
//	@tag.description			Audit log
//	@tag.name					health
//	@tag.description			Liveness & readiness probe
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // zona waktu tersedia walau image tanpa tzdata

	"github.com/jackc/pgx/v5/pgxpool"

	"medvoice-server/internal/pkg/aiclient"
	"medvoice-server/internal/pkg/config"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/logger"
	"medvoice-server/internal/pkg/observability"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server berhenti", "error", err)
		observability.Flush(2 * time.Second) // proses segera berhenti: kirim dulu event yang tertahan
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := logger.New(cfg.AppEnv)
	if err := observability.Init(observability.Config{DSN: cfg.Sentry.DSN, Environment: cfg.Sentry.Environment, Release: cfg.Sentry.Release}); err != nil {
		return err
	}
	if cfg.Sentry.DSN != "" {
		// Setiap log berlevel Error ikut ke Sentry; handler asli tetap menulis ke stdout seperti biasa.
		log = slog.New(observability.NewSlogHandler(log.Handler()))
		defer observability.Flush(2 * time.Second)
		log.Info("sentry aktif", "environment", cfg.Sentry.Environment, "release", cfg.Sentry.Release)
	}
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := waitFor(ctx, log, "postgres", func(ctx context.Context) (*pgxpool.Pool, error) {
		return database.NewPool(ctx, cfg.DatabaseURL)
	})
	if err != nil {
		return err
	}
	defer pool.Close()

	ai := aiclient.New(cfg.AI)
	if err := ai.Ping(ctx); err != nil {
		// ai-backend boleh menyusul: sesi tetap bisa dibuat; pipeline akan gagal dengan kode ai_connect sampai ia naik.
		log.Warn("ai-backend belum terjangkau; pratinjau dan pipeline menunggu sampai ia naik", "url", cfg.AI.BaseURL)
	}

	app, err := buildApp(cfg, log, pool, ai)
	if err != nil {
		return err
	}
	stopWorker := app.worker.Start(ctx)
	defer stopWorker() // menunggu pipeline yang sedang berjalan selesai, sebelum pool ditutup (defer LIFO)

	router, err := newRouter(cfg, log, pool, ai, app)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("server berjalan", "addr", cfg.HTTPAddr, "env", cfg.AppEnv, "docs", cfg.DocsEnabled, "ai_backend", cfg.AI.BaseURL)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	log.Info("mematikan server...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

const (
	dependencyWaitTimeout   = 60 * time.Second
	dependencyRetryInterval = 2 * time.Second
)

// waitFor mengulang connect sampai berhasil atau timeout, sehingga server tidak crash bila dijalankan sedikit lebih
// cepat daripada dependensinya (mis. di docker compose).
func waitFor[T any](ctx context.Context, log *slog.Logger, name string, connect func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, dependencyWaitTimeout)
	defer cancel()
	for {
		v, err := connect(ctx)
		if err == nil {
			log.Info("dependensi siap", "name", name)
			return v, nil
		}
		log.Warn("menunggu dependensi", "name", name, "error", err)
		select {
		case <-ctx.Done():
			var zero T
			return zero, fmt.Errorf("%s tidak siap setelah %s: %w", name, dependencyWaitTimeout, err)
		case <-time.After(dependencyRetryInterval):
		}
	}
}
