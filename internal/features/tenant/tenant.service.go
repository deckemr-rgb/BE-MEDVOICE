package tenant

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"medvoice-server/internal/pkg/apikey"
	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/config"
	"medvoice-server/internal/pkg/simrs"
)

var hospitalNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{2,59}$`)

// Defaults adalah nilai bawaan server yang ditampilkan/dipakai bila RS tidak menimpanya.
type Defaults struct {
	RetentionDays   int
	SessionMinutes  int
	KeepAudio       bool
	MaxAudioMB      int64
	LoginRatePerMin int
	AIBackendURL    string
}

func DefaultsFrom(cfg config.Config) Defaults {
	return Defaults{RetentionDays: cfg.Retention.TranscriptDays, SessionMinutes: int(cfg.Auth.AccessTokenTTL.Minutes()), KeepAudio: cfg.Audio.KeepAudio,
		MaxAudioMB: cfg.Audio.MaxSizeBytes >> 20, LoginRatePerMin: cfg.Auth.LoginRatePerMin, AIBackendURL: cfg.AI.BaseURL}
}

type Deps struct {
	Repo        Repository
	Adapters    *simrs.Registry
	Keys        *apikey.Hasher
	Audit       auditlog.Recorder
	Admins      AdminCreator
	Transcripts Transcripts
	Probes      Probes
	Defaults    Defaults
	// OnOriginsChanged dipanggil setelah origin RS berubah agar cache CORS dibuang.
	OnOriginsChanged func()
}

type service struct {
	Deps
	now func() time.Time
}

func NewService(d Deps) Service {
	return &service{Deps: d, now: time.Now}
}

func (s *service) Integration(ctx context.Context, clientID uuid.UUID) (IntegrationResponse, error) {
	c, err := s.Repo.Get(ctx, clientID)
	if err != nil {
		return IntegrationResponse{}, err
	}
	keys, err := s.Repo.ListKeys(ctx, clientID)
	if err != nil {
		return IntegrationResponse{}, err
	}
	st, err := s.Repo.IntegrationStats(ctx, clientID)
	if err != nil {
		return IntegrationResponse{}, err
	}
	out := IntegrationResponse{Adapter: c.Adapter, Adapters: s.Adapters.Names(), WebhookURL: c.WebhookURL, AllowedOrigins: c.AllowedOrigins,
		RateLimitPerMin: c.RateLimit, MonthlyQuota: c.MonthlyQuota, SessionsThisMonth: st.SessionsThisMonth, LastSubmissionAt: st.LastSubmissionAt,
		LastSuccessAt: st.LastSuccessAt, Failed7d: st.Failed7d, Keys: make([]KeyResponse, len(keys))}
	if c.LastTest != nil {
		out.LastTest = &LastTestResponse{At: c.LastTest.At, OK: c.LastTest.OK, LatencyMs: c.LastTest.LatencyMs, Detail: c.LastTest.Detail}
	}
	for i, k := range keys {
		out.Keys[i] = KeyResponse{Prefix: k.Prefix, Label: k.Label, CreatedAt: k.CreatedAt, LastUsedAt: k.LastUsedAt, RevokedAt: k.RevokedAt}
	}
	return out, nil
}

func (s *service) SetWebhook(ctx context.Context, by auditlog.Actor, req WebhookRequest) (WebhookResponse, error) {
	u := strings.TrimSpace(req.URL)
	scheme := ""
	if u != "" {
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Hostname() == "" || p.User != nil || len(u) > 500 {
			return WebhookResponse{}, ErrWebhookURLInvalid
		}
		scheme = p.Scheme
	}
	if err := s.Repo.SetWebhook(ctx, by.ClientID, u); err != nil {
		return WebhookResponse{}, err
	}
	e := by.Entry("admin.webhook_set")
	e.Entity, e.EntityID, e.After = "client", by.ClientID.String(), map[string]any{"configured": u != "", "scheme": scheme}
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return WebhookResponse{}, err
	}
	return WebhookResponse{OK: true, WebhookURL: u}, nil
}

// WebhookSecret: melihat rahasia = tindakan sensitif, dicatat di audit.
func (s *service) WebhookSecret(ctx context.Context, by auditlog.Actor) (WebhookSecretResponse, error) {
	e := by.Entry("admin.webhook_secret_viewed")
	e.Entity, e.EntityID = "client", by.ClientID.String()
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return WebhookSecretResponse{}, err
	}
	return WebhookSecretResponse{Secret: s.Keys.WebhookSecret(by.ClientID)}, nil
}

func (s *service) CreateKey(ctx context.Context, by auditlog.Actor, req KeyRequest) (KeyCreatedResponse, error) {
	raw, prefix, hash, err := s.Keys.Generate()
	if err != nil {
		return KeyCreatedResponse{}, err
	}
	label := strings.TrimSpace(req.Label)
	if err := s.Repo.CreateKey(ctx, by.ClientID, prefix, hash, label); err != nil {
		return KeyCreatedResponse{}, err
	}
	e := by.Entry("admin.key_created")
	e.Entity, e.EntityID, e.After = "api_key", prefix, map[string]any{"prefix": prefix}
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return KeyCreatedResponse{}, err
	}
	return KeyCreatedResponse{Key: raw, Prefix: prefix, Label: label}, nil
}

func (s *service) RevokeKey(ctx context.Context, by auditlog.Actor, prefix string) error {
	ok, err := s.Repo.RevokeKey(ctx, by.ClientID, prefix)
	if err != nil {
		return err
	}
	if !ok {
		return ErrKeyNotFound
	}
	e := by.Entry("admin.key_revoked")
	e.Entity, e.EntityID = "api_key", prefix
	return s.Audit.Record(ctx, nil, e)
}

func (s *service) SetAdapter(ctx context.Context, by auditlog.Actor, req AdapterRequest) error {
	if _, ok := s.Adapters.Get(req.Adapter); !ok {
		return ErrAdapterUnknown
	}
	c, err := s.Repo.Get(ctx, by.ClientID)
	if err != nil {
		return err
	}
	if err := s.Repo.SetAdapter(ctx, by.ClientID, req.Adapter); err != nil {
		return err
	}
	e := by.Entry("admin.adapter_set")
	e.Entity, e.EntityID = "client", by.ClientID.String()
	e.Before, e.After = map[string]any{"adapter": c.Adapter}, map[string]any{"adapter": req.Adapter}
	return s.Audit.Record(ctx, nil, e)
}

func (s *service) SetOrigins(ctx context.Context, by auditlog.Actor, req OriginsRequest) (OriginsResponse, error) {
	clean := make([]string, 0, len(req.Origins))
	for _, o := range req.Origins {
		o = strings.TrimSpace(o)
		if err := config.ValidateOrigin(o); err != nil {
			return OriginsResponse{}, ErrOriginInvalid
		}
		dup := false
		for _, x := range clean {
			if x == o {
				dup = true
			}
		}
		if !dup {
			clean = append(clean, o)
		}
	}
	if err := s.Repo.SetOrigins(ctx, by.ClientID, clean); err != nil {
		return OriginsResponse{}, err
	}
	if s.OnOriginsChanged != nil {
		s.OnOriginsChanged() // CORS langsung memakai daftar baru
	}
	e := by.Entry("admin.origins_set")
	e.Entity, e.EntityID, e.After = "client", by.ClientID.String(), map[string]any{"count": len(clean)}
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return OriginsResponse{}, err
	}
	return OriginsResponse{OK: true, AllowedOrigins: clean}, nil
}

// TestIntegration menguji sambungan SIMRS lewat adapter aktif (membaca antrean; tidak menulis apa pun). Hasilnya disimpan.
func (s *service) TestIntegration(ctx context.Context, by auditlog.Actor, doctorSimrsID string) (TestResponse, error) {
	c, err := s.Repo.Get(ctx, by.ClientID)
	if err != nil {
		return TestResponse{}, err
	}
	a, ok := s.Adapters.Get(c.Adapter)
	if !ok {
		return TestResponse{}, ErrAdapterUnknown
	}
	ql, ok := a.(simrs.QueueLister)
	if !ok {
		if err := s.Repo.SaveTest(ctx, by.ClientID, true, nil, "no_test_available"); err != nil {
			return TestResponse{}, err
		}
		return TestResponse{OK: true, Adapter: a.Name(), Detail: "no_test_available"}, nil
	}
	t := s.now()
	_, err = ql.ListQueue(simrs.WithClient(ctx, by.ClientID), doctorSimrsID)
	ms := int(s.now().Sub(t).Milliseconds())
	res := TestResponse{OK: err == nil, Adapter: a.Name(), LatencyMs: &ms, Detail: "ok"}
	if err != nil {
		res.Detail = errKind(err) // hanya jenis galat, tanpa pesan (bisa memuat data)
	}
	if err := s.Repo.SaveTest(ctx, by.ClientID, res.OK, &ms, res.Detail); err != nil {
		return TestResponse{}, err
	}
	return res, nil
}

func errKind(err error) string {
	var ae *apperror.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return fmt.Sprintf("%T", err)
}

func (s *service) Settings(ctx context.Context, clientID uuid.UUID) (SettingsResponse, error) {
	c, err := s.Repo.Get(ctx, clientID)
	if err != nil {
		return SettingsResponse{}, err
	}
	tr, err := s.Repo.TranscriptStats(ctx, clientID)
	if err != nil {
		return SettingsResponse{}, err
	}
	roles, err := s.Repo.RoleCatalog(ctx)
	if err != nil {
		return SettingsResponse{}, err
	}
	out := SettingsResponse{
		Privacy:     PrivacySettings{RetentionDays: s.Defaults.RetentionDays, RetentionCustom: c.RetentionDays, RetentionDefault: s.Defaults.RetentionDays, ConsentText: c.ConsentText, KeepAudio: s.Defaults.KeepAudio},
		Security:    SecuritySettings{SessionMinutes: s.Defaults.SessionMinutes, SessionCustom: c.SessionMinutes, SessionDefault: s.Defaults.SessionMinutes},
		Limits:      LimitSettings{RateLimitPerMin: c.RateLimit, MonthlyQuota: c.MonthlyQuota},
		Transcripts: TranscriptSettings{Stored: tr.Stored, DueForPurge: tr.DueForPurge},
		Roles:       roles,
	}
	if c.RetentionDays != nil {
		out.Privacy.RetentionDays = *c.RetentionDays
	}
	if c.SessionMinutes != nil {
		out.Security.SessionMinutes = *c.SessionMinutes
	}
	if out.Roles == nil {
		out.Roles = []Role{}
	}
	return out, nil
}

func (s *service) SetPrivacy(ctx context.Context, by auditlog.Actor, req PrivacyRequest) (PrivacyResponse, error) {
	c, err := s.Repo.Get(ctx, by.ClientID)
	if err != nil {
		return PrivacyResponse{}, err
	}
	days, consent := c.RetentionDays, c.ConsentText
	retentionSent := req.RetentionDays != nil || req.ResetRetention
	if req.ResetRetention {
		days = nil
	} else if req.RetentionDays != nil {
		days = req.RetentionDays
	}
	if req.ConsentText != nil {
		consent = strings.TrimSpace(*req.ConsentText)
	}
	if err := s.Repo.SetPrivacy(ctx, by.ClientID, days, consent); err != nil {
		return PrivacyResponse{}, err
	}
	var applied *int64
	if retentionSent {
		eff := s.Defaults.RetentionDays
		if days != nil {
			eff = *days
		}
		// Berlaku juga untuk transkrip yang sudah tersimpan: memperpendek masa simpan tidak boleh menunggu data baru.
		n, err := s.Transcripts.ApplyRetention(ctx, by.ClientID, eff)
		if err != nil {
			return PrivacyResponse{}, err
		}
		applied = &n
	}
	e := by.Entry("admin.privacy_set")
	e.Entity, e.EntityID = "client", by.ClientID.String()
	e.Before = map[string]any{"retention_days": c.RetentionDays, "consent_custom": c.ConsentText != ""}
	e.After = map[string]any{"retention_days": days, "consent_custom": consent != "", "transcripts_recalculated": applied}
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return PrivacyResponse{}, err
	}
	return PrivacyResponse{OK: true, TranscriptsRecalculated: applied}, nil
}

func (s *service) SetSecurity(ctx context.Context, by auditlog.Actor, req SecurityRequest) error {
	c, err := s.Repo.Get(ctx, by.ClientID)
	if err != nil {
		return err
	}
	if err := s.Repo.SetSecurity(ctx, by.ClientID, req.SessionMinutes); err != nil {
		return err
	}
	e := by.Entry("admin.security_set")
	e.Entity, e.EntityID = "client", by.ClientID.String()
	e.Before, e.After = map[string]any{"session_minutes": c.SessionMinutes}, map[string]any{"session_minutes": req.SessionMinutes}
	return s.Audit.Record(ctx, nil, e)
}

func (s *service) Purge(ctx context.Context, by auditlog.Actor) (PurgeResponse, error) {
	n, err := s.Transcripts.Purge(ctx, by.ClientID)
	if err != nil {
		return PurgeResponse{}, err
	}
	e := by.Entry("admin.purge_run")
	e.After = map[string]any{"transcripts_purged": n}
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return PurgeResponse{}, err
	}
	return PurgeResponse{TranscriptsPurged: n}, nil
}

func (s *service) ListHospitals(ctx context.Context) ([]HospitalResponse, error) {
	list, err := s.Repo.ListHospitals(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]HospitalResponse, len(list))
	for i, h := range list {
		out[i] = toHospitalResponse(h)
	}
	return out, nil
}

func (s *service) GetHospital(ctx context.Context, id uuid.UUID) (HospitalResponse, error) {
	h, err := s.Repo.GetHospital(ctx, id)
	if err != nil {
		return HospitalResponse{}, err
	}
	return toHospitalResponse(h), nil
}

func (s *service) CreateHospital(ctx context.Context, by auditlog.Actor, req HospitalRequest) (HospitalCreatedResponse, error) {
	name := strings.ToLower(strings.TrimSpace(req.Name))
	if !hospitalNameRe.MatchString(name) {
		return HospitalCreatedResponse{}, ErrHospitalNameFormat
	}
	rate := req.RateLimitPerMin
	if rate == 0 {
		rate = 60
	}
	var admin CreatedUser
	id, err := s.Repo.CreateHospital(ctx, name, rate, req.MonthlyQuota, func(tx pgx.Tx, id uuid.UUID) error {
		var err error
		admin, err = s.Admins.CreateAdmin(ctx, tx, by, id, req.Admin)
		return err
	})
	if err != nil {
		return HospitalCreatedResponse{}, err
	}
	e := by.Entry("platform.hospital_created")
	e.ClientID, e.Entity, e.EntityID, e.After = id, "client", id.String(), map[string]any{"name": name}
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return HospitalCreatedResponse{}, err
	}
	return HospitalCreatedResponse{ID: id, Name: name, Admin: admin}, nil
}

func (s *service) UpdateHospital(ctx context.Context, by auditlog.Actor, id uuid.UUID, req HospitalPatch) error {
	cur, err := s.Repo.GetHospital(ctx, id)
	if err != nil {
		return err
	}
	active, rate, quota := cur.Active, cur.RateLimit, cur.MonthlyQuota
	if req.Active != nil {
		active = *req.Active
	}
	if req.RateLimitPerMin != nil {
		rate = *req.RateLimitPerMin
	}
	if req.ResetQuota {
		quota = nil
	} else if req.MonthlyQuota != nil {
		quota = req.MonthlyQuota
	}
	if err := s.Repo.UpdateHospital(ctx, id, active, rate, quota); err != nil {
		return err
	}
	before, after := map[string]any{}, map[string]any{}
	if active != cur.Active {
		before["active"], after["active"] = cur.Active, active
	}
	if rate != cur.RateLimit {
		before["rate_limit_per_min"], after["rate_limit_per_min"] = cur.RateLimit, rate
	}
	if !eqInt(quota, cur.MonthlyQuota) {
		before["monthly_quota"], after["monthly_quota"] = cur.MonthlyQuota, quota
	}
	e := by.Entry("platform.hospital_updated")
	e.ClientID, e.Entity, e.EntityID, e.Before, e.After = id, "client", id.String(), before, after
	return s.Audit.Record(ctx, nil, e)
}

func eqInt(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// System: status teknis server (bukan urusan admin RS): ai-backend dan nilai bawaan.
func (s *service) System(ctx context.Context) (SystemResponse, error) {
	out := SystemResponse{AIBackendURL: s.Defaults.AIBackendURL, KeepAudio: s.Defaults.KeepAudio, MaxAudioMB: s.Defaults.MaxAudioMB,
		LoginRatePerMin: s.Defaults.LoginRatePerMin, DefaultRetentionDays: s.Defaults.RetentionDays, DefaultSessionMinutes: s.Defaults.SessionMinutes}
	if s.Probes != nil {
		out.AI = s.Probes.Health(ctx)
	}
	return out, nil
}

func (s *service) GetClient(ctx context.Context, id uuid.UUID) (Client, error) {
	return s.Repo.Get(ctx, id)
}
func (s *service) FindByAPIKeyHash(ctx context.Context, hash string) (Client, uuid.UUID, error) {
	return s.Repo.FindByAPIKeyHash(ctx, hash)
}
func (s *service) TouchAPIKey(ctx context.Context, keyID uuid.UUID) error {
	return s.Repo.TouchAPIKey(ctx, keyID)
}
func (s *service) KnownOrigins(ctx context.Context) ([]string, error) {
	return s.Repo.KnownOrigins(ctx)
}
