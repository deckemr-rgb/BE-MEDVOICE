package tenant

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/response"
)

type Handler struct {
	svc Service
}

func NewHandler(svc Service) *Handler {
	return &Handler{svc: svc}
}

func actorOf(c *gin.Context) (auditlog.Actor, middleware.Principal) {
	p, _ := middleware.PrincipalFrom(c)
	return auditlog.Actor{Type: auditlog.ActorUser, ID: p.UserID.String(), ClientID: p.ClientID, IP: p.IP}, p
}

func bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		response.Error(c, apperror.Invalid("VALIDATION_ERROR", err.Error()))
		return false
	}
	return true
}

// Integration godoc
//
//	@Summary	Status integrasi SIMRS RS ini
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=IntegrationResponse}
//	@Router		/api/v1/admin/integration [get]
func (h *Handler) Integration(c *gin.Context) {
	_, p := actorOf(c)
	out, err := h.svc.Integration(c.Request.Context(), p.ClientID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// SetWebhook godoc
//
//	@Summary	Atur URL webhook
//	@Tags		admin
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		body	body		WebhookRequest	true	"URL (kosong = matikan)"
//	@Success	200		{object}	response.Envelope{data=WebhookResponse}
//	@Router		/api/v1/admin/integration/webhook [put]
func (h *Handler) SetWebhook(c *gin.Context) {
	var req WebhookRequest
	if !bindJSON(c, &req) {
		return
	}
	by, _ := actorOf(c)
	out, err := h.svc.SetWebhook(c.Request.Context(), by, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// WebhookSecret godoc
//
//	@Summary		Rahasia penanda-tangan webhook
//	@Description	Melihat rahasia dicatat di audit. Verifikasi: HMAC-SHA256(rahasia, "<X-MedVoice-Timestamp>.<body>") == X-MedVoice-Signature.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=WebhookSecretResponse}
//	@Router			/api/v1/admin/integration/webhook-secret [get]
func (h *Handler) WebhookSecret(c *gin.Context) {
	by, _ := actorOf(c)
	out, err := h.svc.WebhookSecret(c.Request.Context(), by)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// CreateKey godoc
//
//	@Summary		Buat kunci API
//	@Description	Kunci utuh hanya muncul SEKALI di respons ini.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		KeyRequest	true	"Label"
//	@Success		201		{object}	response.Envelope{data=KeyCreatedResponse}
//	@Router			/api/v1/admin/integration/keys [post]
func (h *Handler) CreateKey(c *gin.Context) {
	var req KeyRequest
	if !bindJSON(c, &req) {
		return
	}
	by, _ := actorOf(c)
	out, err := h.svc.CreateKey(c.Request.Context(), by, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusCreated, out)
}

// RevokeKey godoc
//
//	@Summary	Cabut kunci API
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		prefix	path		string	true	"awalan kunci"
//	@Success	200		{object}	response.Envelope{data=map[string]bool}
//	@Failure	404		{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/admin/integration/keys/{prefix}/revoke [post]
func (h *Handler) RevokeKey(c *gin.Context) {
	by, _ := actorOf(c)
	if err := h.svc.RevokeKey(c.Request.Context(), by, c.Param("prefix")); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}

// SetAdapter godoc
//
//	@Summary	Pilih adapter SIMRS
//	@Tags		admin
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		body	body		AdapterRequest	true	"Nama adapter (lihat daftar di GET integration)"
//	@Success	200		{object}	response.Envelope{data=map[string]bool}
//	@Router		/api/v1/admin/integration/adapter [put]
func (h *Handler) SetAdapter(c *gin.Context) {
	var req AdapterRequest
	if !bindJSON(c, &req) {
		return
	}
	by, _ := actorOf(c)
	if err := h.svc.SetAdapter(c.Request.Context(), by, req); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}

// SetOrigins godoc
//
//	@Summary	Atur origin (CORS) RS
//	@Tags		admin
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		body	body		OriginsRequest	true	"Daftar origin skema://host[:port], maks 10"
//	@Success	200		{object}	response.Envelope{data=OriginsResponse}
//	@Router		/api/v1/admin/integration/origins [put]
func (h *Handler) SetOrigins(c *gin.Context) {
	var req OriginsRequest
	if !bindJSON(c, &req) {
		return
	}
	by, _ := actorOf(c)
	out, err := h.svc.SetOrigins(c.Request.Context(), by, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// Test godoc
//
//	@Summary		Uji sambungan SIMRS
//	@Description	Membaca antrean lewat adapter aktif; tidak menulis apa pun. Hasil disimpan dan tampil di GET integration.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=TestResponse}
//	@Router			/api/v1/admin/integration/test [post]
func (h *Handler) Test(c *gin.Context) {
	by, p := actorOf(c)
	out, err := h.svc.TestIntegration(c.Request.Context(), by, p.SimrsUserID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// Settings godoc
//
//	@Summary		Pengaturan RS
//	@Description	Hal teknis server (STT/LLM, GPU, terminologi) sengaja tidak di sini: lihat /platform/system.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=SettingsResponse}
//	@Router			/api/v1/admin/settings [get]
func (h *Handler) Settings(c *gin.Context) {
	_, p := actorOf(c)
	out, err := h.svc.Settings(c.Request.Context(), p.ClientID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// SetPrivacy godoc
//
//	@Summary		Atur retensi transkrip dan teks persetujuan
//	@Description	Mengubah retensi juga menghitung ulang masa simpan transkrip yang sudah ada. reset_retention=true kembali ke bawaan server.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		PrivacyRequest	true	"Pengaturan"
//	@Success		200		{object}	response.Envelope{data=PrivacyResponse}
//	@Router			/api/v1/admin/settings/privacy [put]
func (h *Handler) SetPrivacy(c *gin.Context) {
	var req PrivacyRequest
	if !bindJSON(c, &req) {
		return
	}
	by, _ := actorOf(c)
	out, err := h.svc.SetPrivacy(c.Request.Context(), by, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// SetSecurity godoc
//
//	@Summary		Atur masa sesi login
//	@Description	session_minutes tidak dikirim = bawaan server. Berlaku pada login berikutnya.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		SecurityRequest	true	"Pengaturan"
//	@Success		200		{object}	response.Envelope{data=map[string]bool}
//	@Router			/api/v1/admin/settings/security [put]
func (h *Handler) SetSecurity(c *gin.Context) {
	var req SecurityRequest
	if !bindJSON(c, &req) {
		return
	}
	by, _ := actorOf(c)
	if err := h.svc.SetSecurity(c.Request.Context(), by, req); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}

// Purge godoc
//
//	@Summary	Hapus transkrip RS ini yang lewat masa retensi
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=PurgeResponse}
//	@Router		/api/v1/admin/settings/purge [post]
func (h *Handler) Purge(c *gin.Context) {
	by, _ := actorOf(c)
	out, err := h.svc.Purge(c.Request.Context(), by)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// ListHospitals godoc
//
//	@Summary	Daftar rumah sakit (superadmin)
//	@Tags		platform
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=HospitalListResponse}
//	@Router		/api/v1/platform/hospitals [get]
func (h *Handler) ListHospitals(c *gin.Context) {
	items, err := h.svc.ListHospitals(c.Request.Context())
	if err != nil {
		response.Error(c, err)
		return
	}
	if items == nil {
		items = []HospitalResponse{}
	}
	response.JSON(c, http.StatusOK, HospitalListResponse{Items: items})
}

// CreateHospital godoc
//
//	@Summary		Buat rumah sakit beserta admin pertamanya
//	@Description	RS dan admin dibuat dalam satu transaksi. Kata sandi admin kosong dibuat acak dan ditampilkan SEKALI.
//	@Tags			platform
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		HospitalRequest	true	"RS"
//	@Success		201		{object}	response.Envelope{data=HospitalCreatedResponse}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/platform/hospitals [post]
func (h *Handler) CreateHospital(c *gin.Context) {
	var req HospitalRequest
	if !bindJSON(c, &req) {
		return
	}
	by, _ := actorOf(c)
	out, err := h.svc.CreateHospital(c.Request.Context(), by, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusCreated, out)
}

// UpdateHospital godoc
//
//	@Summary	Ubah status/batas rumah sakit
//	@Tags		platform
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		hid		path		string			true	"ID RS (UUID)"
//	@Param		body	body		HospitalPatch	true	"Perubahan"
//	@Success	200		{object}	response.Envelope{data=map[string]bool}
//	@Failure	404		{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/platform/hospitals/{hid} [put]
func (h *Handler) UpdateHospital(c *gin.Context) {
	id, err := uuid.Parse(c.Param("hid"))
	if err != nil {
		response.Error(c, ErrHospitalNotFound)
		return
	}
	var req HospitalPatch
	if !bindJSON(c, &req) {
		return
	}
	by, _ := actorOf(c)
	if err := h.svc.UpdateHospital(c.Request.Context(), by, id, req); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}

// System godoc
//
//	@Summary	Status teknis server (superadmin)
//	@Tags		platform
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=SystemResponse}
//	@Router		/api/v1/platform/system [get]
func (h *Handler) System(c *gin.Context) {
	out, err := h.svc.System(c.Request.Context())
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}
