// Package auth: login pengguna (email/NIP/username + kata sandi) dan verifikasi kredensial setiap request
// (kunci API atau token JWT). Tidak menyimpan tabel sendiri: akun milik fitur users, RS milik fitur tenant;
// keduanya dicapai lewat interface kecil dengan tipe dari pkg/identity.
//
// Catatan: skema auth ini sengaja sederhana (satu token akses, masa berlaku per RS). Bila nanti diganti
// (SSO SIMRS, refresh token), hanya paket ini dan pkg/token yang berubah.
package auth

import (
	"context"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/identity"
	"medvoice-server/internal/pkg/middleware"
)

type LoginRequest struct {
	// Username: email atau NIP (nama pengguna lama tetap diterima).
	Username string `json:"username" binding:"required,max=200" example:"budi@rs-contoh.id"`
	Password string `json:"password" binding:"required,max=200"`
	// Client opsional: nama RS untuk mempersempit pencarian; RS biasanya otomatis dari akun.
	Client string `json:"client" binding:"max=60"`
}

type TokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type" example:"Bearer"`
	ExpiresIn   int    `json:"expires_in" example:"28800"`
}

// UserDirectory dipenuhi service users.
type UserDirectory interface {
	FindForLogin(ctx context.Context, ident, clientName string) ([]identity.Account, error)
	GetAccount(ctx context.Context, id uuid.UUID) (identity.Account, error)
	RecordLoginSuccess(ctx context.Context, id uuid.UUID, at time.Time) error
}

// ClientDirectory dipenuhi service tenant.
type ClientDirectory interface {
	GetClient(ctx context.Context, id uuid.UUID) (identity.Client, error)
	FindByAPIKeyHash(ctx context.Context, hash string) (identity.Client, uuid.UUID, error)
	TouchAPIKey(ctx context.Context, keyID uuid.UUID) error
}

type Limiter interface {
	Allow(key string, max int) bool
}

type Service interface {
	Login(ctx context.Context, req LoginRequest, ip string) (TokenResponse, error)
	// Authenticate memenuhi middleware.Authenticator.
	Authenticate(ctx context.Context, cred middleware.Credentials) (middleware.Principal, error)
	// IssueWidgetToken menerbitkan token singkat yang hanya berlaku untuk satu sesi (dipakai fitur consult).
	IssueWidgetToken(userID, clientID, sessionID uuid.UUID) (string, time.Duration, error)
}

var (
	ErrInvalidCredentials = apperror.Unauthorized("AUTH_INVALID_CREDENTIALS", "nama pengguna atau kata sandi salah")
	ErrRateLimited        = apperror.TooManyRequests("RATE_LIMITED", "terlalu banyak percobaan masuk, coba lagi sebentar")
	ErrUnauthenticated    = apperror.Unauthorized("UNAUTHENTICATED", "kredensial tidak valid atau kedaluwarsa")
)
