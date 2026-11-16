package auth

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/response"
)

type Handler struct {
	svc Service
}

func NewHandler(svc Service) *Handler {
	return &Handler{svc: svc}
}

// Login godoc
//
//	@Summary		Login pengguna
//	@Description	Menukar email/NIP/username + kata sandi dengan token akses (JWT). Masa berlaku mengikuti pengaturan RS
//	@Description	(session_minutes) atau bawaan server. Dibatasi per IP (LOGIN_RATE_PER_MIN). Setelah gagal berturut-turut
//	@Description	(LOGIN_MAX_FAILURES) akun dikunci sementara: 429 AUTH_ACCOUNT_LOCKED sampai masa kunci habis atau admin
//	@Description	mereset kata sandi. `must_change_password` true = kata sandi sementara wajib diganti dulu.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		LoginRequest	true	"Kredensial"
//	@Success		200		{object}	response.Envelope{data=TokenResponse}
//	@Failure		401		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		429		{object}	response.Envelope{error=response.ErrorBody}	"RATE_LIMITED atau AUTH_ACCOUNT_LOCKED"
//	@Router			/api/v1/auth/login [post]
func (h *Handler) Login(c *gin.Context) {
	var req LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, apperror.Invalid("VALIDATION_ERROR", err.Error()))
		return
	}
	res, err := h.svc.Login(c.Request.Context(), req, c.ClientIP())
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, res)
}

// Refresh godoc
//
//	@Summary		Perpanjang sesi login
//	@Description	Menukar token login yang MASIH berlaku dengan token baru bermasa berlaku penuh, lalu mencabut token lama.
//	@Description	Dipanggil frontend di latar belakang selama pengguna aktif, supaya ia tidak terlempar keluar di tengah
//	@Description	kerja. Sesi tetap berakhir setelah SESSION_MAX_AGE sejak kata sandi dimasukkan (401 AUTH_SESSION_EXPIRED),
//	@Description	dan pengguna yang diam sampai tokennya kedaluwarsa harus login lagi. Token widget tidak bisa diperpanjang.
//	@Tags			auth
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=TokenResponse}
//	@Failure		401	{object}	response.Envelope{error=response.ErrorBody}	"UNAUTHENTICATED atau AUTH_SESSION_EXPIRED"
//	@Failure		403	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/auth/refresh [post]
func (h *Handler) Refresh(c *gin.Context) {
	p, _ := middleware.PrincipalFrom(c)
	res, err := h.svc.Refresh(c.Request.Context(), p)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, res)
}

// Logout godoc
//
//	@Summary		Logout
//	@Description	Mencabut token yang dipakai request ini; setelah itu token tersebut ditolak (401). Token lain milik
//	@Description	pengguna yang sama (perangkat lain) tetap berlaku.
//	@Tags			auth
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=map[string]bool}
//	@Failure		401	{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		403	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/auth/logout [post]
func (h *Handler) Logout(c *gin.Context) {
	p, _ := middleware.PrincipalFrom(c)
	if err := h.svc.Logout(c.Request.Context(), p); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}
