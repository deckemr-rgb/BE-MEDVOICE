package consult

import (
	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/middleware"
)

// RegisterRoutes mendaftarkan endpoint sesi. authed harus sudah memakai middleware.Authenticate (kunci API atau pengguna).
func RegisterRoutes(authed *gin.RouterGroup, h *Handler) {
	user := middleware.RequireUser()
	admin := authed.Group("/admin/integration", middleware.RequireRole(middleware.RoleAdmin, middleware.RoleSuperadmin))
	admin.GET("/submissions", h.ListSubmissions)
	admin.POST("/submissions/:id/retry", h.RetrySubmission)

	// Data klinis: superadmin (pengelola platform) ditolak; ia tidak punya akses data pasien.
	authed = authed.Group("", middleware.RequireClinical())
	authed.POST("/sessions", h.Create)
	authed.GET("/sessions", user, h.ListSessions)
	authed.GET("/sessions/:id", h.Get)
	authed.GET("/jobs/:id", h.GetJob)
	authed.POST("/sessions/:id/audio", h.UploadAudio)
	authed.POST("/sessions/:id/finish", h.Finish)
	authed.GET("/sessions/:id/review", user, h.Review)
	authed.PUT("/sessions/:id/soap", user, h.SaveSOAP)
	authed.POST("/sessions/:id/approve", user, h.Approve)
	authed.PUT("/sessions/:id/codes/:suggestionId", user, h.SetCode)
	authed.POST("/sessions/:id/submit", h.Submit)
	authed.POST("/sessions/:id/widget-token", middleware.RequireAPIKey(), h.WidgetToken)
	authed.POST("/sessions/:id/warmup", h.Warmup)
	authed.POST("/sessions/:id/live", user, h.LiveChunk)
	authed.GET("/terminology/:system/search", h.SearchCodes)
	authed.GET("/queue", user, h.Queue)
}

// RegisterLiveRoutes mendaftarkan WebSocket pratinjau pada grup TANPA Authenticate: autentikasi lewat pesan pertama.
func RegisterLiveRoutes(public *gin.RouterGroup, h *LiveHandler) {
	public.GET("/sessions/:id/live/ws", h.Stream)
}
