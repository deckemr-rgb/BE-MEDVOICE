package auth

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/apperror"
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
//	@Description	(session_minutes) atau bawaan server. Dibatasi per IP (LOGIN_RATE_PER_MIN).
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		LoginRequest	true	"Kredensial"
//	@Success		200		{object}	response.Envelope{data=TokenResponse}
//	@Failure		401		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		429		{object}	response.Envelope{error=response.ErrorBody}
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
