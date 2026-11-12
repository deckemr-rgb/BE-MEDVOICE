package audit

import (
	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/middleware"
)

// RegisterRoutes mendaftarkan endpoint audit. authed harus sudah memakai middleware.Authenticate.
func RegisterRoutes(authed *gin.RouterGroup, h *Handler) {
	authed.GET("/sessions/:id/audit", middleware.RequirePermission(middleware.PermSessionRead), h.BySession)

	audit := middleware.RequirePermission(middleware.PermAuditRead)
	authed.GET("/admin/audit", audit, h.List)
	authed.GET("/admin/audit.csv", audit, h.CSV)
	authed.GET("/admin/integration/webhook-log", middleware.RequirePermission(middleware.PermIntegrationManage), h.WebhookLog)
}
