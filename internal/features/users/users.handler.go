package users

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/identity"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/response"
)

type Handler struct {
	svc Service
}

func NewHandler(svc Service) *Handler {
	return &Handler{svc: svc}
}

func actorOf(p middleware.Principal) auditlog.Actor {
	return auditlog.Actor{Type: auditlog.ActorUser, ID: p.UserID.String(), ClientID: p.ClientID, IP: p.IP}
}

// targetClient: RS sasaran = RS si pelaku (/admin/users) atau :hid (/platform/hospitals/:hid/users, diperiksa ada).
func (h *Handler) targetClient(c *gin.Context) (uuid.UUID, bool) {
	p, _ := middleware.PrincipalFrom(c)
	hid := c.Param("hid")
	if hid == "" {
		return p.ClientID, true
	}
	id, err := uuid.Parse(hid)
	if err != nil {
		response.Error(c, ErrHospitalNotFound)
		return uuid.Nil, false
	}
	if err := h.svc.EnsureHospital(c.Request.Context(), id); err != nil {
		response.Error(c, err)
		return uuid.Nil, false
	}
	return id, true
}

func userParam(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.Error(c, identity.ErrUserNotFound)
		return uuid.Nil, false
	}
	return id, true
}

func bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		response.Error(c, apperror.Invalid("VALIDATION_ERROR", err.Error()))
		return false
	}
	return true
}

// List godoc
//
//	@Summary		Daftar pengguna RS
//	@Description	Admin RS: pengguna RS-nya sendiri. Superadmin lewat /platform/hospitals/{hid}/users: RS mana pun.
//	@Tags			users
//	@Produce		json
//	@Security		BearerAuth
//	@Param			q	query		string	false	"cari nama/email/NIP/username"
//	@Success		200	{object}	response.Envelope{data=ListResponse}
//	@Router			/api/v1/admin/users [get]
func (h *Handler) List(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.List(c.Request.Context(), cid, p.UserID, c.Query("q"))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// Create godoc
//
//	@Summary		Buat pengguna
//	@Description	Kata sandi kosong dibuat acak dan ditampilkan SEKALI di respons. Login memakai email atau NIP (salah satu wajib).
//	@Description	Pengguna wajib mengganti kata sandi itu saat login pertama (must_change_password).
//	@Tags			users
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateRequest	true	"Pengguna"
//	@Success		201		{object}	response.Envelope{data=CreatedResponse}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/users [post]
func (h *Handler) Create(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	var req CreateRequest
	if !bindJSON(c, &req) {
		return
	}
	if !h.grantable(c, cid, req.Role) { // tidak boleh memberi peran dengan izin administratif di atas miliknya
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.Create(c.Request.Context(), actorOf(p), cid, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusCreated, out)
}

// Update godoc
//
//	@Summary		Ubah pengguna
//	@Description	Hanya field yang dikirim yang berubah. Tidak dapat menonaktifkan/mengubah peran diri sendiri; pengelola aktif terakhir tidak dapat diturunkan.
//	@Tags			users
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string			true	"ID pengguna (UUID)"
//	@Param			body	body		UpdateRequest	true	"Perubahan"
//	@Success		200		{object}	response.Envelope{data=map[string]bool}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/users/{id} [put]
func (h *Handler) Update(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	uid, ok := userParam(c)
	if !ok {
		return
	}
	var req UpdateRequest
	if !bindJSON(c, &req) {
		return
	}
	if req.Role != nil && !h.grantable(c, cid, *req.Role) {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	if err := h.svc.Update(c.Request.Context(), actorOf(p), cid, uid, req); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}

// ResetPassword godoc
//
//	@Summary		Atur ulang kata sandi pengguna
//	@Description	Kata sandi kosong dibuat acak dan ditampilkan SEKALI. Kata sandi sendiri diganti lewat POST /me/password.
//	@Description	Semua sesi login pengguna berakhir, kunci akun dibuka, permintaan lupa kata sandi yang tertunda dituntaskan,
//	@Description	dan pengguna wajib mengganti kata sandi saat login berikutnya.
//	@Tags			users
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string			true	"ID pengguna (UUID)"
//	@Param			body	body		ResetRequest	true	"Kata sandi baru (opsional)"
//	@Success		200		{object}	response.Envelope{data=ResetResponse}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/users/{id}/reset-password [post]
func (h *Handler) ResetPassword(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	uid, ok := userParam(c)
	if !ok {
		return
	}
	var req ResetRequest
	if !bindJSON(c, &req) {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.ResetPassword(c.Request.Context(), actorOf(p), cid, uid, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// Me godoc
//
//	@Summary	Profil pengguna yang sedang login
//	@Tags		users
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=MeResponse}
//	@Router		/api/v1/me [get]
func (h *Handler) Me(c *gin.Context) {
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.Me(c.Request.Context(), p.UserID, p.IsScoped(), p.Permissions)
	if err != nil {
		response.Error(c, err)
		return
	}
	if p.ActingInHospital {
		out.ActingHospital = p.ClientName
	}
	response.JSON(c, http.StatusOK, out)
}

// ChangePassword godoc
//
//	@Summary		Ganti kata sandi sendiri
//	@Description	Wajib kata sandi saat ini. Token widget ditolak. Dibatasi 5 percobaan per menit. Setelah berhasil, SEMUA token
//	@Description	login pengguna (termasuk yang dipakai request ini) tidak berlaku lagi: login ulang dengan kata sandi baru.
//	@Tags			users
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		ChangePasswordRequest	true	"Kata sandi lama dan baru"
//	@Success		200		{object}	response.Envelope{data=map[string]bool}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/me/password [post]
func (h *Handler) ChangePassword(c *gin.Context) {
	p, _ := middleware.PrincipalFrom(c)
	if p.IsScoped() {
		response.Error(c, ErrScopedToken)
		return
	}
	var req ChangePasswordRequest
	if !bindJSON(c, &req) {
		return
	}
	if err := h.svc.ChangePassword(c.Request.Context(), actorOf(p), p.UserID, req); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}
