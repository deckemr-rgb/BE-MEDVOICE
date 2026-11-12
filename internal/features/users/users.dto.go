package users

import (
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/identity"
)

type CreateRequest struct {
	DisplayName string `json:"display_name" binding:"required,min=1,max=200" example:"dr. Budi Santoso"`
	Email       string `json:"email" binding:"max=120" example:"budi@rs-contoh.id"`
	NIP         string `json:"nip" binding:"max=40"`
	// Username kosong = dari bagian depan email, atau NIP.
	Username    string `json:"username" binding:"max=60"`
	SimrsUserID string `json:"simrs_user_id" binding:"max=100" example:"D-0012"`
	// Role: kode peran dari GET /admin/roles (bawaan: dokter, admin; atau peran buatan RS). Kosong = peran bawaan
	// terendah untuk client ini (dokter di RS, superadmin di platform).
	Role string `json:"role" binding:"max=40" example:"dokter"`
	// Title: jabatan (teks bebas), mis. "Dokter Umum", "Sp.PD"; bukan hak akses.
	Title string `json:"title" binding:"max=80"`
	// Password kosong = dibuat acak dan ditampilkan SEKALI di respons. Pengguna wajib menggantinya saat login pertama.
	Password string `json:"password" binding:"max=200"`
	// PasswordPermanent: tidak mewajibkan ganti kata sandi. Hanya untuk data contoh (cmd/seed); tidak bisa diisi lewat API.
	PasswordPermanent bool `json:"-"`
}

// UpdateRequest: hanya field yang dikirim yang berubah (pointer nil = tidak dikirim). Email/NIP null = dihapus.
type UpdateRequest struct {
	DisplayName *string `json:"display_name" binding:"omitempty,min=1,max=200"`
	Email       *string `json:"email" binding:"omitempty,max=120"`
	NIP         *string `json:"nip" binding:"omitempty,max=40"`
	SimrsUserID *string `json:"simrs_user_id" binding:"omitempty,max=100"`
	Role        *string `json:"role" binding:"omitempty,max=40"`
	Title       *string `json:"title" binding:"omitempty,max=80"`
	Active      *bool   `json:"active"`
}

type ResetRequest struct {
	// Password kosong = dibuat acak dan ditampilkan SEKALI di respons. Pengguna wajib menggantinya saat login berikutnya;
	// semua sesi login pengguna itu berakhir dan kunci akun dibuka.
	Password string `json:"password" binding:"max=200"`
}

type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password" binding:"required,max=200"`
	NewPassword     string `json:"new_password" binding:"required,max=200"`
}

type UserResponse struct {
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
	IsSelf      bool       `json:"is_self"`
	// MustChangePassword: masih memakai kata sandi sementara dari admin.
	MustChangePassword bool `json:"must_change_password"`
	// LockedUntil terisi hanya selama akun terkunci karena gagal login berulang (reset kata sandi membukanya).
	LockedUntil *time.Time `json:"locked_until,omitempty"`
}

type ListResponse struct {
	Total int            `json:"total"`
	Items []UserResponse `json:"items"`
	// Roles: peran yang boleh dipasang pada pengguna client ini, urut dari terendah.
	Roles      []string          `json:"roles"`
	RoleLabels map[string]string `json:"role_labels"`
}

type CreatedResponse struct {
	ID       uuid.UUID `json:"id"`
	Username string    `json:"username"`
	// TemporaryPassword hanya ada bila kata sandi dibuat otomatis; tampil sekali.
	TemporaryPassword string `json:"temporary_password,omitempty"`
}

type ResetResponse struct {
	OK                bool   `json:"ok"`
	TemporaryPassword string `json:"temporary_password,omitempty"`
}

type MeResponse struct {
	ID          uuid.UUID  `json:"id"`
	DisplayName string     `json:"display_name"`
	Username    string     `json:"username"`
	Client      string     `json:"client"`
	Scoped      bool       `json:"scoped"`
	Email       string     `json:"email,omitempty"`
	NIP         string     `json:"nip,omitempty"`
	Role        string     `json:"role"`
	RoleLabel   string     `json:"role_label"`
	SimrsUserID string     `json:"simrs_user_id"`
	Title       string     `json:"title,omitempty"`
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
	ConsentText string     `json:"consent_text,omitempty"`
	// MustChangePassword true: semua endpoint selain profil, ganti kata sandi, dan logout ditolak (AUTH_PASSWORD_CHANGE_REQUIRED).
	MustChangePassword bool `json:"must_change_password"`
	// ActingHospital: kode RS yang sedang dijadikan konteks oleh pengelola platform (header X-MedVoice-Hospital);
	// kosong = bekerja di client-nya sendiri. Saat terisi, permissions memuat seluruh izin rumah sakit itu.
	ActingHospital string `json:"acting_hospital,omitempty"`
	// Permissions: izin efektif pengguna (mis. "soap:approve"). Frontend menampilkan menu dan tombol menurut daftar ini;
	// server tetap memeriksa izin di setiap endpoint.
	Permissions []string `json:"permissions" example:"queue:view,session:record"`
}

func ToUserResponse(a identity.Account, me uuid.UUID, now time.Time) UserResponse {
	out := UserResponse{ID: a.ID, Username: a.Username, DisplayName: a.DisplayName, Email: a.Email, NIP: a.NIP, SimrsUserID: a.SimrsUserID,
		Role: a.Role, Title: a.Title, Active: a.Active, LastLoginAt: a.LastLoginAt, CreatedAt: a.CreatedAt, IsSelf: a.ID == me,
		MustChangePassword: a.MustChangePassword}
	if a.LockedAt(now) {
		out.LockedUntil = a.LockedUntil
	}
	return out
}
