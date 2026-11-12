package visits

import (
	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/middleware"
)

// RegisterRoutes mendaftarkan endpoint unit dan antrean. authed harus sudah memakai middleware.Authenticate.
// Pengelolaan lewat UI hanya untuk admin RS (superadmin tidak punya akses data pasien); sinkronisasi hanya kunci API.
func RegisterRoutes(authed *gin.RouterGroup, h *Handler) {
	admin := authed.Group("/admin", middleware.RequireRole(middleware.RoleAdmin))
	admin.GET("/units", h.ListUnits)
	admin.POST("/units", h.CreateUnit)
	admin.PUT("/units/:id", h.UpdateUnit)
	admin.GET("/visits", h.ListEntries)
	admin.POST("/visits", h.CreateEntry)
	admin.PUT("/visits/:id", h.UpdateEntry)

	authed.POST("/visits/sync", middleware.RequireAPIKey(), h.Sync)
}
