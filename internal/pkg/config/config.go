// Package config memuat konfigurasi aplikasi dari environment variable.
// Satu-satunya tempat os.Getenv dipanggil; menambah variabel berarti memperbarui .env.example.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	AppEnv          string
	HTTPAddr        string
	DocsEnabled     bool
	ShutdownTimeout time.Duration
	DatabaseURL     string
	Auth            Auth
	CORS            CORS
	// TrustedProxies: IP/CIDR reverse proxy yang dipercaya untuk X-Forwarded-For. Kosong = IP klien = alamat koneksi.
	TrustedProxies []string
	// Location: zona waktu rumah sakit (TIMEZONE, bawaan Asia/Jakarta); menentukan "hari ini" pada antrean dan statistik.
	Location  *time.Location
	Audio     Audio
	AI        AI
	SatuSehat SatuSehat
	Retention Retention
	Worker    Worker
	// UIDir: hasil build frontend untuk dilayani di /ui (kosong = tidak melayani UI).
	UIDir  string
	Sentry Sentry
}

// Sentry adalah pengaturan pelacakan error. DSN kosong = nonaktif (tidak ada apa pun yang dikirim keluar server).
type Sentry struct {
	DSN         string
	Environment string
	// Release mengidentifikasi versi yang berjalan (mis. git SHA); kosong = tidak dikirim.
	Release string
}

type Auth struct {
	JWTSecret      string
	JWTIssuer      string
	AccessTokenTTL time.Duration // masa token login; dapat ditimpa per RS (session_minutes)
	WidgetTokenTTL time.Duration // token widget yang hanya berlaku untuk satu sesi
	// SessionMaxAge: umur maksimal satu sesi login sejak kata sandi dimasukkan. Token boleh diperpanjang
	// (POST /auth/refresh) selama pengguna aktif, tetapi tidak melewati batas ini; setelah itu wajib login lagi.
	SessionMaxAge time.Duration
	// APIKeyPepper: rahasia HMAC untuk hash kunci API dan turunan rahasia webhook per RS.
	APIKeyPepper    string
	LoginRatePerMin int
	// UserRatePerMin: batas request per menit per pengguna login (UI). Batas per RS di database berlaku untuk kunci API.
	UserRatePerMin int
	// LoginMaxFailures: gagal login berturut-turut per akun sebelum dikunci selama LoginLockDuration. 0 = tanpa kunci.
	LoginMaxFailures  int
	LoginLockDuration time.Duration
}

type CORS struct {
	// AllowedOrigins: origin tambahan yang berlaku untuk semua RS (mis. dev server frontend). Origin per RS ada di tabel client.
	AllowedOrigins []string
}

type Audio struct {
	Dir          string
	MaxSizeBytes int64
	// KeepAudio HANYA dev/data simulasi: audio dipindah ke <Dir>/_kept, bukan dihapus setelah STT.
	KeepAudio bool
}

// AI adalah sambungan ke ai-backend (Python): STT, LLM, validator, pemetaan kode, terminologi. Semua kecerdasan ada di sana;
// server ini hanya mengirim audio/segmen dan menyimpan hasilnya.
type AI struct {
	BaseURL string // mis. http://localhost:8000
	// ServiceKey dikirim sebagai header X-AI-Service-Key; harus sama dengan AI_SERVICE_KEY di ai-backend.
	ServiceKey string
	Timeout    time.Duration // batas satu panggilan analisis/transkripsi (model besar bisa lama)
}

type Retention struct {
	TranscriptDays int
}

type SatuSehat struct {
	BaseURL, AuthURL, ClientID, ClientSecret, RefsPath string
}

func (s SatuSehat) Enabled() bool { return s.RefsPath != "" }

func (s SatuSehat) valid() bool {
	if s == (SatuSehat{}) {
		return true
	}
	if !s.Enabled() || s.ClientID == "" || s.ClientSecret == "" {
		return false
	}
	for _, raw := range []string{s.BaseURL, s.AuthURL} {
		endpoint, err := url.Parse(raw)
		if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
			return false
		}
		if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" &&
			(endpoint.Hostname() == "localhost" || net.ParseIP(endpoint.Hostname()).IsLoopback())) {
			return false
		}
	}
	return true
}

type Worker struct {
	Concurrency  int
	PollInterval time.Duration
}

