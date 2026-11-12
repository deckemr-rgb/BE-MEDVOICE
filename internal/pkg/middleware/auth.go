package middleware

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"medvoice-server/internal/pkg/observability"
)

const ctxKeyPrincipal = "principal"

// Jenis principal: kunci API milik server RS (integrasi SIMRS) atau pengguna yang login (dokter/admin/superadmin).
const (
	KindAPIKey = "api_key"
	KindUser   = "user"
)

// Peran pengguna. Daftar resminya ada di tabel account.role; konstanta ini dipakai untuk pemeriksaan hak akses di kode.
const (
	RoleDoctor     = "dokter"
	RoleAdmin      = "admin"
	RoleSuperadmin = "superadmin"
)

// Principal adalah identitas pemanggil pada sebuah request: RS (client) yang menjadi konteks data, dan
// pengguna bila login lewat token. Token widget (SessionScope) hanya berlaku untuk satu sesi konsultasi.
type Principal struct {
	Kind           string
	ClientID       uuid.UUID
	ClientName     string
	Adapter        string
	AllowedOrigins []string
	MonthlyQuota   *int
	// RateLimit: request per menit. Kunci API: batas RS (tenant.client.rate_limit_per_min), dihitung per RS.
	// Pengguna login: batas per orang (USER_RATE_PER_MIN), dihitung per pengguna supaya satu orang tidak menghabiskan jatah rekannya.
	RateLimit int
	// UserID uuid.Nil untuk kunci API.
	UserID      uuid.UUID
	Username    string
	SimrsUserID string
	Role        string
	// SessionScope: uuid.Nil = token penuh; selain itu token widget yang hanya untuk sesi tersebut.
	SessionScope uuid.UUID
	IP           string
	// TokenID (klaim jti) dan TokenExpiresAt: token yang dipakai request ini; dipakai logout untuk mencabutnya.
	TokenID        uuid.UUID
	TokenExpiresAt time.Time
	// MustChangePassword: masih memakai kata sandi sementara; hanya profil, ganti kata sandi, dan logout yang boleh.
	MustChangePassword bool
}

func (p Principal) IsUser() bool   { return p.Kind == KindUser }
func (p Principal) IsAPIKey() bool { return p.Kind == KindAPIKey }
func (p Principal) IsScoped() bool { return p.SessionScope != uuid.Nil }
func (p Principal) HasRole(roles ...string) bool {
	return p.IsUser() && slices.Contains(roles, p.Role)
}

// RateLimitKey: integrasi (kunci API) dihitung per RS, pengguna login dihitung per orang.
func (p Principal) RateLimitKey() string {
	if p.IsUser() {
		return "user:" + p.UserID.String()
	}
	return "client:" + p.ClientID.String()
}

// ActorID: pengguna bila login, selain itu RS pemilik kunci API (untuk audit).
func (p Principal) ActorID() string {
	if p.IsUser() {
		return p.UserID.String()
	}
	return p.ClientID.String()
}

// Credentials adalah kredensial mentah dari request HTTP atau pesan pertama WebSocket.
type Credentials struct {
	APIKey      string
	BearerToken string
	IP          string
}

// Authenticator memverifikasi kredensial menjadi Principal. Dipenuhi service fitur auth.
type Authenticator interface {
	Authenticate(ctx context.Context, cred Credentials) (Principal, error)
}

// RateLimiter membatasi request per menit menurut kunci (lihat Principal.RateLimitKey); batasnya ada di Principal.RateLimit.
type RateLimiter interface {
	Allow(key string, max int) bool
	RetryAfter(key string) time.Duration
}

