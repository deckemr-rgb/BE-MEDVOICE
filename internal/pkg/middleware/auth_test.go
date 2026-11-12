package middleware

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"medvoice-server/internal/pkg/apperror"
)

type fakeAuth struct {
	byKey   map[string]Principal
	byToken map[string]Principal
}

func (f fakeAuth) Authenticate(_ context.Context, c Credentials) (Principal, error) {
	switch c.Hospital {
	case "terlarang":
		return Principal{}, apperror.Forbidden("HOSPITAL_CONTEXT_FORBIDDEN", "hanya pengelola platform")
	case "tidak-ada":
		return Principal{}, apperror.NotFound("HOSPITAL_NOT_FOUND", "rumah sakit tidak ditemukan")
	}
	if p, ok := f.byKey[c.APIKey]; ok && c.APIKey != "" {
		return p, nil
	}
	if p, ok := f.byToken[c.BearerToken]; ok && c.BearerToken != "" {
		return p, nil
	}
	return Principal{}, errors.New("tidak dikenal")
}

type fakeLimiter struct{ allow bool }

func (f fakeLimiter) Allow(string, int) bool { return f.allow }

// keyLimiter mencatat kunci yang dipakai dan menolak setelah max panggilan per kunci.
type keyLimiter struct{ seen map[string]int }

func (k *keyLimiter) Allow(key string, max int) bool {
	k.seen[key]++
	return k.seen[key] <= max
}
func (k *keyLimiter) RetryAfter(string) time.Duration { return time.Second }
func (f fakeLimiter) RetryAfter(string) time.Duration {
	return 30 * time.Second
}

func newApp(a Authenticator, lim RateLimiter) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RequestID())
	g := r.Group("/api", Authenticate(a, NewOrigins(CORSConfig{Static: []string{"http://static.example"}}), lim))
	g.GET("/any", func(c *gin.Context) { c.Status(200) })
	g.GET("/user", RequireUser(), func(c *gin.Context) { c.Status(200) })
	g.GET("/key", RequireAPIKey(), func(c *gin.Context) { c.Status(200) })
	g.GET("/admin", RequirePermission(PermUserManage), func(c *gin.Context) { c.Status(200) })
	g.GET("/approve", RequirePermission(PermSessionRead, PermSOAPApprove), func(c *gin.Context) { c.Status(200) })
	return r
}

func do(r http.Handler, path string, hdr map[string]string) int {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code
}

func TestAuthenticateAndRoles(t *testing.T) {
	clinical := []string{PermQueueView, PermSessionRecord, PermSessionRead, PermSOAPEdit, PermSOAPApprove, PermSOAPSubmit}
	doctor := Principal{Kind: KindUser, ClientID: uuid.New(), UserID: uuid.New(), Role: RoleDoctor, AllowedOrigins: []string{"http://rs.example"}, Permissions: clinical}
	admin := doctor
	admin.Role, admin.Permissions = RoleAdmin, append([]string{PermUserManage, PermRoleManage}, clinical...)
	widget := doctor // token widget milik admin: izinnya dibatasi ke izin klinis satu sesi
	widget.Role, widget.SessionScope, widget.Permissions = RoleAdmin, uuid.New(), WidgetPermissions
	perawat := doctor // peran buatan RS: boleh merekam dan membaca, tidak boleh menyetujui
	perawat.Role, perawat.Permissions = "r-perawat", []string{PermQueueView, PermSessionRecord, PermSessionRead}
	key := Principal{Kind: KindAPIKey, ClientID: doctor.ClientID, Permissions: APIKeyPermissions}
	r := newApp(fakeAuth{byKey: map[string]Principal{"mvk_1": key}, byToken: map[string]Principal{"tok-dokter": doctor, "tok-admin": admin, "tok-widget": widget, "tok-perawat": perawat}}, fakeLimiter{true})

	assert.Equal(t, 401, do(r, "/api/any", nil), "tanpa kredensial")
	assert.Equal(t, 401, do(r, "/api/any", map[string]string{"Authorization": "Bearer salah"}))
	assert.Equal(t, 200, do(r, "/api/any", map[string]string{"X-API-Key": "mvk_1"}))
	assert.Equal(t, 200, do(r, "/api/any", map[string]string{"Authorization": "Bearer tok-dokter"}))

	assert.Equal(t, 403, do(r, "/api/user", map[string]string{"X-API-Key": "mvk_1"}), "kunci API bukan pengguna")
	assert.Equal(t, 200, do(r, "/api/user", map[string]string{"Authorization": "Bearer tok-widget"}), "token widget tetap pengguna")
	assert.Equal(t, 403, do(r, "/api/key", map[string]string{"Authorization": "Bearer tok-dokter"}))
	assert.Equal(t, 200, do(r, "/api/key", map[string]string{"X-API-Key": "mvk_1"}))

	assert.Equal(t, 403, do(r, "/api/admin", map[string]string{"Authorization": "Bearer tok-dokter"}), "dokter tidak memegang user:manage")
	assert.Equal(t, 200, do(r, "/api/admin", map[string]string{"Authorization": "Bearer tok-admin"}))
	assert.Equal(t, 403, do(r, "/api/admin", map[string]string{"Authorization": "Bearer tok-widget"}), "token widget tidak boleh ke halaman admin")
	assert.Equal(t, 403, do(r, "/api/admin", map[string]string{"X-API-Key": "mvk_1"}))

	// Izin, bukan peran: rute yang butuh dua izin menolak siapa pun yang kurang salah satunya.
	assert.Equal(t, 200, do(r, "/api/approve", map[string]string{"Authorization": "Bearer tok-dokter"}))
	assert.Equal(t, 403, do(r, "/api/approve", map[string]string{"Authorization": "Bearer tok-perawat"}), "peran buatan tanpa soap:approve")
	assert.Equal(t, 403, do(r, "/api/approve", map[string]string{"X-API-Key": "mvk_1"}), "kunci API tidak boleh menyetujui SOAP")
}

