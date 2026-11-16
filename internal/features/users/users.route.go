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

	// Pengelola pengguna (izin user:manage): pengguna client-nya sendiri. Superadmin memakainya untuk akun platform.
	admin := authed.Group("/admin/users", middleware.RequirePermission(middleware.PermUserManage))
	admin.GET("", h.List)
	admin.POST("", h.Create)
	// Didaftarkan berdampingan dengan "/:id": segmen statis ini menang atas parameter.
	admin.GET("/password-reset-requests", h.ListResetRequests)
	admin.POST("/password-reset-requests/:rid/approve", h.ApproveResetRequest)
	admin.POST("/password-reset-requests/:rid/reject", h.RejectResetRequest)
	admin.GET("/:id", h.Get)
	admin.PUT("/:id", h.Update)
	admin.DELETE("/:id", h.Delete)
	admin.POST("/:id/reset-password", h.ResetPassword)
	admin.POST("/:id/unlock", h.Unlock)

	// Peran dan izin rumah sakit (lihat users.roles.go). Daftar peran boleh dibaca siapa pun yang mengelola pengguna
	// (untuk memilih peran); mengubahnya butuh role:manage.
	authed.GET("/admin/roles", middleware.RequirePermission(middleware.PermUserManage), h.ListRoles)
	roles := authed.Group("/admin/roles", middleware.RequirePermission(middleware.PermRoleManage))
	roles.POST("", h.CreateRole)
	roles.PUT("/:code", h.UpdateRole)
	roles.DELETE("/:code", h.DeleteRole)

	// Pengelola platform (izin hospital:manage): pengguna RS mana pun; aturan keamanannya sama persis (lihat users.platform.go).
	platform := authed.Group("/platform/hospitals/:hid/users", middleware.RequirePermission(middleware.PermHospitalManage))
	platform.GET("", h.PlatformList)
	platform.POST("", h.PlatformCreate)
	platform.GET("/password-reset-requests", h.PlatformListResetRequests)
	platform.POST("/password-reset-requests/:rid/approve", h.PlatformApproveResetRequest)
	platform.POST("/password-reset-requests/:rid/reject", h.PlatformRejectResetRequest)
	platform.GET("/:id", h.PlatformGet)
	platform.PUT("/:id", h.PlatformUpdate)
	platform.DELETE("/:id", h.PlatformDelete)
	platform.POST("/:id/reset-password", h.PlatformResetPassword)
	platform.POST("/:id/unlock", h.PlatformUnlock)

	// Pengelola platform juga boleh melihat dan mengelola peran RS mana pun.
	proles := authed.Group("/platform/hospitals/:hid/roles", middleware.RequirePermission(middleware.PermHospitalManage))
	proles.GET("", h.PlatformListRoles)
	proles.POST("", h.PlatformCreateRole)
	proles.PUT("/:code", h.PlatformUpdateRole)
	proles.DELETE("/:code", h.PlatformDeleteRole)
}
