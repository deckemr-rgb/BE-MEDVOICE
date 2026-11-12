// Package identity memuat kontrak data RS (client) dan akun pengguna antara fitur pemiliknya (tenant, users) dan
// fitur yang membutuhkannya (auth, consult). Tipe bersama di pkg membuat service pemilik langsung memenuhi interface
// fitur lain tanpa adapter dan tanpa fitur saling mengimpor.
package identity

import (
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
)

var (
	ErrClientNotFound = apperror.NotFound("CLIENT_NOT_FOUND", "rumah sakit tidak ditemukan")
	ErrUserNotFound   = apperror.NotFound("USER_NOT_FOUND", "pengguna tidak ditemukan")
)

// Client adalah satu rumah sakit (tenant) atau client platform tempat superadmin tinggal.
type Client struct {
	ID             uuid.UUID
	Name           string
	IsPlatform     bool
	AllowedOrigins []string
	RateLimit      int
	MonthlyQuota   *int
	WebhookURL     string
	Adapter        string
	// RetentionDays, SessionMinutes: NULL = pakai nilai bawaan server.
	RetentionDays  *int
	SessionMinutes *int
	ConsentText    string
	LastTest       *ConnectionTest
	Active         bool
	CreatedAt      time.Time
}

// ConnectionTest adalah hasil uji sambungan SIMRS terakhir.
type ConnectionTest struct {
	At        time.Time
	OK        bool
	LatencyMs *int
	Detail    string
}

// Account adalah data akun untuk verifikasi login. Memuat password hash: TIDAK boleh dikirim ke klien.
type Account struct {
	ID           uuid.UUID
	ClientID     uuid.UUID
	Username     string
	Email        string
	NIP          string
	SimrsUserID  string
	DisplayName  string
	Role         string
	Title        string
	PasswordHash string
	Active       bool
	LastLoginAt  *time.Time
	CreatedAt    time.Time
	// TokenVersion naik setiap kata sandi berubah; token login dengan versi lain ditolak.
	TokenVersion int
	// MustChangePassword: kata sandi dipasang orang lain (admin/CLI) dan belum diganti pemiliknya.
	MustChangePassword bool
	FailedLogins       int
	// LockedUntil: akun terkunci sampai waktu ini karena gagal login berulang; nil = tidak terkunci.
	LockedUntil *time.Time
	// Permissions: izin dari peran akun. Hanya diisi saat memverifikasi token (AccountForToken).
	Permissions []string
}

// LockedAt melaporkan apakah akun masih terkunci pada waktu now.
func (a Account) LockedAt(now time.Time) bool {
	return a.LockedUntil != nil && now.Before(*a.LockedUntil)
}

// Profile adalah data pengguna yang aman ditampilkan.
type Profile struct {
	ID          uuid.UUID  `json:"id"`
	Username    string     `json:"username"`
	DisplayName string     `json:"display_name"`
	Email       string     `json:"email,omitempty"`
	NIP         string     `json:"nip,omitempty"`
	SimrsUserID string     `json:"simrs_user_id"`
	Role        string     `json:"role"`
	Title       string     `json:"title,omitempty"`
	Active      bool       `json:"active"`
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

func (a Account) Profile() Profile {
	return Profile{ID: a.ID, Username: a.Username, DisplayName: a.DisplayName, Email: a.Email, NIP: a.NIP,
		SimrsUserID: a.SimrsUserID, Role: a.Role, Title: a.Title, Active: a.Active, LastLoginAt: a.LastLoginAt, CreatedAt: a.CreatedAt}
}
