// Package config memuat konfigurasi aplikasi dari environment variable.
// Satu-satunya tempat os.Getenv dipanggil; menambah variabel berarti memperbarui .env.example.
package config

import (
	"fmt"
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
	LLM       LLM
	Embedding Embedding
	Mapping   Mapping
	STT       STT
	Retention Retention
	Worker    Worker
	// VocabDir: folder vocab.txt dan drugs.txt (kosakata medis untuk STT dan validator).
	VocabDir string
	// UIDir: hasil build frontend untuk dilayani di /ui (kosong = tidak melayani UI).
	UIDir string
}

type Auth struct {
	JWTSecret      string
	JWTIssuer      string
	AccessTokenTTL time.Duration // masa token login; dapat ditimpa per RS (session_minutes)
	WidgetTokenTTL time.Duration // token widget yang hanya berlaku untuk satu sesi
	// APIKeyPepper: rahasia HMAC untuk hash kunci API dan turunan rahasia webhook per RS.
	APIKeyPepper    string
	LoginRatePerMin int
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

type LLM struct {
	Backend   string // ollama | openai (vLLM / OpenAI-compatible)
	BaseURL   string
	Model     string
	APIKey    string
	Timeout   time.Duration
	NumCtx    int
	MaxTokens int
	// ExtractChunkSegments: ekstraksi per potongan transkrip (0 = sekali jalan); overlap = segmen tumpang tindih antar potongan.
	ExtractChunkSegments int
	ExtractChunkOverlap  int
}

type Embedding struct {
	Model string
	Dim   int
	CPU   bool
}

type Mapping struct {
	CandidatesK int
	Translate   bool
	Margin      float64
}

type STT struct {
	URL      string
	Timeout  time.Duration
	Language string
}

type Retention struct {
	TranscriptDays        int
	LowQualityRejectRatio float64
}

type Worker struct {
	Concurrency  int
	PollInterval time.Duration
	// GPUTimeshare: gilir VRAM, bongkar LLM saat merekam dan bongkar STT sebelum LLM bekerja.
	GPUTimeshare bool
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
			APIKeyPepper:    os.Getenv("API_KEY_PEPPER"),
			LoginRatePerMin: getint("LOGIN_RATE_PER_MIN", 10),
		},
		CORS:           CORS{AllowedOrigins: getlist("CORS_ALLOWED_ORIGINS")},
		TrustedProxies: getlist("TRUSTED_PROXIES"),
		Audio: Audio{
			Dir:          getenv("AUDIO_DIR", "./.local/audio"),
			MaxSizeBytes: getint64("MAX_AUDIO_MB", 200) << 20,
			KeepAudio:    getbool("KEEP_AUDIO", false),
		},
		LLM: LLM{
			Backend:              getenv("LLM_BACKEND", "ollama"),
			BaseURL:              strings.TrimRight(getenv("LLM_BASE_URL", "http://localhost:11434"), "/"),
			Model:                os.Getenv("LLM_MODEL"),
			APIKey:               os.Getenv("LLM_API_KEY"),
			Timeout:              getduration("LLM_TIMEOUT", 5*time.Minute),
			NumCtx:               getint("LLM_NUM_CTX", 8192),
			MaxTokens:            getint("LLM_MAX_TOKENS", 2048),
			ExtractChunkSegments: getint("EXTRACT_CHUNK_SEGMENTS", 24),
			ExtractChunkOverlap:  getint("EXTRACT_CHUNK_OVERLAP", 4),
		},
		Embedding: Embedding{
			Model: getenv("EMBEDDING_MODEL", "bge-m3"),
			Dim:   getint("EMBEDDING_DIM", 1024),
			CPU:   getbool("EMBEDDING_CPU", true),
		},
		Mapping: Mapping{
			CandidatesK: getint("MAP_CANDIDATES_K", 8),
			Translate:   getbool("MAP_TRANSLATE", true),
			Margin:      getfloat("MAP_MARGIN", 0.05),
		},
		STT: STT{
			URL:      strings.TrimRight(getenv("STT_URL", "http://localhost:9000"), "/"),
			Timeout:  getduration("STT_TIMEOUT", 15*time.Minute),
			Language: getenv("STT_LANGUAGE", "id"),
		},
		Retention: Retention{
			TranscriptDays:        getint("TRANSCRIPT_RETENTION_DAYS", 30),
			LowQualityRejectRatio: getfloat("LOW_QUALITY_REJECT_RATIO", 0.3),
		},
		Worker: Worker{
			Concurrency:  getint("WORKER_CONCURRENCY", 2),
			PollInterval: getduration("WORKER_POLL_INTERVAL", 2*time.Second),
			GPUTimeshare: getbool("GPU_TIMESHARE", false),
		},
		VocabDir: getenv("VOCAB_DIR", "./config"),
		UIDir:    os.Getenv("UI_DIR"),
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
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("config: env wajib belum diisi: %v", missing)
	}
	if cfg.LLM.Backend != "ollama" && cfg.LLM.Backend != "openai" {
		return Config{}, fmt.Errorf("config: LLM_BACKEND harus ollama atau openai")
	}
	for _, o := range cfg.CORS.AllowedOrigins {
		if err := ValidateOrigin(o); err != nil {
			return Config{}, fmt.Errorf("config: CORS_ALLOWED_ORIGINS: %w", err)
		}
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

func getfloat(key string, def float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(key)), 64)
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
