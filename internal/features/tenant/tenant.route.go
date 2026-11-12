package tenant

import (
	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/middleware"
)

// RegisterRoutes mendaftarkan endpoint admin RS dan platform. authed harus sudah memakai middleware.Authenticate.
// Tiap kelompok memeriksa izinnya sendiri (integration:manage, settings:manage, hospital:manage, system:read).
func RegisterRoutes(authed *gin.RouterGroup, h *Handler) {
	integration := authed.Group("/admin/integration", middleware.RequirePermission(middleware.PermIntegrationManage))
	integration.GET("", h.Integration)
	integration.PUT("/webhook", h.SetWebhook)
	integration.GET("/webhook-secret", h.WebhookSecret)
	integration.POST("/keys", h.CreateKey)
	integration.POST("/keys/:prefix/revoke", h.RevokeKey)
	integration.PUT("/adapter", h.SetAdapter)
	integration.PUT("/origins", h.SetOrigins)
	integration.POST("/test", h.Test)

	settings := authed.Group("/admin/settings", middleware.RequirePermission(middleware.PermSettingsManage))
	settings.GET("", h.Settings)
	settings.PUT("/privacy", h.SetPrivacy)
	settings.PUT("/security", h.SetSecurity)
	settings.POST("/purge", h.Purge)

	platform := authed.Group("/platform", middleware.RequirePermission(middleware.PermHospitalManage))
	platform.GET("/hospitals", h.ListHospitals)
	platform.POST("/hospitals", h.CreateHospital)
	platform.PUT("/hospitals/:hid", h.UpdateHospital) // :hid, konsisten dengan /platform/hospitals/:hid/users (fitur users)
	authed.GET("/platform/system", middleware.RequirePermission(middleware.PermSystemRead), h.System)
}
