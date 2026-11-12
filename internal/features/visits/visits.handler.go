package visits

import (
	"net/http"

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

func actorOf(p middleware.Principal) auditlog.Actor {
	t := auditlog.ActorAPIClient
	if p.IsUser() {
		t = auditlog.ActorUser
	}
	return auditlog.Actor{Type: t, ID: p.ActorID(), ClientID: p.ClientID, IP: p.IP}
}

func bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		response.Error(c, apperror.Invalid("VALIDATION_ERROR", err.Error()))
		return false
	}
	return true
}

func idParam(c *gin.Context, notFound error) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.Error(c, notFound)
		return uuid.Nil, false
	}
	return id, true
}

// ListUnits godoc
//
//	@Summary		Daftar unit/poli rumah sakit
//	@Description	Unit aktif lebih dulu, lalu menurut nama.
//	@Tags			visits
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=UnitListResponse}
//	@Router			/api/v1/admin/units [get]
func (h *Handler) ListUnits(c *gin.Context) {
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.ListUnits(c.Request.Context(), p.ClientID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// CreateUnit godoc
//
//	@Summary	Tambah unit/poli
//	@Tags		visits
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		body	body		UnitRequest	true	"Unit"
//	@Success	201		{object}	response.Envelope{data=UnitResponse}
//	@Failure	400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure	409		{object}	response.Envelope{error=response.ErrorBody}	"VISIT_UNIT_NAME_TAKEN"
//	@Router		/api/v1/admin/units [post]
func (h *Handler) CreateUnit(c *gin.Context) {
	var req UnitRequest
	if !bindJSON(c, &req) {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.CreateUnit(c.Request.Context(), actorOf(p), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusCreated, out)
}

// UpdateUnit godoc
//
//	@Summary		Ubah unit/poli
//	@Description	Ganti nama atau nonaktifkan. Unit nonaktif tidak bisa dipilih untuk kunjungan baru; kunjungan lama tetap.
//	@Tags			visits
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string		true	"ID unit (UUID)"
//	@Param			body	body		UnitPatch	true	"Perubahan"
//	@Success		200		{object}	response.Envelope{data=UnitResponse}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/units/{id} [put]
func (h *Handler) UpdateUnit(c *gin.Context) {
	id, ok := idParam(c, ErrUnitNotFound)
	if !ok {
		return
	}
	var req UnitPatch
	if !bindJSON(c, &req) {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.UpdateUnit(c.Request.Context(), actorOf(p), id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// ListEntries godoc
//
//	@Summary		Daftar kunjungan (antrean) per tanggal
//	@Description	Semua kunjungan RS pada satu tanggal, urut jam. Antrean yang dilihat dokter (GET /queue) berasal dari data ini.
//	@Description	Karena memuat identitas pasien, pembukaan daftar ini dicatat di audit (`visit.list_viewed`: tanggal dan jumlah saja).
//	@Tags			visits
//	@Produce		json
//	@Security		BearerAuth
//	@Param			date		query		string	false	"YYYY-MM-DD; bawaan hari ini (zona waktu RS)"
//	@Param			unit_id		query		string	false	"saring menurut unit"
//	@Param			doctor_id	query		string	false	"saring menurut dokter"
//	@Success		200			{object}	response.Envelope{data=EntryListResponse}
//	@Failure		400			{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/visits [get]
func (h *Handler) ListEntries(c *gin.Context) {
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.ListEntries(c.Request.Context(), actorOf(p),
		EntryQuery{Date: c.Query("date"), UnitID: c.Query("unit_id"), DoctorID: c.Query("doctor_id")})
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// ListDoctors godoc
//
//	@Summary		Daftar dokter untuk pendaftaran kunjungan
//	@Description	Pengguna aktif rumah sakit yang perannya boleh merekam konsultasi (izin session:record). Dipakai form
//	@Description	pendaftaran, jadi cukup izin visit:manage (tidak perlu user:manage) dan tanpa email/NIP.
//	@Tags			visits
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=DoctorListResponse}
//	@Router			/api/v1/admin/visits/doctors [get]
func (h *Handler) ListDoctors(c *gin.Context) {
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.ListDoctors(c.Request.Context(), p.ClientID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// CreateEntry godoc
//
//	@Summary		Daftarkan kunjungan pasien
//	@Description	Menambah pasien ke antrean dokter pada sebuah unit. Nomor rawat unik per RS dan menjadi kunci sesi konsultasi.
//	@Tags			visits
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		EntryRequest	true	"Kunjungan"
//	@Success		201		{object}	response.Envelope{data=EntryResponse}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}	"VISIT_NO_RAWAT_TAKEN atau VISIT_UNIT_INACTIVE"
//	@Router			/api/v1/admin/visits [post]
func (h *Handler) CreateEntry(c *gin.Context) {
	var req EntryRequest
	if !bindJSON(c, &req) {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.CreateEntry(c.Request.Context(), actorOf(p), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusCreated, out)
}

// UpdateEntry godoc
//
//	@Summary		Ubah kunjungan
//	@Description	Hanya field yang dikirim yang berubah (nomor rawat tidak bisa diubah). Status `batal` mengeluarkan pasien dari antrean dokter.
//	@Tags			visits
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string		true	"ID kunjungan (UUID)"
//	@Param			body	body		EntryPatch	true	"Perubahan"
//	@Success		200		{object}	response.Envelope{data=EntryResponse}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/visits/{id} [put]
func (h *Handler) UpdateEntry(c *gin.Context) {
	id, ok := idParam(c, ErrEntryNotFound)
	if !ok {
		return
	}
	var req EntryPatch
	if !bindJSON(c, &req) {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.UpdateEntry(c.Request.Context(), actorOf(p), id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// Sync godoc
//
//	@Summary		Sinkronkan antrean dari SIMRS
//	@Description	Server RS (kunci API) mengirim kunjungan; tiap butir disimpan menurut `no_rawat` (baru atau diperbarui).
//	@Description	Unit dirujuk menurut nama dan dibuat bila belum ada; dokter menurut kode SIMRS-nya dan harus sudah menjadi
//	@Description	pengguna aktif RS. Butir yang salah tidak menggagalkan butir lain: dilaporkan di `errors` per indeks.
//	@Description	Maksimal 500 butir per panggilan.
//	@Tags			visits
//	@Accept			json
//	@Produce		json
//	@Security		ApiKeyAuth
//	@Param			body	body		SyncRequest	true	"Kunjungan"
//	@Success		200		{object}	response.Envelope{data=SyncResponse}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		403		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/visits/sync [post]
func (h *Handler) Sync(c *gin.Context) {
	var req SyncRequest
	if !bindJSON(c, &req) {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.Sync(c.Request.Context(), actorOf(p), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}
