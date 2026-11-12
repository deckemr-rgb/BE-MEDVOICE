package tenant

import (
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/aiclient"
)

// ---- integrasi SIMRS ----

type KeyResponse struct {
	Prefix     string     `json:"prefix"`
	Label      string     `json:"label"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

type TestResponse struct {
	OK        bool   `json:"ok"`
	Adapter   string `json:"adapter"`
	LatencyMs *int   `json:"latency_ms"`
	Detail    string `json:"detail"`
}

type LastTestResponse struct {
	At        time.Time `json:"at"`
	OK        bool      `json:"ok"`
	LatencyMs *int      `json:"latency_ms"`
	Detail    string    `json:"detail"`
}

type IntegrationResponse struct {
	Adapter           string            `json:"adapter"`
	Adapters          []string          `json:"adapters"`
	WebhookURL        string            `json:"webhook_url,omitempty"`
	AllowedOrigins    []string          `json:"allowed_origins"`
	RateLimitPerMin   int               `json:"rate_limit_per_min"`
	MonthlyQuota      *int              `json:"monthly_quota"`
	SessionsThisMonth int               `json:"sessions_this_month"`
	LastSubmissionAt  *time.Time        `json:"last_submission_at,omitempty"`
	LastSuccessAt     *time.Time        `json:"last_success_at,omitempty"`
	Failed7d          int               `json:"failed_7d"`
	LastTest          *LastTestResponse `json:"last_test,omitempty"`
	Keys              []KeyResponse     `json:"keys"`
}

type WebhookRequest struct {
	// URL kosong/null = webhook dimatikan.
	URL string `json:"url" binding:"max=500"`
}

type WebhookResponse struct {
	OK         bool   `json:"ok"`
	WebhookURL string `json:"webhook_url,omitempty"`
}

type WebhookSecretResponse struct {
	Secret string `json:"secret"`
}

type KeyRequest struct {
	Label string `json:"label" binding:"required,min=1,max=80" example:"SIMRS produksi"`
}

// KeyCreatedResponse memuat kunci utuh: hanya muncul SEKALI ini.
type KeyCreatedResponse struct {
	Key    string `json:"key"`
	Prefix string `json:"prefix"`
	Label  string `json:"label"`
}

type AdapterRequest struct {
	Adapter string `json:"adapter" binding:"required,max=40" example:"internal"`
}

type OriginsRequest struct {
	Origins []string `json:"origins" binding:"max=10,dive,max=200"`
}

type OriginsResponse struct {
	OK             bool     `json:"ok"`
	AllowedOrigins []string `json:"allowed_origins"`
}

// ---- pengaturan RS ----

type PrivacySettings struct {
	RetentionDays    int    `json:"retention_days"`
	RetentionCustom  *int   `json:"retention_custom"`
	RetentionDefault int    `json:"retention_default"`
	ConsentText      string `json:"consent_text,omitempty"`
	KeepAudio        bool   `json:"keep_audio"`
}

type SecuritySettings struct {
	SessionMinutes int  `json:"session_minutes"`
	SessionCustom  *int `json:"session_custom"`
	SessionDefault int  `json:"session_default"`
}

type LimitSettings struct {
	RateLimitPerMin int  `json:"rate_limit_per_min"`
	MonthlyQuota    *int `json:"monthly_quota"`
}

type TranscriptSettings struct {
	Stored      int `json:"stored"`
	DueForPurge int `json:"due_for_purge"`
}

type SettingsResponse struct {
	Privacy     PrivacySettings    `json:"privacy"`
	Security    SecuritySettings   `json:"security"`
	Limits      LimitSettings      `json:"limits"`
	Transcripts TranscriptSettings `json:"transcripts"`
	Roles       []Role             `json:"roles"`
}

// PrivacyRequest: pointer nil = tidak dikirim. retention_days null = kembali ke bawaan server (kirim field dengan nilai null
// tidak dapat dibedakan dari tidak dikirim di JSON Go; gunakan reset_retention=true untuk kembali ke bawaan).
type PrivacyRequest struct {
	RetentionDays  *int    `json:"retention_days" binding:"omitempty,min=1,max=365"`
	ResetRetention bool    `json:"reset_retention"`
	ConsentText    *string `json:"consent_text" binding:"omitempty,max=2000"`
}

type PrivacyResponse struct {
	OK bool `json:"ok"`
	// TranscriptsRecalculated: jumlah transkrip yang masa simpannya dihitung ulang (nil bila retensi tidak diubah).
	TranscriptsRecalculated *int64 `json:"transcripts_recalculated"`
}

// SecurityRequest: session_minutes null/tidak dikirim = bawaan server; berlaku pada login berikutnya.
type SecurityRequest struct {
	SessionMinutes *int `json:"session_minutes" binding:"omitempty,min=15,max=1440"`
}

type PurgeResponse struct {
	TranscriptsPurged int `json:"transcripts_purged"`
}

// ---- platform ----

type HospitalResponse struct {
	ID                uuid.UUID `json:"id"`
	Name              string    `json:"name"`
	Active            bool      `json:"active"`
	Adapter           string    `json:"adapter"`
	RateLimitPerMin   int       `json:"rate_limit_per_min"`
	MonthlyQuota      *int      `json:"monthly_quota"`
	CreatedAt         time.Time `json:"created_at"`
	ActiveUsers       int       `json:"active_users"`
	ActiveAdmins      int       `json:"active_admins"`
	SessionsThisMonth int       `json:"sessions_this_month"`
}

type HospitalListResponse struct {
	Items []HospitalResponse `json:"items"`
}

// AdminRequest adalah admin pertama RS: setiap RS lahir dengan satu admin supaya tak ada RS tanpa pengelola.
type AdminRequest struct {
	DisplayName string `json:"display_name" binding:"required,min=1,max=200"`
	Email       string `json:"email" binding:"max=120"`
	NIP         string `json:"nip" binding:"max=40"`
	Password    string `json:"password" binding:"max=200"`
}

type CreatedUser struct {
	ID                uuid.UUID `json:"id"`
	Username          string    `json:"username"`
	TemporaryPassword string    `json:"temporary_password,omitempty"`
}

type HospitalRequest struct {
	Name            string       `json:"name" binding:"required,max=60" example:"rs-harapan"`
	RateLimitPerMin int          `json:"rate_limit_per_min" binding:"omitempty,min=1,max=10000"`
	MonthlyQuota    *int         `json:"monthly_quota" binding:"omitempty,min=1"`
	Admin           AdminRequest `json:"admin" binding:"required"`
}

type HospitalCreatedResponse struct {
	ID    uuid.UUID   `json:"id"`
	Name  string      `json:"name"`
	Admin CreatedUser `json:"admin"`
}

// HospitalPatch: pointer nil = tidak dikirim; reset_quota=true menghapus kuota.
type HospitalPatch struct {
	Active          *bool `json:"active"`
	RateLimitPerMin *int  `json:"rate_limit_per_min" binding:"omitempty,min=1,max=10000"`
	MonthlyQuota    *int  `json:"monthly_quota" binding:"omitempty,min=1"`
	ResetQuota      bool  `json:"reset_quota"`
}

// SystemResponse: status ai-backend (STT, LLM, tabel terminologi) dan nilai bawaan server ini.
type SystemResponse struct {
	AI                    aiclient.Status `json:"ai"`
	AIBackendURL          string          `json:"ai_backend_url"`
	KeepAudio             bool            `json:"keep_audio"`
	MaxAudioMB            int64           `json:"max_audio_mb"`
	LoginRatePerMin       int             `json:"login_rate_per_min"`
	DefaultRetentionDays  int             `json:"default_retention_days"`
	DefaultSessionMinutes int             `json:"default_session_minutes"`
}

func toHospitalResponse(h Hospital) HospitalResponse {
	return HospitalResponse{ID: h.ID, Name: h.Name, Active: h.Active, Adapter: h.Adapter, RateLimitPerMin: h.RateLimit, MonthlyQuota: h.MonthlyQuota,
		CreatedAt: h.CreatedAt, ActiveUsers: h.ActiveUsers, ActiveAdmins: h.ActiveAdmins, SessionsThisMonth: h.SessionsThisMonth}
}