func Load() (Config, error) {
	cfg := Config{
		AppEnv:          getenv("APP_ENV", "development"),
		HTTPAddr:        getenv("HTTP_ADDR", ":8080"),
		DocsEnabled:     getbool("DOCS_ENABLED", true),
		ShutdownTimeout: getduration("SHUTDOWN_TIMEOUT", 15*time.Second),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		Auth: Auth{
			JWTSecret:       os.Getenv("JWT_SECRET"),
			JWTIssuer:       getenv("JWT_ISSUER", "medvoice-server"),
			AccessTokenTTL:  getduration("ACCESS_TOKEN_TTL", 8*time.Hour),
			WidgetTokenTTL:  getduration("WIDGET_TOKEN_TTL", time.Hour),
			SessionMaxAge:   getduration("SESSION_MAX_AGE", 24*time.Hour),
			APIKeyPepper:    os.Getenv("API_KEY_PEPPER"),
			LoginRatePerMin: getint("LOGIN_RATE_PER_MIN", 10),
			UserRatePerMin:  getint("USER_RATE_PER_MIN", 300),

			LoginMaxFailures:  getint("LOGIN_MAX_FAILURES", 5),
			LoginLockDuration: getduration("LOGIN_LOCK_DURATION", 15*time.Minute),
		},
		CORS:           CORS{AllowedOrigins: getlist("CORS_ALLOWED_ORIGINS")},
		TrustedProxies: getlist("TRUSTED_PROXIES"),
		Audio: Audio{
			Dir:          getenv("AUDIO_DIR", "./.local/audio"),
			MaxSizeBytes: getint64("MAX_AUDIO_MB", 200) << 20,
			KeepAudio:    getbool("KEEP_AUDIO", false),
		},
		AI: AI{
			BaseURL:    strings.TrimRight(getenv("AI_BACKEND_URL", "http://localhost:8000"), "/"),
			ServiceKey: os.Getenv("AI_SERVICE_KEY"),
			Timeout:    getduration("AI_TIMEOUT", 20*time.Minute),
		},
		Retention: Retention{TranscriptDays: getint("TRANSCRIPT_RETENTION_DAYS", 30)},
		Worker: Worker{
			Concurrency:  getint("WORKER_CONCURRENCY", 2),
			PollInterval: getduration("WORKER_POLL_INTERVAL", 2*time.Second),
		},
		UIDir: os.Getenv("UI_DIR"),
	}
	cfg.Sentry = Sentry{
		DSN:         strings.TrimSpace(os.Getenv("SENTRY_DSN")),
		Environment: getenv("SENTRY_ENVIRONMENT", cfg.AppEnv),
		Release:     getenv("SENTRY_RELEASE", ""),
	}

	loc, err := time.LoadLocation(getenv("TIMEZONE", "Asia/Jakarta"))
	if err != nil {
		return Config{}, fmt.Errorf("config: TIMEZONE tidak valid: %w", err)
	}
	cfg.Location = loc

	var missing []string
	if cfg.DatabaseURL == "" {
		missing = append(missing, "DATABASE_URL")
	}
	if len(cfg.Auth.JWTSecret) < 32 || strings.HasPrefix(cfg.Auth.JWTSecret, "CHANGE_ME") {
		missing = append(missing, "JWT_SECRET (minimal 32 karakter, bukan CHANGE_ME)")
	}
	if len(cfg.Auth.APIKeyPepper) < 16 || strings.HasPrefix(cfg.Auth.APIKeyPepper, "CHANGE_ME") {
		missing = append(missing, "API_KEY_PEPPER (minimal 16 karakter, bukan CHANGE_ME)")
	}
	if len(cfg.AI.ServiceKey) < 16 || strings.HasPrefix(cfg.AI.ServiceKey, "CHANGE_ME") {
		missing = append(missing, "AI_SERVICE_KEY (minimal 16 karakter, sama dengan ai-backend)")
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("config: env wajib belum diisi: %v", missing)
	}
	cfg.SatuSehat = SatuSehat{
		BaseURL:      strings.TrimSpace(os.Getenv("SATUSEHAT_BASE_URL")),
		AuthURL:      strings.TrimSpace(os.Getenv("SATUSEHAT_AUTH_URL")),
		ClientID:     strings.TrimSpace(os.Getenv("SATUSEHAT_CLIENT_ID")),
		ClientSecret: os.Getenv("SATUSEHAT_CLIENT_SECRET"),
		RefsPath:     strings.TrimSpace(os.Getenv("SATUSEHAT_REFS_FILE")),
	}
	if !cfg.SatuSehat.valid() {
		return Config{}, fmt.Errorf("config: SATUSEHAT memerlukan semua pengaturan dan URL HTTPS atau loopback lokal")
	}
	if u, err := url.Parse(cfg.AI.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Config{}, fmt.Errorf("config: AI_BACKEND_URL harus berupa URL http(s)")
	}
	for _, o := range cfg.CORS.AllowedOrigins {
		if err := ValidateOrigin(o); err != nil {
			return Config{}, fmt.Errorf("config: CORS_ALLOWED_ORIGINS: %w", err)
		}
	}
	if cfg.Auth.LoginMaxFailures < 0 || (cfg.Auth.LoginMaxFailures > 0 && cfg.Auth.LoginLockDuration <= 0) {
		return Config{}, fmt.Errorf("config: LOGIN_MAX_FAILURES tidak boleh negatif dan LOGIN_LOCK_DURATION harus positif")
	}
	if cfg.Auth.UserRatePerMin < 1 {
		return Config{}, fmt.Errorf("config: USER_RATE_PER_MIN minimal 1")
	}
	if cfg.Worker.Concurrency < 1 {
		return Config{}, fmt.Errorf("config: WORKER_CONCURRENCY minimal 1")
	}
	if cfg.Retention.TranscriptDays < 1 || cfg.Retention.TranscriptDays > 365 {
		return Config{}, fmt.Errorf("config: TRANSCRIPT_RETENTION_DAYS harus 1..365")
	}
	return cfg, nil
}

func (c Config) IsProduction() bool { return c.AppEnv == "production" }

// ValidateOrigin menerima hanya bentuk skema://host[:port] tanpa path, query, atau kredensial.
func ValidateOrigin(o string) error {
	u, err := url.Parse(o)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Path != "" || u.Scheme+"://"+u.Host != o {
		return fmt.Errorf("%q bukan origin valid (contoh: https://simrs.rs-contoh.id)", o)
	}
	return nil
}

func getenv(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func getbool(key string, def bool) bool {
	v, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(key)))
	if err != nil {
		return def
	}
	return v
}

func getint(key string, def int) int {
	v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil {
		return def
	}
	return v
}

func getint64(key string, def int64) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv(key)), 10, 64)
	if err != nil {
		return def
	}
	return v
}

func getduration(key string, def time.Duration) time.Duration {
	v, err := time.ParseDuration(strings.TrimSpace(os.Getenv(key)))
	if err != nil {
		return def
	}
	return v
}

func getlist(key string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(key), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
