// Package users mengelola akun pengguna (dokter, admin RS, superadmin) dan daftar peran.
// Dipakai dua pintu dengan aturan yang sama: /admin/users (admin di RS-nya sendiri) dan /platform/hospitals/:id/users
// (superadmin, RS mana pun); karena itu service menerima client_id sasaran.
package users

import (
	"context"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/identity"
)

var (
	emailRe    = regexp.MustCompile(`^[^@\s]{1,64}@[^@\s]+\.[^@\s]{2,}$`)
	nipRe      = regexp.MustCompile(`^[A-Za-z0-9._-]{3,40}$`)
	usernameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{3,60}$`)
)

// Role adalah baris tabel account.role.
type Role struct {
	// Code: kunci internal peran (dipakai pada pengguna dan URL). Peran bawaan: dokter/admin/superadmin.
	Code string `json:"code"`
	// Name: kode role yang dipilih pengelola (huruf kecil, mis. "perawat_igd"); unik di dalam rumah sakit dan tidak
	// bisa diubah setelah dibuat. Untuk peran bawaan sama dengan Code.
	Name        string `json:"name"`
	Label       string `json:"label"`
	Scope       string `json:"scope" enums:"hospital,platform"`
	Rank        int    `json:"rank"`
	Description string `json:"description"`
	// IsSystem: peran bawaan (dokter, admin, superadmin); tidak bisa diubah atau dihapus.
	IsSystem bool `json:"is_system"`
	// Permissions: izin yang dimiliki peran ini.
	Permissions []string `json:"permissions"`
	// Users: jumlah pengguna client ini yang memakai peran tersebut.
	Users int `json:"users"`
}

// Can melaporkan apakah peran ini memegang izin perm.
func (r Role) Can(perm string) bool { return slices.Contains(r.Permissions, perm) }

// Me adalah profil pengguna beserta konteks RS-nya (halaman profil).
type Me struct {
	identity.Account
	ClientName  string
	RoleLabel   string
	ConsentText string
}

type Repository interface {
	// FindForLogin mencari akun aktif di RS aktif menurut email/NIP/username (paling banyak 2, untuk mendeteksi identitas ganda).
	FindForLogin(ctx context.Context, ident, clientName string) ([]identity.Account, error)
	Get(ctx context.Context, id uuid.UUID) (identity.Account, error)
	GetInClient(ctx context.Context, clientID, id uuid.UUID) (identity.Account, error)
	List(ctx context.Context, clientID uuid.UUID) ([]identity.Account, error)
	// Create mengisi ID dan CreatedAt. db boleh transaksi pemanggil (pembuatan RS + admin pertamanya).
	Create(ctx context.Context, db database.DBTX, a *identity.Account) error
	Update(ctx context.Context, a identity.Account) error
	// GetForToken: akun + apakah token ber-jti ini sudah dicabut (satu query per request terautentikasi).
	GetForToken(ctx context.Context, id, jti uuid.UUID) (identity.Account, bool, error)
	// SetPasswordHash juga menaikkan token_version (semua token lama mati) dan membuka kunci akun.
	SetPasswordHash(ctx context.Context, id uuid.UUID, hash string, mustChange bool) error
	// RecordLogin mencatat login berhasil dan mengosongkan hitungan gagal.
	RecordLogin(ctx context.Context, id uuid.UUID, at time.Time) error
	// RecordLoginFailure mengembalikan waktu kunci bila kegagalan ini mengunci akun (nil = belum terkunci).
	RecordLoginFailure(ctx context.Context, id uuid.UUID, max int, lock time.Duration, at time.Time) (*time.Time, error)
	RevokeToken(ctx context.Context, userID, jti uuid.UUID, expiresAt time.Time) error
	// Unlock mengosongkan hitungan gagal login dan kunci akun pengguna RS ini.
	Unlock(ctx context.Context, clientID, id uuid.UUID) error
	// DeleteUnused menghapus akun yang belum pernah login (lihat users.delete.go); record = audit pada transaksi yang sama.
	DeleteUnused(ctx context.Context, clientID, id uuid.UUID, record func(db database.DBTX) error) error
	// Permintaan reset kata sandi (lihat users.reset.go).
	CreateResetRequest(ctx context.Context, userID uuid.UUID, now, expiredBefore time.Time) (bool, error)
	ListResetRequests(ctx context.Context, clientID uuid.UUID, status string) ([]ResetEntry, error)
	DecideResetRequest(ctx context.Context, clientID, id uuid.UUID, d ResetDecision, record func(db database.DBTX, q ResetEntry) error) (ResetEntry, error)
	ClosePendingReset(ctx context.Context, userID, by uuid.UUID, now time.Time) error
	// CountActiveManagers menghitung pengguna aktif client ini yang perannya memegang user:manage, tanpa exclude.
	CountActiveManagers(ctx context.Context, clientID, exclude uuid.UUID) (int, error)
	// RolesFor: peran yang sah untuk client ini (peran sistem sesuai cakupannya, urut dari terendah, lalu peran buatan
	// RS itu), lengkap dengan izinnya. db boleh transaksi pemanggil (RS yang baru dibuat belum terlihat di luar
	// transaksinya); nil = pool.
	RolesFor(ctx context.Context, db database.DBTX, clientID uuid.UUID) ([]Role, error)
	RoleCatalog(ctx context.Context) ([]Role, error)
	// Peran & izin (lihat users.roles.go). record dipanggil pada transaksi yang sama untuk audit.
	GetRole(ctx context.Context, clientID uuid.UUID, code string) (Role, error)
	HospitalPermissions(ctx context.Context) ([]Permission, error)
	CreateRole(ctx context.Context, clientID uuid.UUID, role Role, record func(db database.DBTX) error) error
	UpdateRole(ctx context.Context, clientID uuid.UUID, role Role, setPerms bool, record func(db database.DBTX) error) error
	DeleteRole(ctx context.Context, clientID uuid.UUID, code string, record func(db database.DBTX) error) error
	Me(ctx context.Context, id uuid.UUID) (Me, error)
	// HospitalExists: RS (bukan client platform) dengan id ini ada.
	HospitalExists(ctx context.Context, id uuid.UUID) (bool, error)
	// UpsertSimrsUser membuat/memperbarui akun dokter yang dirujuk kunci API lewat kode SIMRS-nya (tanpa kata sandi).
	UpsertSimrsUser(ctx context.Context, clientID uuid.UUID, simrsUserID, displayName string) (uuid.UUID, error)
}

// Limiter membatasi percobaan ganti kata sandi.
type Limiter interface {
	Allow(key string, max int) bool
}

type Service interface {
	List(ctx context.Context, clientID, me uuid.UUID, q string) (ListResponse, error)
	Create(ctx context.Context, by auditlog.Actor, clientID uuid.UUID, req CreateRequest) (CreatedResponse, error)
	// CreateIn seperti Create tetapi pada transaksi pemanggil (dipakai tenant saat membuat RS beserta admin pertamanya).
	CreateIn(ctx context.Context, db database.DBTX, by auditlog.Actor, clientID uuid.UUID, req CreateRequest) (CreatedResponse, error)
	Update(ctx context.Context, by auditlog.Actor, clientID, userID uuid.UUID, req UpdateRequest) error
	ResetPassword(ctx context.Context, by auditlog.Actor, clientID, userID uuid.UUID, req ResetRequest) (ResetResponse, error)
	Get(ctx context.Context, clientID, userID, me uuid.UUID) (UserResponse, error)
	Unlock(ctx context.Context, by auditlog.Actor, clientID, userID uuid.UUID) error
	// Delete: hanya akun yang salah dibuat dan belum pernah dipakai; selain itu ErrUserInUse (nonaktifkan saja).
	Delete(ctx context.Context, by auditlog.Actor, clientID, userID uuid.UUID) error
	// Lupa kata sandi: diajukan tanpa login, diputuskan admin RS atau superadmin.
	RequestPasswordReset(ctx context.Context, ip string, req PasswordResetRequest) error
	ListResetRequests(ctx context.Context, clientID uuid.UUID, status string) (ResetRequestListResponse, error)
	ApproveResetRequest(ctx context.Context, by auditlog.Actor, clientID, requestID uuid.UUID) (ResetResponse, error)
	RejectResetRequest(ctx context.Context, by auditlog.Actor, clientID, requestID uuid.UUID, req RejectResetRequest) error
	// Peran & izin.
	ListRoles(ctx context.Context, clientID uuid.UUID) ([]Role, []Permission, error)
	RolePermissions(ctx context.Context, clientID uuid.UUID, code string) ([]string, error)
	CreateRole(ctx context.Context, by auditlog.Actor, clientID uuid.UUID, req RoleRequest) (Role, error)
	UpdateRole(ctx context.Context, by auditlog.Actor, clientID uuid.UUID, code string, req RolePatch) (Role, error)
	DeleteRole(ctx context.Context, by auditlog.Actor, clientID uuid.UUID, code string) error
	// Me: profil + izin efektif request ini (dari principal: sudah memperhitungkan token widget).
	Me(ctx context.Context, userID uuid.UUID, scoped bool, permissions []string) (MeResponse, error)
	ChangePassword(ctx context.Context, by auditlog.Actor, userID uuid.UUID, req ChangePasswordRequest) error
	EnsureHospital(ctx context.Context, id uuid.UUID) error
	RoleCatalog(ctx context.Context) ([]Role, error)

	// Dipakai fitur auth (lewat interface di sisi auth).
	FindForLogin(ctx context.Context, ident, clientName string) ([]identity.Account, error)
	AccountForToken(ctx context.Context, id, jti uuid.UUID) (identity.Account, bool, error)
	RecordLoginSuccess(ctx context.Context, id uuid.UUID, at time.Time) error
	RecordLoginFailure(ctx context.Context, id uuid.UUID, max int, lock time.Duration, at time.Time) (*time.Time, error)
	RevokeToken(ctx context.Context, userID, jti uuid.UUID, expiresAt time.Time) error
	// Dipakai fitur consult saat kunci API membuat sesi atas nama dokter SIMRS.
	UpsertSimrsUser(ctx context.Context, clientID uuid.UUID, simrsUserID, displayName string) (uuid.UUID, error)
}

var (
	ErrHospitalNotFound  = apperror.NotFound("HOSPITAL_NOT_FOUND", "rumah sakit tidak ditemukan")
	ErrRoleInvalid       = apperror.Invalid("USER_ROLE_INVALID", "peran tidak sah untuk rumah sakit ini")
	ErrEmailInvalid      = apperror.Invalid("USER_EMAIL_INVALID", "format email tidak valid")
	ErrNIPInvalid        = apperror.Invalid("USER_NIP_INVALID", "format NIP tidak valid (3-40 karakter huruf/angka/._-)")
	ErrIdentityRequired  = apperror.Invalid("USER_IDENTITY_REQUIRED", "isi email atau NIP untuk login")
	ErrUsernameInvalid   = apperror.Invalid("USER_USERNAME_INVALID", "nama pengguna tidak valid (3-60 karakter huruf/angka/._-)")
	ErrPasswordTooShort  = apperror.Invalid("USER_PASSWORD_TOO_SHORT", "kata sandi minimal 10 karakter")
	ErrPasswordUnchanged = apperror.Invalid("USER_PASSWORD_UNCHANGED", "kata sandi baru harus berbeda")
	ErrWrongPassword     = apperror.Invalid("USER_WRONG_PASSWORD", "kata sandi saat ini salah")
	ErrEmailTaken        = apperror.Conflict("USER_EMAIL_TAKEN", "email sudah dipakai akun lain")
	ErrNIPTaken          = apperror.Conflict("USER_NIP_TAKEN", "NIP sudah dipakai akun lain")
	ErrUsernameTaken     = apperror.Conflict("USER_USERNAME_TAKEN", "nama pengguna sudah dipakai di rumah sakit ini")
	ErrSimrsIDTaken      = apperror.Conflict("USER_SIMRS_ID_TAKEN", "ID SIMRS sudah dipakai di rumah sakit ini")
	ErrCannotModifySelf  = apperror.Conflict("USER_CANNOT_MODIFY_SELF", "tidak dapat menonaktifkan atau mengubah peran akun sendiri")
	ErrLastAdmin         = apperror.Conflict("USER_LAST_ADMIN", "harus tersisa minimal satu pengelola pengguna aktif")
	ErrUseProfile        = apperror.Conflict("USER_USE_PROFILE", "kata sandi sendiri diganti lewat halaman profil")
	ErrScopedToken       = apperror.Forbidden("USER_LOGIN_REQUIRED", "token widget tidak dapat mengganti kata sandi")
	ErrRateLimited       = apperror.TooManyRequests("RATE_LIMITED", "terlalu banyak percobaan, coba lagi nanti")
)
