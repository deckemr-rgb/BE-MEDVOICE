package health

import "github.com/gin-gonic/gin"

// RegisterRoutes memasang probe di root (bukan /api/v1) untuk Docker/Kubernetes/load balancer.
func RegisterRoutes(r gin.IRoutes, h *Handler) {
	r.GET("/healthz", h.Live)
	r.GET("/readyz", h.Ready)
}