func TestOriginEnforcedPerClient(t *testing.T) {
	doctor := Principal{Kind: KindUser, ClientID: uuid.New(), UserID: uuid.New(), Role: RoleDoctor, AllowedOrigins: []string{"http://rs.example"}}
	r := newApp(fakeAuth{byToken: map[string]Principal{"tok": doctor}}, fakeLimiter{true})
	h := map[string]string{"Authorization": "Bearer tok"}
	assert.Equal(t, 200, do(r, "/api/any", h), "tanpa Origin (bukan browser)")
	h["Origin"] = "http://rs.example"
	assert.Equal(t, 200, do(r, "/api/any", h), "origin RS sendiri")
	h["Origin"] = "http://static.example"
	assert.Equal(t, 200, do(r, "/api/any", h), "origin statis dari env")
	h["Origin"] = "http://example.com"
	assert.Equal(t, 200, do(r, "/api/any", h), "same-origin dengan host server")
	h["Origin"] = "http://lain.example"
	assert.Equal(t, 403, do(r, "/api/any", h), "origin RS lain ditolak")
}

func TestRateLimited(t *testing.T) {
	p := Principal{Kind: KindAPIKey, ClientID: uuid.New(), RateLimit: 10}
	r := newApp(fakeAuth{byKey: map[string]Principal{"k": p}}, fakeLimiter{false})
	req := httptest.NewRequest(http.MethodGet, "/api/any", nil)
	req.Header.Set("X-API-Key", "k")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	assert.Equal(t, 429, rec.Code)
	assert.NotEmpty(t, rec.Header().Get("Retry-After"))
}

func TestRequirePasswordChanged(t *testing.T) {
	doctor := Principal{Kind: KindUser, ClientID: uuid.New(), UserID: uuid.New(), Role: RoleDoctor}
	temp := doctor
	temp.MustChangePassword = true
	key := Principal{Kind: KindAPIKey, ClientID: doctor.ClientID}
	a := fakeAuth{byKey: map[string]Principal{"mvk_1": key}, byToken: map[string]Principal{"tok-ok": doctor, "tok-temp": temp}}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/api", Authenticate(a, nil, nil), RequirePasswordChanged("/api/me", "/api/me/password"))
	for _, path := range []string{"/me", "/me/password", "/sessions", "/sessions/:id"} {
		g.GET(path, func(c *gin.Context) { c.Status(200) })
	}

	tempHdr := map[string]string{"Authorization": "Bearer tok-temp"}
	assert.Equal(t, 200, do(r, "/api/me", tempHdr), "profil tetap boleh")
	assert.Equal(t, 200, do(r, "/api/me/password", tempHdr), "ganti kata sandi tetap boleh")
	assert.Equal(t, 403, do(r, "/api/sessions", tempHdr), "fitur lain ditolak sampai kata sandi diganti")
	assert.Equal(t, 403, do(r, "/api/sessions/abc", tempHdr), "rute berparameter dicocokkan menurut polanya")

	assert.Equal(t, 200, do(r, "/api/sessions", map[string]string{"Authorization": "Bearer tok-ok"}))
	assert.Equal(t, 200, do(r, "/api/sessions", map[string]string{"X-API-Key": "mvk_1"}), "kunci API tidak terpengaruh")

	req := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	req.Header.Set("Authorization", "Bearer tok-temp")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	assert.Contains(t, rec.Body.String(), "AUTH_PASSWORD_CHANGE_REQUIRED")
}

