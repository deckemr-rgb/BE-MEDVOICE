// Package response menyeragamkan bentuk respons JSON API.
package response

import (
	"log/slog"

	"github.com/gin-gonic/gin"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/middleware"
)

// Envelope adalah bentuk standar semua respons API.
type Envelope struct {
	Data  any        `json:"data,omitempty"`
	Meta  *Meta      `json:"meta,omitempty"`
	Error *ErrorBody `json:"error,omitempty"`
}

type Meta struct {
	Limit  int   `json:"limit" example:"20"`
	Offset int   `json:"offset" example:"0"`
	Total  int64 `json:"total" example:"125"`
}

type ErrorBody struct {
	Code      string `json:"code" example:"SESSION_NOT_FOUND"`
	Message   string `json:"message" example:"sesi tidak ditemukan"`
	RequestID string `json:"request_id,omitempty" example:"0192b3a4-5c6d-7e8f-9a0b-1c2d3e4f5a6b"`
	Details   any    `json:"details,omitempty"`
}

func JSON(c *gin.Context, status int, data any) {
	c.JSON(status, Envelope{Data: data})
}

func Paginated(c *gin.Context, status int, data any, meta Meta) {
	c.JSON(status, Envelope{Data: data, Meta: &meta})
}

// Error memetakan error ke status HTTP. Detail error internal hanya masuk log, tidak ke klien.
func Error(c *gin.Context, err error) {
	appErr := apperror.From(err)
	status := apperror.HTTPStatus(appErr.Kind)
	requestID := middleware.GetRequestID(c)

	if status >= 500 && appErr.Kind != apperror.KindUnavailable && appErr.Kind != apperror.KindBadGateway {
		slog.ErrorContext(c.Request.Context(), "request gagal", "request_id", requestID, "code", appErr.Code, "error", err)
	}

	c.AbortWithStatusJSON(status, Envelope{Error: &ErrorBody{
		Code:      appErr.Code,
		Message:   appErr.Message,
		RequestID: requestID,
		Details:   appErr.Details,
	}})
}
