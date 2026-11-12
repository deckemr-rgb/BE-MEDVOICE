package users

import (
	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/middleware"
)

// RegisterRoutes mendaftarkan endpoint pengguna.
//
//   - public: grup tanpa autentikasi; hanya pengajuan "lupa kata sandi" dari halaman login. Jalurnya ikut /auth
//     karena itu yang dilihat pengguna, sedangkan pemiliknya tetap fitur users (pemilik skema account).
//   - authed: grup yang sudah memakai middleware.Authenticate.
func RegisterRoutes(public, authed *gin.RouterGroup, h *Handler) {
	public.POST("/auth/password-reset-requests", h.RequestPasswordReset)

	me := authed.Group("/me", middleware.RequireUser())
	me.GET("", h.Me)
	me.POST("/password", h.ChangePassword)

	// Admin RS (atau superadmin di client platform-nya): pengguna client-nya sendiri.
	admin := authed.Group("/admin/users", middleware.RequireRole(middleware.RoleAdmin, middleware.RoleSuperadmin))
	admin.GET("", h.List)
	admin.POST("", h.Create)
	// Didaftarkan berdampingan dengan "/:id": segmen statis ini menang atas parameter.
	admin.GET("/password-reset-requests", h.ListResetRequests)
	admin.POST("/password-reset-requests/:rid/approve", h.ApproveResetRequest)
	admin.POST("/password-reset-requests/:rid/reject", h.RejectResetRequest)
	admin.GET("/:id", h.Get)
	admin.PUT("/:id", h.Update)
	admin.POST("/:id/reset-password", h.ResetPassword)
	admin.POST("/:id/unlock", h.Unlock)

	// Superadmin: pengguna RS mana pun; aturan keamanannya sama persis (lihat users.platform.go).
	platform := authed.Group("/platform/hospitals/:hid/users", middleware.RequireRole(middleware.RoleSuperadmin))
	platform.GET("", h.PlatformList)
	platform.POST("", h.PlatformCreate)
	platform.GET("/password-reset-requests", h.PlatformListResetRequests)
	platform.POST("/password-reset-requests/:rid/approve", h.PlatformApproveResetRequest)
	platform.POST("/password-reset-requests/:rid/reject", h.PlatformRejectResetRequest)
	platform.GET("/:id", h.PlatformGet)
	platform.PUT("/:id", h.PlatformUpdate)
	platform.POST("/:id/reset-password", h.PlatformResetPassword)
	platform.POST("/:id/unlock", h.PlatformUnlock)
}
