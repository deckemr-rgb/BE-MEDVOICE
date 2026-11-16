package auth

import (
	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/middleware"
)

// RegisterRoutes mendaftarkan login pada grup publik (tanpa Authenticate) dan logout pada grup yang sudah memakai
// middleware.Authenticate.
func RegisterRoutes(public, authed *gin.RouterGroup, h *Handler) {
	public.POST("/auth/login", h.Login)
	authed.POST("/auth/logout", middleware.RequireUser(), h.Logout)
	authed.POST("/auth/refresh", middleware.RequireUser(), h.Refresh)
}
