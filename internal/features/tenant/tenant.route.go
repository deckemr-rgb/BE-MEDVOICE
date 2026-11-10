package tenant

import (
	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/middleware"
)

// RegisterRoutes mendaftarkan endpoint admin RS dan platform. authed harus sudah memakai middleware.Authenticate.
func RegisterRoutes(authed *gin.RouterGroup, h *Handler) {
	admin := authed.Group("/admin", middleware.RequireRole(middleware.RoleAdmin, middleware.RoleSuperadmin))
	admin.GET("/integration", h.Integration)
	admin.PUT("/integration/webhook", h.SetWebhook)
	admin.GET("/integration/webhook-secret", h.WebhookSecret)
	admin.POST("/integration/keys", h.CreateKey)
	admin.POST("/integration/keys/:prefix/revoke", h.RevokeKey)
	admin.PUT("/integration/adapter", h.SetAdapter)
	admin.PUT("/integration/origins", h.SetOrigins)
	admin.POST("/integration/test", h.Test)
	admin.GET("/settings", h.Settings)
	admin.PUT("/settings/privacy", h.SetPrivacy)
	admin.PUT("/settings/security", h.SetSecurity)
	admin.POST("/settings/purge", h.Purge)

	platform := authed.Group("/platform", middleware.RequireRole(middleware.RoleSuperadmin))
	platform.GET("/hospitals", h.ListHospitals)
	platform.POST("/hospitals", h.CreateHospital)
	platform.PUT("/hospitals/:hid", h.UpdateHospital) // :hid, konsisten dengan /platform/hospitals/:hid/users (fitur users)
	platform.GET("/system", h.System)
}