func TestRateLimitPerUserForLoginsAndPerHospitalForAPIKeys(t *testing.T) {
	rs := uuid.New()
	budi := Principal{Kind: KindUser, ClientID: rs, UserID: uuid.New(), Role: RoleDoctor, RateLimit: 2}
	sari := Principal{Kind: KindUser, ClientID: rs, UserID: uuid.New(), Role: RoleDoctor, RateLimit: 2}
	key := Principal{Kind: KindAPIKey, ClientID: rs, RateLimit: 1}
	lim := &keyLimiter{seen: map[string]int{}}
	r := newApp(fakeAuth{byKey: map[string]Principal{"mvk_1": key}, byToken: map[string]Principal{"tok-budi": budi, "tok-sari": sari}}, lim)
	hb, hs, hk := map[string]string{"Authorization": "Bearer tok-budi"}, map[string]string{"Authorization": "Bearer tok-sari"}, map[string]string{"X-API-Key": "mvk_1"}

	assert.Equal(t, 200, do(r, "/api/any", hb))
	assert.Equal(t, 200, do(r, "/api/any", hb))
	assert.Equal(t, 429, do(r, "/api/any", hb), "Budi melewati batasnya sendiri")
	assert.Equal(t, 200, do(r, "/api/any", hs), "rekan satu RS tidak ikut terkena")
	assert.Equal(t, 200, do(r, "/api/any", hk), "kunci API punya hitungan sendiri per RS")
	assert.Equal(t, 429, do(r, "/api/any", hk))
	assert.Equal(t, 3, lim.seen["user:"+budi.UserID.String()])
	assert.Equal(t, 2, lim.seen["client:"+rs.String()])
}

func TestAccessLogIdentifiesCallerByIDOnly(t *testing.T) {
	doctor := Principal{Kind: KindUser, ClientID: uuid.New(), UserID: uuid.New(), Username: "budi", Role: RoleDoctor}
	var buf bytes.Buffer
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RequestID(), Logger(slog.New(slog.NewJSONHandler(&buf, nil))))
	g := r.Group("/api", Authenticate(fakeAuth{byToken: map[string]Principal{"tok": doctor}}, nil, nil))
	g.GET("/any", func(c *gin.Context) { c.Status(200) })

	assert.Equal(t, 200, do(r, "/api/any?nama=pasien-rahasia", map[string]string{"Authorization": "Bearer tok"}))
	line := buf.String()
	assert.Contains(t, line, `"user_id":"`+doctor.UserID.String()+`"`)
	assert.Contains(t, line, `"client_id":"`+doctor.ClientID.String()+`"`)
	assert.Contains(t, line, `"auth":"user"`)
	assert.False(t, strings.Contains(line, "budi") || strings.Contains(line, "pasien-rahasia") || strings.Contains(line, "tok"),
		"tanpa nama pengguna, query string, atau token: %s", line)

	buf.Reset()
	assert.Equal(t, 401, do(r, "/api/any", nil))
	assert.NotContains(t, buf.String(), "user_id", "request yang tidak dikenali tidak punya ID")
}

func TestCanGrantBlocksAdministrativeEscalation(t *testing.T) {
	hr := Principal{Kind: KindUser, Permissions: []string{PermUserManage}}
	assert.True(t, hr.CanGrant([]string{PermQueueView, PermSessionRecord, PermSOAPApprove}), "izin klinis selalu boleh diberikan")
	assert.True(t, hr.CanGrant([]string{PermUserManage}), "izin administratif yang ia pegang")
	assert.False(t, hr.CanGrant([]string{PermSessionRecord, PermAuditRead}), "izin administratif yang tidak ia pegang")
	assert.False(t, hr.CanGrant([]string{PermRoleManage}))
	platform := Principal{Kind: KindUser, Permissions: []string{PermHospitalManage, PermUserManage}}
	assert.True(t, platform.CanGrant([]string{PermIntegrationManage, PermSettingsManage, PermRoleManage}), "pengelola platform boleh memasang peran RS apa pun")
	assert.True(t, Principal{}.CanGrant(nil))
}

func TestHospitalContextErrorsAreNotTreatedAsLoggedOut(t *testing.T) {
	doctor := Principal{Kind: KindUser, ClientID: uuid.New(), UserID: uuid.New(), Role: RoleDoctor}
	r := newApp(fakeAuth{byToken: map[string]Principal{"tok": doctor}}, fakeLimiter{true})
	h := map[string]string{"Authorization": "Bearer tok", HeaderHospital: "terlarang"}
	assert.Equal(t, 403, do(r, "/api/any", h), "konteks RS ditolak: 403, bukan 401 (sesi tetap sah)")
	h[HeaderHospital] = "tidak-ada"
	assert.Equal(t, 404, do(r, "/api/any", h))
	delete(h, HeaderHospital)
	assert.Equal(t, 200, do(r, "/api/any", h))
}
