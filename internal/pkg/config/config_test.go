package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setValid(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://u:p@localhost:25432/db")
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("API_KEY_PEPPER", "pepper-0123456789abcdef")
	t.Setenv("AI_SERVICE_KEY", "ai-key-0123456789abcdef")
	t.Setenv("AI_BACKEND_URL", "http://localhost:8000/")
}

func TestLoadDefaults(t *testing.T) {
	setValid(t)
	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, ":8080", cfg.HTTPAddr)
	assert.Equal(t, "http://localhost:8000", cfg.AI.BaseURL, "garis miring akhir dibuang")
	assert.Equal(t, 30, cfg.Retention.TranscriptDays)
	assert.Equal(t, int64(200<<20), cfg.Audio.MaxSizeBytes)
	assert.Equal(t, "Asia/Jakarta", cfg.Location.String())
}

func TestRejectsPlaceholders(t *testing.T) {
	setValid(t)
	t.Setenv("JWT_SECRET", "CHANGE_ME_jwt_secret_minimal_32_karakter")
	_, err := Load()
	assert.ErrorContains(t, err, "JWT_SECRET")

	setValid(t)
	t.Setenv("AI_SERVICE_KEY", "pendek")
	_, err = Load()
	assert.ErrorContains(t, err, "AI_SERVICE_KEY")
}

func TestRejectsBadOrigin(t *testing.T) {
	setValid(t)
	t.Setenv("CORS_ALLOWED_ORIGINS", "http://localhost:5173/path")
	_, err := Load()
	assert.ErrorContains(t, err, "CORS_ALLOWED_ORIGINS")
}

func TestValidateOrigin(t *testing.T) {
	assert.NoError(t, ValidateOrigin("https://simrs.rs-contoh.id"))
	assert.NoError(t, ValidateOrigin("http://localhost:5173"))
	for _, bad := range []string{"localhost:5173", "https://a.id/", "https://u:p@a.id", "ftp://a.id", "https://a.id?x=1"} {
		assert.Error(t, ValidateOrigin(bad), bad)
	}
}
