package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"medvoice-server/internal/features/audit"
	"medvoice-server/internal/features/auth"
	"medvoice-server/internal/features/consult"
	"medvoice-server/internal/features/tenant"
	"medvoice-server/internal/features/users"
	"medvoice-server/internal/features/visits"
	"medvoice-server/internal/pkg/aiclient"
	"medvoice-server/internal/pkg/apikey"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/config"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/ratelimit"
	"medvoice-server/internal/pkg/simrs"
	"medvoice-server/internal/pkg/token"
	"medvoice-server/internal/pkg/webhook"
)

// app adalah semua service yang dirakit sekali dan dipakai router + worker.
type app struct {
	auth    auth.Service
	users   users.Service
	tenant  tenant.Service
	consult consult.Service
	visits  visits.Service
	audit   audit.Service
	origins *middleware.Origins
	limiter *ratelimit.Limiter
	keys    *apikey.Hasher
	worker  *consult.Worker
}

// buildApp merakit fitur. Fitur tidak saling mengimpor: keterkaitannya lewat interface kecil di sisi pemakai, dengan
// tipe dari pkg/identity, dan adapter kecil di berkas ini.
//
//	auth    ──(UserDirectory)──▶ users      (akun, login)
//	auth    ──(ClientDirectory)─▶ tenant     (RS, kunci API)
//	consult ──(Users)───────────▶ users      (dokter dari kunci API)
//	consult ──(Tokens)──────────▶ auth       (token widget)
//	consult ──(simrs.Adapter)───▶ visits     (adapter "internal": antrean & pasien dari database)
//	tenant  ──(AdminCreator)────▶ users      (admin pertama RS)
//	tenant  ──(Transcripts)─────▶ consult    (retensi transkrip)   <- siklus tenant↔consult diputus dengan lazyTranscripts
func buildApp(cfg config.Config, log *slog.Logger, pool *pgxpool.Pool, ai *aiclient.Client) (*app, error) {
	tokens, err := token.NewManager(cfg.Auth.JWTSecret, cfg.Auth.JWTIssuer)
	if err != nil {
		return nil, err
	}
	keys, err := apikey.New(cfg.Auth.APIKeyPepper)
	if err != nil {
		return nil, err
	}
	limiter := ratelimit.New(time.Minute)
	auditRepo := audit.NewRepository(pool)
	// Adapter bawaan "internal": antrean dan data pasien dari database (fitur visits). Adapter SIMRS lain ditambahkan di sini.
	visitsRepo := visits.NewRepository(pool, auditRepo)
	adapters := simrs.NewRegistry(visits.NewAdapter(visitsRepo, cfg.Location))
	if cfg.SatuSehat.Enabled() {
		refs, err := simrs.NewFileRefsResolver(cfg.SatuSehat.RefsPath)
		if err != nil {
			return nil, fmt.Errorf("konfigurasi referensi SATUSEHAT: %w", err)
		}
		adapters.Register(simrs.NewSatuSehat(simrs.SatuSehatConfig{
			BaseURL: cfg.SatuSehat.BaseURL, AuthURL: cfg.SatuSehat.AuthURL,
			ClientID: cfg.SatuSehat.ClientID, ClientSecret: cfg.SatuSehat.ClientSecret, Refs: refs,
		}))
	}

	usersSvc := users.NewService(users.NewRepository(pool), auditRepo, limiter)
	transcripts := &lazyTranscripts{}
	origins := middleware.NewOrigins(middleware.CORSConfig{Static: cfg.CORS.AllowedOrigins})
	tenantSvc := tenant.NewService(tenant.Deps{
		Repo: tenant.NewRepository(pool), Adapters: adapters, Keys: keys, Audit: auditRepo,
		Admins: adminCreator{usersSvc}, Transcripts: transcripts, Probes: aiProbes{ai},
		Defaults: tenant.DefaultsFrom(cfg), OnOriginsChanged: origins.Invalidate,
	})
	origins.SetSource(tenantSvc)

	authSvc, err := auth.NewService(auth.Deps{Users: usersSvc, Clients: tenantSvc, Tokens: tokens, Keys: keys, Audit: auditRepo, Limiter: limiter, Config: cfg.Auth})
	if err != nil {
		return nil, err
	}

	settings := consult.Settings{AudioDir: cfg.Audio.Dir, MaxAudioBytes: cfg.Audio.MaxSizeBytes, KeepAudio: cfg.Audio.KeepAudio,
		RetentionDays: cfg.Retention.TranscriptDays, Location: cfg.Location}
	consultRepo := consult.NewRepository(pool, auditRepo)
	consultSvc := consult.NewService(consult.Deps{Repo: consultRepo, AI: ai, Adapters: adapters, Users: usersSvc, Tokens: authSvc, Settings: settings})
	transcripts.set(consultSvc)

	pipeline := consult.NewPipeline(consultRepo, ai, settings, log)
	visitsSvc := visits.NewService(visitsRepo, cfg.Location, cfg.Retention.TranscriptDays)
	worker := consult.NewWorker(consultRepo, pipeline, webhook.NewSender(10*time.Second), keys, log, consult.WorkerConfig{
		Concurrency: cfg.Worker.Concurrency, PollInterval: cfg.Worker.PollInterval, AudioDir: cfg.Audio.Dir,
		ExtraPurge: visitsSvc.PurgeExpired,
	})

	return &app{auth: authSvc, users: usersSvc, tenant: tenantSvc, consult: consultSvc, visits: visitsSvc, audit: audit.NewService(auditRepo),
		origins: origins, limiter: limiter, keys: keys, worker: worker}, nil
}

// adminCreator memenuhi tenant.AdminCreator dengan service users (admin pertama RS pada transaksi pembuatan RS).
type adminCreator struct{ users users.Service }

func (a adminCreator) CreateAdmin(ctx context.Context, db database.DBTX, by auditlog.Actor, clientID uuid.UUID, req tenant.AdminRequest) (tenant.CreatedUser, error) {
	out, err := a.users.CreateIn(ctx, db, by, clientID, users.CreateRequest{DisplayName: req.DisplayName, Email: req.Email, NIP: req.NIP,
		Password: req.Password, Role: middleware.RoleAdmin})
	if err != nil {
		return tenant.CreatedUser{}, err
	}
	return tenant.CreatedUser{ID: out.ID, Username: out.Username, TemporaryPassword: out.TemporaryPassword}, nil
}

// lazyTranscripts memutus siklus tenant -> consult -> auth -> tenant: diisi setelah consult dirakit.
type lazyTranscripts struct {
	mu  sync.RWMutex
	svc consult.Service
}

func (l *lazyTranscripts) set(s consult.Service) {
	l.mu.Lock()
	l.svc = s
	l.mu.Unlock()
}

func (l *lazyTranscripts) Purge(ctx context.Context, clientID uuid.UUID) (int, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.svc.Purge(ctx, clientID)
}

func (l *lazyTranscripts) ApplyRetention(ctx context.Context, clientID uuid.UUID, days int) (int64, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.svc.ApplyRetention(ctx, clientID, days)
}

// aiProbes memenuhi tenant.Probes.
type aiProbes struct{ ai *aiclient.Client }

func (p aiProbes) Health(ctx context.Context) aiclient.Status { return p.ai.Health(ctx) }
