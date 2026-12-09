package consult

import (
	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/middleware"
)

// RegisterRoutes mendaftarkan endpoint sesi. authed harus sudah memakai middleware.Authenticate (kunci API atau pengguna).
//
// Tiap rute memeriksa izin. Kunci API memegang session:record, session:read, soap:submit (integrasi SIMRS); rute
// ber-`user` tetap hanya untuk pengguna yang login. Superadmin tidak punya izin klinis apa pun.
func RegisterRoutes(authed *gin.RouterGroup, h *Handler) {
	user := middleware.RequireUser()
	can := middleware.RequirePermission
	record, read := can(middleware.PermSessionRecord), can(middleware.PermSessionRead)
	edit := can(middleware.PermSOAPEdit)

	authed.POST("/sessions", record, h.Create)
	authed.GET("/sessions", user, read, h.ListSessions)
	authed.GET("/sessions/:id", read, h.Get)
	authed.GET("/jobs/:id", read, h.GetJob)
	authed.POST("/sessions/:id/audio", record, h.UploadAudio)
	authed.POST("/sessions/:id/finish", record, h.Finish)
	authed.GET("/sessions/:id/review", user, read, h.Review)
	authed.PUT("/sessions/:id/soap", user, edit, h.SaveSOAP)
	authed.POST("/sessions/:id/approve", user, can(middleware.PermSOAPApprove), h.Approve)
	authed.PUT("/sessions/:id/codes/:suggestionId", user, edit, h.SetCode)
	authed.POST("/sessions/:id/submit", can(middleware.PermSOAPSubmit), h.Submit)
	authed.POST("/sessions/:id/widget-token", middleware.RequireAPIKey(), h.WidgetToken)
	authed.POST("/sessions/:id/warmup", record, h.Warmup)
	authed.POST("/sessions/:id/live", user, record, h.LiveChunk)
	authed.GET("/terminology/:system/reference/:code", read, h.Reference)
	authed.GET("/terminology/:system/search", read, h.SearchCodes)
	authed.GET("/queue", user, can(middleware.PermQueueView), h.Queue)

	admin := authed.Group("/admin/integration", can(middleware.PermIntegrationManage))
	admin.GET("/submissions", h.ListSubmissions)
	admin.POST("/submissions/:id/retry", h.RetrySubmission)
}

// RegisterLiveRoutes mendaftarkan WebSocket pratinjau pada grup TANPA Authenticate: autentikasi lewat pesan pertama.
func RegisterLiveRoutes(public *gin.RouterGroup, h *LiveHandler) {
	public.GET("/sessions/:id/live/ws", h.Stream)
}
