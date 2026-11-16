// Package auth: login pengguna (email/NIP/username + kata sandi) dan verifikasi kredensial setiap request
// (kunci API atau token JWT). Tidak menyimpan tabel sendiri: akun milik fitur users, RS milik fitur tenant;
// keduanya dicapai lewat interface kecil dengan tipe dari pkg/identity.
//
// Catatan: skema auth ini sengaja sederhana (satu token akses, masa berlaku per RS). Bila nanti diganti
// (SSO SIMRS), hanya paket ini dan pkg/token yang berubah.
//
// Sesi bergulir: selama pengguna aktif, frontend menukar token yang masih berlaku dengan token baru
// (POST /auth/refresh) sehingga ia tidak terlempar keluar di tengah kerja. Pengguna yang diam sampai tokennya habis
// harus login lagi, dan sesi apa pun berakhir setelah SESSION_MAX_AGE sejak kata sandi dimasukkan.
//
// Token bisa mati sebelum kedaluwarsa lewat dua jalan: logout mencabut SATU token (jti dicatat), dan ganti/reset
// kata sandi mematikan SEMUA token login pengguna (versi token akun naik). Akun dikunci sementara setelah gagal
// login berturut-turut (LOGIN_MAX_FAILURES, LOGIN_LOCK_DURATION).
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
	// MustChangePassword true: kata sandi masih sementara. Sebelum diganti (POST /me/password, lalu login ulang),
	// endpoint lain menjawab 403 AUTH_PASSWORD_CHANGE_REQUIRED.
	MustChangePassword bool `json:"must_change_password"`
}

// UserDirectory dipenuhi service users.
type UserDirectory interface {
	FindForLogin(ctx context.Context, ident, clientName string) ([]identity.Account, error)
	// AccountForToken: akun pemilik token + apakah token ber-jti ini sudah dicabut.
	AccountForToken(ctx context.Context, id, jti uuid.UUID) (identity.Account, bool, error)
	// RecordLoginSuccess juga mengosongkan hitungan gagal login.
	RecordLoginSuccess(ctx context.Context, id uuid.UUID, at time.Time) error
	// RecordLoginFailure mengembalikan waktu kunci bila kegagalan ini mengunci akun (nil = belum terkunci).
	RecordLoginFailure(ctx context.Context, id uuid.UUID, max int, lock time.Duration, at time.Time) (*time.Time, error)
	RevokeToken(ctx context.Context, userID, jti uuid.UUID, expiresAt time.Time) error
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
	// Refresh menukar token login yang masih berlaku dengan token baru (masa berlaku penuh lagi) dan mencabut yang lama.
	// Ditolak untuk token widget dan bila sesi sudah melewati SessionMaxAge sejak login.
	Refresh(ctx context.Context, p middleware.Principal) (TokenResponse, error)
	// Logout mencabut token yang dipakai request ini; token lain milik pengguna yang sama tetap berlaku.
	Logout(ctx context.Context, p middleware.Principal) error
	// Authenticate memenuhi middleware.Authenticator.
	Authenticate(ctx context.Context, cred middleware.Credentials) (middleware.Principal, error)
	// IssueWidgetToken menerbitkan token singkat yang hanya berlaku untuk satu sesi (dipakai fitur consult).
	IssueWidgetToken(userID, clientID, sessionID uuid.UUID) (string, time.Duration, error)
}

var (
	ErrInvalidCredentials = apperror.Unauthorized("AUTH_INVALID_CREDENTIALS", "nama pengguna atau kata sandi salah")
	ErrRateLimited        = apperror.TooManyRequests("RATE_LIMITED", "terlalu banyak percobaan masuk, coba lagi sebentar")
	ErrUnauthenticated    = apperror.Unauthorized("UNAUTHENTICATED", "kredensial tidak valid atau kedaluwarsa")
	ErrAccountLocked      = apperror.TooManyRequests("AUTH_ACCOUNT_LOCKED", "akun terkunci sementara karena terlalu banyak percobaan masuk yang gagal; coba lagi nanti atau hubungi admin")
	ErrUserLoginRequired  = apperror.Forbidden("USER_LOGIN_REQUIRED", "endpoint ini membutuhkan login pengguna")
	ErrSessionExpired     = apperror.Unauthorized("AUTH_SESSION_EXPIRED", "sesi login sudah mencapai batas waktu; silakan masuk lagi")
	// Konteks rumah sakit (header X-MedVoice-Hospital) hanya untuk pengelola platform.
	ErrHospitalContextForbidden = apperror.Forbidden("HOSPITAL_CONTEXT_FORBIDDEN", "hanya pengelola platform yang dapat bekerja di rumah sakit lain")
	ErrHospitalContextNotFound  = apperror.NotFound("HOSPITAL_NOT_FOUND", "rumah sakit tidak ditemukan")
)
