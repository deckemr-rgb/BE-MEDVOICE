package audit

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/response"
)

type Handler struct {
	svc Service
}

func NewHandler(svc Service) *Handler {
	return &Handler{svc: svc}
}

// BySession godoc
//
//	@Summary		Jejak audit satu sesi
//	@Description	Kunci API melihat semua sesi RS-nya; pengguna hanya sesi miliknya. Sesi lain menjawab 404 (tidak membocorkan).
//	@Tags			audit
//	@Produce		json
//	@Security		BearerAuth
//	@Security		ApiKeyAuth
//	@Param			id	path		string	true	"ID sesi (UUID)"
//	@Success		200	{object}	response.Envelope{data=[]SessionEntryResponse}
//	@Failure		404	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions/{id}/audit [get]
func (h *Handler) BySession(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.Error(c, ErrSessionNotFound)
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.BySession(c.Request.Context(), SessionScope{SessionID: id, ClientID: p.ClientID, UserID: p.UserID, TokenSID: p.SessionScope})
	if err != nil {
		response.Error(c, err)
		return
	}
	if out == nil {
		out = []SessionEntryResponse{}
	}
	response.JSON(c, http.StatusOK, out)
}

// List godoc
//
//	@Summary		Log audit RS (admin)
//	@Description	Peran admin/superadmin. Hanya metadata: tidak pernah memuat isi transkrip, kata sandi, atau kunci.
//	@Tags			audit
//	@Produce		json
//	@Security		BearerAuth
//	@Param			group	query		string	false	"login | klinis | simrs | admin"
//	@Param			q		query		string	false	"cari aksi/pelaku/IP"
//	@Param			limit	query		int		false	"bawaan 50, maks 200"
//	@Param			offset	query		int		false	"bawaan 0"
//	@Success		200		{object}	response.Envelope{data=ListResponse}
//	@Router			/api/v1/admin/audit [get]
func (h *Handler) List(c *gin.Context) {
	p, _ := middleware.PrincipalFrom(c)
	total, items, err := h.svc.List(c.Request.Context(), Query{ClientID: p.ClientID, Group: c.Query("group"), Q: c.Query("q"),
		Limit: atoi(c.Query("limit")), Offset: atoi(c.Query("offset"))})
	if err != nil {
		response.Error(c, err)
		return
	}
	if items == nil {
		items = []ItemResponse{}
	}
	response.JSON(c, http.StatusOK, ListResponse{Total: total, Items: items})
}

// CSV godoc
//
//	@Summary	Ekspor log audit RS sebagai CSV
//	@Tags		audit
//	@Produce	text/csv
//	@Security	BearerAuth
//	@Param		group	query	string	false	"login | klinis | simrs | admin"
//	@Param		q		query	string	false	"cari"
//	@Success	200		{string}	string	"CSV"
//	@Router		/api/v1/admin/audit.csv [get]
func (h *Handler) CSV(c *gin.Context) {
	p, _ := middleware.PrincipalFrom(c)
	actor := auditlog.Actor{Type: auditlog.ActorUser, ID: p.UserID.String(), ClientID: p.ClientID, IP: p.IP}
	b, _, err := h.svc.CSV(c.Request.Context(), Query{ClientID: p.ClientID, Group: c.Query("group"), Q: c.Query("q")}, actor)
	if err != nil {
		response.Error(c, err)
		return
	}
	c.Header("Content-Disposition", `attachment; filename="log-audit.csv"`)
	c.Data(http.StatusOK, "text/csv; charset=utf-8", b)
}

// WebhookLog godoc
//
//	@Summary		Riwayat pengiriman webhook RS
//	@Description	Dari log audit; isinya hanya id sesi, nama event, dan kode galat.
//	@Tags			audit
//	@Produce		json
//	@Security		BearerAuth
//	@Param			limit	query		int	false	"bawaan 30, maks 100"
//	@Success		200		{object}	response.Envelope{data=WebhookLogResponse}
//	@Router			/api/v1/admin/integration/webhook-log [get]
func (h *Handler) WebhookLog(c *gin.Context) {
	p, _ := middleware.PrincipalFrom(c)
	items, err := h.svc.WebhookLog(c.Request.Context(), p.ClientID, atoi(c.Query("limit")))
	if err != nil {
		response.Error(c, err)
		return
	}
	if items == nil {
		items = []WebhookLogItem{}
	}
	response.JSON(c, http.StatusOK, WebhookLogResponse{Items: items})
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

var _ = apperror.Invalid
