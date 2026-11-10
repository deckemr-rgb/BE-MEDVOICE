// Package apikey membuat dan meng-hash kunci API serta menurunkan rahasia webhook per RS dari satu pepper.
// Kunci asli tidak pernah disimpan: hanya HMAC-SHA256(pepper, kunci).
package apikey

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

const (
	Prefix    = "mvk_"
	PrefixLen = 8 // karakter awal kunci yang disimpan untuk identifikasi
	MinPepper = 16
)

type Hasher struct {
	pepper []byte
}

func New(pepper string) (*Hasher, error) {
	if len(pepper) < MinPepper {
		return nil, fmt.Errorf("apikey: API_KEY_PEPPER minimal %d karakter", MinPepper)
	}
	return &Hasher{pepper: []byte(pepper)}, nil
}

// Hash menghitung sidik kunci yang disimpan di database.
func (h *Hasher) Hash(raw string) string {
	mac := hmac.New(sha256.New, h.pepper)
	mac.Write([]byte(raw))
	return hex.EncodeToString(mac.Sum(nil))
}

// Generate membuat kunci baru: (kunci asli, prefix, hash). Kunci asli hanya ditampilkan sekali.
func (h *Hasher) Generate() (raw, prefix, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", "", fmt.Errorf("apikey: generate: %w", err)
	}
	raw = Prefix + base64.RawURLEncoding.EncodeToString(b)
	return raw, raw[:PrefixLen], h.Hash(raw), nil
}

// WebhookSecret: rahasia penanda-tangan webhook per RS, diturunkan dari pepper (tidak disimpan di database).
func (h *Hasher) WebhookSecret(clientID uuid.UUID) string {
	mac := hmac.New(sha256.New, h.pepper)
	mac.Write([]byte("webhook:" + clientID.String()))
	return hex.EncodeToString(mac.Sum(nil))
}

// SignWebhook menghasilkan header tanda tangan "sha256=<hex>" atas "<timestamp>.<body>".
func SignWebhook(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

var ErrBadFormat = errors.New("apikey: format kunci tidak dikenal")
