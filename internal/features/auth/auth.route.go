package auth

import "github.com/gin-gonic/gin"

// RegisterRoutes mendaftarkan endpoint autentikasi pada grup publik (tanpa Authenticate).
func RegisterRoutes(public *gin.RouterGroup, h *Handler) {
	public.POST("/auth/login", h.Login)
}
