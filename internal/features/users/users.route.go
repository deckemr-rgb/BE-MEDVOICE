package users

import (
	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/middleware"
)

// RegisterRoutes mendaftarkan endpoint pengguna. authed harus sudah memakai middleware.Authenticate.
func RegisterRoutes(authed *gin.RouterGroup, h *Handler) {
	me := authed.Group("/me", middleware.RequireUser())
	me.GET("", h.Me)
	me.POST("/password", h.ChangePassword)

	// Admin RS (atau superadmin di client platform-nya): pengguna client-nya sendiri.
	admin := authed.Group("/admin/users", middleware.RequireRole(middleware.RoleAdmin, middleware.RoleSuperadmin))
	admin.GET("", h.List)
	admin.POST("", h.Create)
	admin.PUT("/:id", h.Update)
	admin.POST("/:id/reset-password", h.ResetPassword)

	// Superadmin: pengguna RS mana pun; aturan keamanannya sama persis.
	platform := authed.Group("/platform/hospitals/:hid/users", middleware.RequireRole(middleware.RoleSuperadmin))
	platform.GET("", h.List)
	platform.POST("", h.Create)
	platform.PUT("/:id", h.Update)
	platform.POST("/:id/reset-password", h.ResetPassword)
}
