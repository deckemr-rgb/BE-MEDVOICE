package apikey

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateAndHash(t *testing.T) {
	h, err := New("pepper-0123456789abcdef")
	require.NoError(t, err)
	raw, prefix, hash, err := h.Generate()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(raw, Prefix))
	assert.Equal(t, raw[:PrefixLen], prefix)
	assert.Equal(t, hash, h.Hash(raw), "hash deterministik")
	other, _ := New("pepper-berbeda-0123456789")
	assert.NotEqual(t, hash, other.Hash(raw), "pepper berbeda -> hash berbeda")
}

func TestWebhookSignature(t *testing.T) {
	h, _ := New("pepper-0123456789abcdef")
	cid := uuid.New()
	secret := h.WebhookSecret(cid)
	assert.Equal(t, secret, h.WebhookSecret(cid), "deterministik per RS")
	assert.NotEqual(t, secret, h.WebhookSecret(uuid.New()))
	sig := SignWebhook(secret, "1700000000", []byte(`{"event":"x"}`))
	assert.True(t, strings.HasPrefix(sig, "sha256="))
	assert.NotEqual(t, sig, SignWebhook(secret, "1700000001", []byte(`{"event":"x"}`)), "timestamp ikut ditandatangani")
}

func TestPepperTooShort(t *testing.T) {
	_, err := New("pendek")
	assert.Error(t, err)
}