// Authenticate mewajibkan X-API-Key atau Authorization: Bearer. Setelah identitas diketahui, origin diperiksa terhadap
// daftar RS pemanggil (same-origin dan origin statis selalu boleh) dan batas request diterapkan (per RS untuk kunci
// API, per orang untuk pengguna login).
func Authenticate(a Authenticator, origins *Origins, limiter RateLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		cred := Credentials{APIKey: strings.TrimSpace(c.GetHeader("X-API-Key")), IP: c.ClientIP()}
		if scheme, raw, ok := strings.Cut(c.GetHeader("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
			cred.BearerToken = strings.TrimSpace(raw)
		}
		if cred.APIKey == "" && cred.BearerToken == "" {
			abort(c, http.StatusUnauthorized, "UNAUTHENTICATED", "kunci API atau token akses diperlukan")
			return
		}
		p, err := a.Authenticate(c.Request.Context(), cred)
		if err != nil {
			abort(c, http.StatusUnauthorized, "UNAUTHENTICATED", "kredensial tidak valid atau kedaluwarsa")
			return
		}
		if origins != nil && !origins.AllowedFor(c.GetHeader("Origin"), c.Request.Host, p.AllowedOrigins) {
			abort(c, http.StatusForbidden, "ORIGIN_NOT_ALLOWED", "origin tidak terdaftar untuk rumah sakit ini")
			return
		}
		if limiter != nil && p.RateLimit > 0 && !limiter.Allow(p.RateLimitKey(), p.RateLimit) {
			c.Header("Retry-After", strconv.Itoa(int(limiter.RetryAfter(p.RateLimitKey()).Seconds())+1))
			abort(c, http.StatusTooManyRequests, "RATE_LIMITED", "terlalu banyak permintaan, coba lagi sebentar")
			return
		}
		c.Set(ctxKeyPrincipal, p)
		observability.SetUser(c.Request.Context(), p.ActorID()) // hanya ID (pengguna, atau RS untuk kunci API)
		c.Next()
	}
}

// RequireUser menolak kunci API: endpoint ini hanya untuk pengguna yang login (termasuk token widget).
func RequireUser() gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := PrincipalFrom(c)
		if !ok || !p.IsUser() {
			abort(c, http.StatusForbidden, "USER_LOGIN_REQUIRED", "endpoint ini membutuhkan login pengguna")
			return
		}
		c.Next()
	}
}

// RequireAPIKey: hanya server RS (kunci API), bukan browser.
func RequireAPIKey() gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := PrincipalFrom(c)
		if !ok || !p.IsAPIKey() {
			abort(c, http.StatusForbidden, "API_KEY_REQUIRED", "endpoint ini hanya untuk kunci API")
			return
		}
		c.Next()
	}
}

// RequireRole: pengguna login penuh (bukan token widget) dengan salah satu peran yang disebut.
func RequireRole(roles ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := PrincipalFrom(c)
		if !ok || !p.IsUser() {
			abort(c, http.StatusForbidden, "USER_LOGIN_REQUIRED", "endpoint ini membutuhkan login pengguna")
			return
		}
		if p.IsScoped() || !p.HasRole(roles...) {
			abort(c, http.StatusForbidden, "FORBIDDEN", "anda tidak memiliki izin untuk aksi ini")
			return
		}
		c.Next()
	}
}

// RequireClinical menolak superadmin pada rute data klinis (sesi, antrean, transkrip, SOAP): pengelola platform tidak
// punya akses data pasien. Kunci API dan pengguna RS (dokter, admin RS) lolos.
func RequireClinical() gin.HandlerFunc {
	return func(c *gin.Context) {
		if p, ok := PrincipalFrom(c); ok && p.HasRole(RoleSuperadmin) {
			abort(c, http.StatusForbidden, "CLINICAL_ROLE_REQUIRED", "peran ini tidak punya akses data klinis")
			return
		}
		c.Next()
	}
}

// RequirePasswordChanged menolak pengguna yang masih memakai kata sandi sementara, kecuali pada rute exempt
// (pola rute lengkap seperti c.FullPath(), mis. "/api/v1/me/password"). Kunci API tidak terpengaruh.
func RequirePasswordChanged(exempt ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := PrincipalFrom(c)
		if ok && p.MustChangePassword && !slices.Contains(exempt, c.FullPath()) {
			abort(c, http.StatusForbidden, "AUTH_PASSWORD_CHANGE_REQUIRED", "kata sandi sementara harus diganti terlebih dahulu")
			return
		}
		c.Next()
	}
}

func PrincipalFrom(c *gin.Context) (Principal, bool) {
	v, ok := c.Get(ctxKeyPrincipal)
	if !ok {
		return Principal{}, false
	}
	p, ok := v.(Principal)
	return p, ok
}

// SetPrincipal menaruh principal ke context; dipakai Authenticate dan test.
func SetPrincipal(c *gin.Context, p Principal) { c.Set(ctxKeyPrincipal, p) }

// abort menulis error dengan bentuk yang sama seperti response.Error (paket response mengimpor middleware).
func abort(c *gin.Context, status int, code, msg string) {
	c.AbortWithStatusJSON(status, gin.H{"error": gin.H{
		"code":       code,
		"message":    msg,
		"request_id": GetRequestID(c),
	}})
}
