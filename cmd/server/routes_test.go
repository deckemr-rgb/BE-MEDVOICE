package main

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"

	"medvoice-server/internal/features/audit"
	"medvoice-server/internal/features/consult"
	"medvoice-server/internal/features/tenant"
	"medvoice-server/internal/features/users"
	"medvoice-server/internal/features/visits"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/testutil"
)

// Matriks hak akses: setiap rute yang dibatasi peran/jenis principal harus menolak principal yang salah SEBELUM
// handler dipanggil (service nil: bila handler sampai terpanggil, test panic = bukti middleware bocor).
func routerFor(p middleware.Principal) *gin.Engine {
	r := testutil.NewRouter()
	r.Use(testutil.WithPrincipal(p))
	v1 := r.Group("/api/v1")
	users.RegisterRoutes(r.Group("/public"), v1, users.NewHandler(nil))
	tenant.RegisterRoutes(v1, tenant.NewHandler(nil))
	consult.RegisterRoutes(v1, consult.NewHandler(nil))
	visits.RegisterRoutes(v1, visits.NewHandler(nil))
	audit.RegisterRoutes(v1, audit.NewHandler(nil))
	return r
}

func TestForbiddenMatrix(t *testing.T) {
	doctor := testutil.UserPrincipal(middleware.RoleDoctor)
	admin := testutil.UserPrincipal(middleware.RoleAdmin)
	superadmin := testutil.UserPrincipal(middleware.RoleSuperadmin)
	widget := testutil.UserPrincipal(middleware.RoleAdmin)
	widget.SessionScope, widget.Permissions = doctor.UserID, middleware.WidgetPermissions
	apiKey := testutil.APIKeyPrincipal()

	cases := []struct {
		name   string
		p      middleware.Principal
		method string
		path   string
	}{
		{"dokter ke admin users", doctor, http.MethodGet, "/api/v1/admin/users"},
		{"dokter ke integrasi", doctor, http.MethodGet, "/api/v1/admin/integration"},
		{"dokter ke pengaturan", doctor, http.MethodPut, "/api/v1/admin/settings/privacy"},
		{"dokter ke audit RS", doctor, http.MethodGet, "/api/v1/admin/audit"},
		{"dokter ke pengiriman", doctor, http.MethodGet, "/api/v1/admin/integration/submissions"},
		{"dokter ke unit", doctor, http.MethodGet, "/api/v1/admin/units"},
		{"dokter ke pendaftaran kunjungan", doctor, http.MethodPost, "/api/v1/admin/visits"},
		{"superadmin ke kunjungan pasien", superadmin, http.MethodGet, "/api/v1/admin/visits"},
		{"superadmin ke antrean", superadmin, http.MethodGet, "/api/v1/queue"},
		{"superadmin membuat sesi", superadmin, http.MethodPost, "/api/v1/sessions"},
		{"superadmin ke riwayat sesi", superadmin, http.MethodGet, "/api/v1/sessions"},
		{"superadmin ke hasil sesi", superadmin, http.MethodGet, "/api/v1/sessions/" + doctor.UserID.String() + "/review"},
		{"superadmin ke audit sesi", superadmin, http.MethodGet, "/api/v1/sessions/" + doctor.UserID.String() + "/audit"},
		{"superadmin ke pencarian kode", superadmin, http.MethodGet, "/api/v1/terminology/ICD10/search"},
		{"admin ke sinkronisasi (hanya kunci API)", admin, http.MethodPost, "/api/v1/visits/sync"},
		{"dokter ke daftar peran", doctor, http.MethodGet, "/api/v1/admin/roles"},
		{"admin ke peran RS lain", admin, http.MethodGet, "/api/v1/platform/hospitals/" + doctor.ClientID.String() + "/roles"},
		{"admin membuat peran di RS lain", admin, http.MethodPost, "/api/v1/platform/hospitals/" + doctor.ClientID.String() + "/roles"},
		{"superadmin membuat peran RS", superadmin, http.MethodPost, "/api/v1/admin/roles"},
		{"superadmin ke integrasi", superadmin, http.MethodGet, "/api/v1/admin/integration"},
		{"superadmin ke pengaturan RS", superadmin, http.MethodGet, "/api/v1/admin/settings"},
		{"admin ke status sistem", admin, http.MethodGet, "/api/v1/platform/system"},
		{"kunci API menyetujui SOAP", apiKey, http.MethodPost, "/api/v1/sessions/" + doctor.UserID.String() + "/approve"},
		{"admin ke platform", admin, http.MethodGet, "/api/v1/platform/hospitals"},
		{"admin ke sistem", admin, http.MethodGet, "/api/v1/platform/system"},
		{"admin ke pengguna RS lain", admin, http.MethodGet, "/api/v1/platform/hospitals/" + doctor.ClientID.String() + "/users"},
		{"token widget ke admin", widget, http.MethodGet, "/api/v1/admin/users"},
		{"dokter ke permintaan reset", doctor, http.MethodGet, "/api/v1/admin/users/password-reset-requests"},
		{"dokter menyetujui reset", doctor, http.MethodPost, "/api/v1/admin/users/password-reset-requests/" + doctor.UserID.String() + "/approve"},
		{"dokter membuka kunci akun", doctor, http.MethodPost, "/api/v1/admin/users/" + doctor.UserID.String() + "/unlock"},
		{"dokter ke detail pengguna", doctor, http.MethodGet, "/api/v1/admin/users/" + doctor.UserID.String()},
		{"admin ke permintaan reset RS lain", admin, http.MethodGet, "/api/v1/platform/hospitals/" + doctor.ClientID.String() + "/users/password-reset-requests"},
		{"kunci API ke profil", apiKey, http.MethodGet, "/api/v1/me"},
		{"kunci API ke review", apiKey, http.MethodGet, "/api/v1/sessions/" + doctor.UserID.String() + "/review"},
		{"kunci API ke antrean", apiKey, http.MethodGet, "/api/v1/queue"},
		{"kunci API ke admin", apiKey, http.MethodGet, "/api/v1/admin/integration"},
		{"dokter ke widget-token", doctor, http.MethodPost, "/api/v1/sessions/" + doctor.UserID.String() + "/widget-token"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := testutil.DoJSON(t, routerFor(c.p), c.method, c.path, map[string]any{})
			assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		})
	}
}
