package audit

import (
	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/middleware"
)

// RegisterRoutes mendaftarkan endpoint audit. authed harus sudah memakai middleware.Authenticate.
func RegisterRoutes(authed *gin.RouterGroup, h *Handler) {
	authed.GET("/sessions/:id/audit", middleware.RequireClinical(), h.BySession)

	admin := authed.Group("/admin", middleware.RequireRole(middleware.RoleAdmin, middleware.RoleSuperadmin))
	admin.GET("/audit", h.List)
	admin.GET("/audit.csv", h.CSV)
	admin.GET("/integration/webhook-log", h.WebhookLog)
}
