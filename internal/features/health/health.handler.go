// Package health menyediakan liveness dan readiness probe.
package health

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// Checker adalah dependensi yang diperiksa oleh readiness probe.
type Checker interface {
	Ping(ctx context.Context) error
}

type Handler struct {
	required map[string]Checker // gagal -> 503 (mis. postgres)
	optional map[string]Checker // hanya dilaporkan (STT, LLM): UI tetap bisa dipakai tanpa pratinjau/AI
}

func NewHandler(required, optional map[string]Checker) *Handler {
	return &Handler{required: required, optional: optional}
}

type StatusResponse struct {
	Status string            `json:"status" example:"ok"`
	Checks map[string]string `json:"checks,omitempty"`
}

// Live godoc
//
//	@Summary	Liveness probe
//	@Tags		health
//	@Produce	json
//	@Success	200	{object}	StatusResponse
//	@Router		/healthz [get]
func (h *Handler) Live(c *gin.Context) {
	c.JSON(http.StatusOK, StatusResponse{Status: "ok"})
}

// Ready godoc
//
//	@Summary		Readiness probe
//	@Description	Memeriksa PostgreSQL (wajib) serta STT dan LLM (hanya dilaporkan; tidak menggagalkan readiness).
//	@Tags			health
//	@Produce		json
//	@Success		200	{object}	StatusResponse
//	@Failure		503	{object}	StatusResponse
//	@Router			/readyz [get]
func (h *Handler) Ready(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()

	res := StatusResponse{Status: "ok", Checks: make(map[string]string, len(h.required)+len(h.optional))}
	status := http.StatusOK
	for name, chk := range h.required {
		if err := chk.Ping(ctx); err != nil {
			res.Checks[name] = "down"
			res.Status = "degraded"
			status = http.StatusServiceUnavailable
			continue
		}
		res.Checks[name] = "up"
	}
	for name, chk := range h.optional {
		if err := chk.Ping(ctx); err != nil {
			res.Checks[name] = "down"
			continue
		}
		res.Checks[name] = "up"
	}
	c.JSON(status, res)
}
