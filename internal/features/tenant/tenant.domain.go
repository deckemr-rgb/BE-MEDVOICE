// Package tenant mengelola rumah sakit (client), kunci API, integrasi SIMRS, dan pengaturan per RS.
// Halaman admin RS (/admin/integration, /admin/settings) hanya menyentuh RS si pelaku; halaman platform
// (/platform/hospitals) milik superadmin dan sengaja tidak menyentuh data klinis.
package tenant

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"medvoice-server/internal/pkg/aiclient"
	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/identity"
)

// Client adalah tipe domain RS; kontraknya ada di pkg/identity agar auth dan consult memakainya tanpa mengimpor tenant.
type Client = identity.Client

type APIKey struct {
	Prefix     string
	Label      string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// Hospital adalah RS beserta ringkasan pemakaiannya (halaman platform).
type Hospital struct {
	Client
	ActiveUsers       int
	ActiveAdmins      int
	SessionsThisMonth int
}

// IntegrationStats dibaca dari tabel consult lewat SQL (hanya membaca; penulisan tetap milik fitur consult).
type IntegrationStats struct {
	SessionsThisMonth int
	LastSubmissionAt  *time.Time
	LastSuccessAt     *time.Time
	Failed7d          int
}

type TranscriptStats struct {
	Stored      int
	DueForPurge int
}

type Role struct {
	Code        string `json:"code"`
	Label       string `json:"label"`
	Scope       string `json:"scope"`
	Rank        int    `json:"rank"`
	Description string `json:"description"`
}

type Repository interface {
	Get(ctx context.Context, id uuid.UUID) (Client, error)
	// FindByAPIKeyHash mengembalikan RS aktif pemilik kunci yang belum dicabut, beserta id kuncinya.
	FindByAPIKeyHash(ctx context.Context, hash string) (Client, uuid.UUID, error)
	TouchAPIKey(ctx context.Context, keyID uuid.UUID) error
	KnownOrigins(ctx context.Context) ([]string, error)

	ListKeys(ctx context.Context, clientID uuid.UUID) ([]APIKey, error)
	CreateKey(ctx context.Context, clientID uuid.UUID, prefix, hash, label string) error
	RevokeKey(ctx context.Context, clientID uuid.UUID, prefix string) (bool, error)
	SetWebhook(ctx context.Context, clientID uuid.UUID, url string) error
	SetAdapter(ctx context.Context, clientID uuid.UUID, adapter string) error
	SetOrigins(ctx context.Context, clientID uuid.UUID, origins []string) error
	SaveTest(ctx context.Context, clientID uuid.UUID, ok bool, ms *int, detail string) error
	SetPrivacy(ctx context.Context, clientID uuid.UUID, retentionDays *int, consentText string) error
	SetSecurity(ctx context.Context, clientID uuid.UUID, sessionMinutes *int) error
	IntegrationStats(ctx context.Context, clientID uuid.UUID) (IntegrationStats, error)
	TranscriptStats(ctx context.Context, clientID uuid.UUID) (TranscriptStats, error)
	RoleCatalog(ctx context.Context) ([]Role, error)

	ListHospitals(ctx context.Context) ([]Hospital, error)
	GetHospital(ctx context.Context, id uuid.UUID) (Hospital, error)
	// CreateHospital membuat RS lalu menjalankan then (admin pertama) dalam satu transaksi: berhasil bersama atau batal bersama.
	CreateHospital(ctx context.Context, name string, rateLimit int, quota *int, then func(tx pgx.Tx, id uuid.UUID) error) (uuid.UUID, error)
	UpdateHospital(ctx context.Context, id uuid.UUID, active bool, rateLimit int, quota *int) error
}

// AdminCreator dipenuhi service users: membuat admin pertama RS pada transaksi pembuatan RS.
type AdminCreator interface {
	CreateAdmin(ctx context.Context, db database.DBTX, by auditlog.Actor, clientID uuid.UUID, req AdminRequest) (CreatedUser, error)
}

// Transcripts dipenuhi service consult: kebijakan retensi dijalankan pemilik tabel transkrip.
type Transcripts interface {
	Purge(ctx context.Context, clientID uuid.UUID) (int, error)
	ApplyRetention(ctx context.Context, clientID uuid.UUID, days int) (int64, error)
}

// Probes memeriksa ai-backend (STT, LLM, terminologi) untuk halaman sistem.
type Probes interface {
	Health(ctx context.Context) aiclient.Status
}

type Service interface {
	Integration(ctx context.Context, clientID uuid.UUID) (IntegrationResponse, error)
	SetWebhook(ctx context.Context, by auditlog.Actor, req WebhookRequest) (WebhookResponse, error)
	WebhookSecret(ctx context.Context, by auditlog.Actor) (WebhookSecretResponse, error)
	CreateKey(ctx context.Context, by auditlog.Actor, req KeyRequest) (KeyCreatedResponse, error)
	RevokeKey(ctx context.Context, by auditlog.Actor, prefix string) error
	SetAdapter(ctx context.Context, by auditlog.Actor, req AdapterRequest) error
	SetOrigins(ctx context.Context, by auditlog.Actor, req OriginsRequest) (OriginsResponse, error)
	TestIntegration(ctx context.Context, by auditlog.Actor, doctorSimrsID string) (TestResponse, error)
	Settings(ctx context.Context, clientID uuid.UUID) (SettingsResponse, error)
	SetPrivacy(ctx context.Context, by auditlog.Actor, req PrivacyRequest) (PrivacyResponse, error)
	SetSecurity(ctx context.Context, by auditlog.Actor, req SecurityRequest) error
	Purge(ctx context.Context, by auditlog.Actor) (PurgeResponse, error)

	ListHospitals(ctx context.Context) ([]HospitalResponse, error)
	GetHospital(ctx context.Context, id uuid.UUID) (HospitalResponse, error)
	CreateHospital(ctx context.Context, by auditlog.Actor, req HospitalRequest) (HospitalCreatedResponse, error)
	UpdateHospital(ctx context.Context, by auditlog.Actor, id uuid.UUID, req HospitalPatch) error
	System(ctx context.Context) (SystemResponse, error)

	// Dipakai fitur auth dan middleware CORS (lewat interface di sisi pemakai).
	GetClient(ctx context.Context, id uuid.UUID) (Client, error)
	FindByAPIKeyHash(ctx context.Context, hash string) (Client, uuid.UUID, error)
	TouchAPIKey(ctx context.Context, keyID uuid.UUID) error
	KnownOrigins(ctx context.Context) ([]string, error)
}

var (
	ErrKeyNotFound        = apperror.NotFound("API_KEY_NOT_FOUND", "kunci API tidak ditemukan atau sudah dicabut")
	ErrWebhookURLInvalid  = apperror.Invalid("WEBHOOK_URL_INVALID", "URL webhook harus http(s)://host tanpa kredensial, maksimal 500 karakter")
	ErrAdapterUnknown     = apperror.Invalid("ADAPTER_UNKNOWN", "adapter SIMRS tidak dikenal")
	ErrOriginInvalid      = apperror.Invalid("ORIGIN_INVALID", "origin harus berbentuk skema://host[:port] tanpa path")
	ErrHospitalNotFound   = apperror.NotFound("HOSPITAL_NOT_FOUND", "rumah sakit tidak ditemukan")
	ErrHospitalNameTaken  = apperror.Conflict("HOSPITAL_NAME_TAKEN", "nama rumah sakit sudah dipakai")
	ErrHospitalNameFormat = apperror.Invalid("HOSPITAL_NAME_INVALID", "nama RS: huruf kecil/angka/strip, 3-60 karakter, diawali huruf/angka")
)
