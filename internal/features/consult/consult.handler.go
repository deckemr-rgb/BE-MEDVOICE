package consult

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/response"
)

type Handler struct {
	svc Service
}

func NewHandler(svc Service) *Handler {
	return &Handler{svc: svc}
}

func principal(c *gin.Context) middleware.Principal {
	p, _ := middleware.PrincipalFrom(c)
	return p
}

func sessionID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.Error(c, ErrSessionNotFound)
		return uuid.Nil, false
	}
	return id, true
}

func bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		response.Error(c, apperror.Invalid("VALIDATION_ERROR", err.Error()))
		return false
	}
	return true
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// Create godoc
//
//	@Summary		Mulai sesi konsultasi
//	@Description	Consent wajib tercatat. Kunci API harus menyertakan `doctor` (kode dokter SIMRS). Adapter SIMRS memeriksa hak dokter atas pasien; kuota bulanan RS ditegakkan.
//	@Tags			sessions
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Security		ApiKeyAuth
//	@Param			body	body		CreateSessionRequest	true	"Sesi"
//	@Success		201		{object}	response.Envelope{data=CreatedSessionResponse}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		403		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		429		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions [post]
func (h *Handler) Create(c *gin.Context) {
	var req CreateSessionRequest
	if !bindJSON(c, &req) {
		return
	}
	out, err := h.svc.Create(c.Request.Context(), principal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusCreated, out)
}

// Get godoc
//
//	@Summary	Status sesi dan job pipeline
//	@Tags		sessions
//	@Produce	json
//	@Security	BearerAuth
//	@Security	ApiKeyAuth
//	@Param		id	path		string	true	"ID sesi (UUID)"
//	@Success	200	{object}	response.Envelope{data=SessionResponse}
//	@Failure	404	{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/sessions/{id} [get]
func (h *Handler) Get(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	out, err := h.svc.Get(c.Request.Context(), principal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// GetJob godoc
//
//	@Summary	Status satu job pipeline
//	@Tags		sessions
//	@Produce	json
//	@Security	BearerAuth
//	@Security	ApiKeyAuth
//	@Param		id	path		string	true	"ID job (UUID)"
//	@Success	200	{object}	response.Envelope{data=JobResponse}
//	@Failure	404	{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/jobs/{id} [get]
func (h *Handler) GetJob(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.Error(c, ErrJobNotFound)
		return
	}
	out, err := h.svc.GetJob(c.Request.Context(), principal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// UploadAudio godoc
//
//	@Summary		Unggah audio rekaman
//	@Description	Multipart dengan satu atau lebih kanal: `dokter`, `pasien` (dua mikrofon) atau `mixed` (satu mikrofon). Format: webm, wav, mp3, m4a, ogg, opus, flac. Unggahan ulang kanal yang sama menggantikan yang lama.
//	@Tags			sessions
//	@Accept			multipart/form-data
//	@Produce		json
//	@Security		BearerAuth
//	@Security		ApiKeyAuth
//	@Param			id		path		string	true	"ID sesi (UUID)"
//	@Param			dokter	formData	file	false	"audio dokter"
//	@Param			pasien	formData	file	false	"audio pasien"
//	@Param			mixed	formData	file	false	"audio campuran"
//	@Success		200		{object}	response.Envelope{data=UploadResponse}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		413		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		415		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions/{id}/audio [post]
func (h *Handler) UploadAudio(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	var parts []AudioPart
	for _, name := range []string{"dokter", "pasien", "mixed"} {
		fh, err := c.FormFile(name)
		if err != nil {
			continue
		}
		f, err := fh.Open()
		if err != nil {
			response.Error(c, apperror.Invalid("VALIDATION_ERROR", "berkas "+name+" tidak dapat dibaca"))
			return
		}
		defer f.Close()
		parts = append(parts, AudioPart{Name: name, Filename: fh.Filename, Reader: f})
	}
	out, err := h.svc.UploadAudio(c.Request.Context(), principal(c), id, parts)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// Finish godoc
//
//	@Summary		Selesai merekam; mulai pipeline
//	@Description	Status -> processing; job stt, extract, validate, map_codes, soap diantrekan dan diproses worker. Pantau lewat GET /sessions/{id}.
//	@Tags			sessions
//	@Produce		json
//	@Security		BearerAuth
//	@Security		ApiKeyAuth
//	@Param			id	path		string	true	"ID sesi (UUID)"
//	@Success		202	{object}	response.Envelope{data=FinishResponse}
//	@Failure		409	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions/{id}/finish [post]
func (h *Handler) Finish(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	out, err := h.svc.Finish(c.Request.Context(), principal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusAccepted, out)
}

// Review godoc
//
//	@Summary		Data review: transkrip, butir, kode, draf SOAP
//	@Description	Hanya pengguna (dokter pemilik sesi atau token widget). Pembukaan review dicatat di audit.
//	@Tags			sessions
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"ID sesi (UUID)"
//	@Success		200	{object}	response.Envelope{data=ReviewResponse}
//	@Failure		404	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions/{id}/review [get]
func (h *Handler) Review(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	out, err := h.svc.Review(c.Request.Context(), principal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// SaveSOAP godoc
//
//	@Summary		Simpan SOAP versi dokter
//	@Description	Membuat versi baru (source=dokter). Kalimat dengan `id` lama dipertahankan/disunting (teks AI asli tersimpan); tanpa id = baru. Hanya pada status review/failed.
//	@Tags			sessions
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string		true	"ID sesi (UUID)"
//	@Param			body	body		SOAPRequest	true	"Kalimat SOAP"
//	@Success		200		{object}	response.Envelope{data=SOAPResponse}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions/{id}/soap [put]
func (h *Handler) SaveSOAP(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	var req SOAPRequest
	if !bindJSON(c, &req) {
		return
	}
	out, err := h.svc.SaveSOAP(c.Request.Context(), principal(c), id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// Approve godoc
//
//	@Summary		Setujui SOAP
//	@Description	Hanya versi terbaru buatan dokter, tidak kosong; kalimat bertanda harus diakui (acknowledge_flagged). Status -> approved; webhook session.approved diantrekan.
//	@Tags			sessions
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string			true	"ID sesi (UUID)"
//	@Param			body	body		ApproveRequest	true	"soap_id versi terbaru"
//	@Success		200		{object}	response.Envelope{data=ApproveResponse}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions/{id}/approve [post]
func (h *Handler) Approve(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	var req ApproveRequest
	if !bindJSON(c, &req) {
		return
	}
	out, err := h.svc.Approve(c.Request.Context(), principal(c), id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// SetCode godoc
//
//	@Summary		Pilih/ganti/hapus kode terminologi
//	@Description	Kode wajib ada di tabel resmi (diperiksa ke ai-backend). code null = hapus pilihan.
//	@Tags			sessions
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id				path		string		true	"ID sesi (UUID)"
//	@Param			suggestionId	path		string		true	"ID saran kode (UUID)"
//	@Param			body			body		CodeRequest	true	"Kode"
//	@Success		200				{object}	response.Envelope{data=CodeResponse}
//	@Failure		400				{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		404				{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions/{id}/codes/{suggestionId} [put]
func (h *Handler) SetCode(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	sid, err := uuid.Parse(c.Param("suggestionId"))
	if err != nil {
		response.Error(c, ErrSuggestionNotFound)
		return
	}
	var req CodeRequest
	if !bindJSON(c, &req) {
		return
	}
	out, err := h.svc.SetCode(c.Request.Context(), principal(c), id, sid, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// Submit godoc
//
//	@Summary		Kirim SOAP yang disetujui ke SIMRS
//	@Description	Idempoten: sesi yang sudah berhasil terkirim menjawab submission lama. Gagal di SIMRS -> 502 SIMRS_SUBMIT_FAILED (tercatat, bisa dikirim ulang admin).
//	@Tags			sessions
//	@Produce		json
//	@Security		BearerAuth
//	@Security		ApiKeyAuth
//	@Param			id	path		string	true	"ID sesi (UUID)"
//	@Success		200	{object}	response.Envelope{data=SubmitResponse}
//	@Failure		409	{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		502	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions/{id}/submit [post]
func (h *Handler) Submit(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	out, err := h.svc.Submit(c.Request.Context(), principal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// WidgetToken godoc
//
//	@Summary		Token widget untuk satu sesi (kunci API)
//	@Description	Dipanggil server RS untuk menyematkan UI MedVoice: token berumur pendek yang hanya berlaku untuk sesi ini dan bertindak sebagai dokter pemiliknya.
//	@Tags			sessions
//	@Produce		json
//	@Security		ApiKeyAuth
//	@Param			id	path		string	true	"ID sesi (UUID)"
//	@Success		200	{object}	response.Envelope{data=WidgetTokenResponse}
//	@Failure		403	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions/{id}/widget-token [post]
func (h *Handler) WidgetToken(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	out, err := h.svc.WidgetToken(c.Request.Context(), principal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// Warmup godoc
//
//	@Summary	Siapkan model STT saat layar rekam dibuka
//	@Tags		sessions
//	@Produce	json
//	@Security	BearerAuth
//	@Security	ApiKeyAuth
//	@Param		id	path		string	true	"ID sesi (UUID)"
//	@Success	202	{object}	response.Envelope{data=map[string]string}
//	@Router		/api/v1/sessions/{id}/warmup [post]
func (h *Handler) Warmup(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	if err := h.svc.Warmup(c.Request.Context(), principal(c), id); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusAccepted, gin.H{"status": "warming"})
}

// LiveChunk godoc
//
//	@Summary		Pratinjau transkrip dari potongan audio
//	@Description	Hanya tampilan: tidak disimpan dan tidak dipakai untuk SOAP. Maks 5 MB per potongan.
//	@Tags			sessions
//	@Accept			multipart/form-data
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path		string	true	"ID sesi (UUID)"
//	@Param			chunk		formData	file	true	"potongan audio"
//	@Param			accurate	formData	string	false	"tidak kosong = model lebih akurat"
//	@Param			partial		formData	string	false	"tidak kosong = teks sementara (tercepat)"
//	@Success		200			{object}	response.Envelope{data=LiveResponse}
//	@Failure		503			{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/sessions/{id}/live [post]
func (h *Handler) LiveChunk(c *gin.Context) {
	id, ok := sessionID(c)
	if !ok {
		return
	}
	fh, err := c.FormFile("chunk")
	if err != nil {
		response.Error(c, apperror.Invalid("VALIDATION_ERROR", "berkas chunk wajib"))
		return
	}
	f, err := fh.Open()
	if err != nil {
		response.Error(c, apperror.Invalid("VALIDATION_ERROR", "berkas chunk tidak dapat dibaca"))
		return
	}
	defer f.Close()
	out, err := h.svc.LiveChunk(c.Request.Context(), principal(c), id, AudioPart{Name: "chunk", Filename: fh.Filename, Reader: f},
		c.PostForm("accurate") != "", c.PostForm("partial") != "")
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

func (h *Handler) Reference(c *gin.Context) {
    result,err:=h.svc.Reference(c.Request.Context(),c.Param("system"),c.Param("code"))
    if err!=nil { response.Error(c,err);return }
    response.JSON(c,http.StatusOK,result)
}

// SearchCodes godoc
//
//	@Summary		Cari kode terminologi
//	@Description	Diteruskan ke ai-backend (trigram + full-text; tanpa LLM). Sistem: ICD10, KFA, LOINC, ICD9CM.
//	@Tags			terminology
//	@Produce		json
//	@Security		BearerAuth
//	@Security		ApiKeyAuth
//	@Param			system	path		string	true	"ICD10 | KFA | LOINC | ICD9CM"
//	@Param			q		query		string	true	"kata kunci (minimal 2 karakter)"
//	@Param			limit	query		int		false	"bawaan 10, maks 25"
//	@Success		200		{object}	response.Envelope{data=[]aiclient.CodeRef}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/terminology/{system}/search [get]
func (h *Handler) SearchCodes(c *gin.Context) {
	out, err := h.svc.SearchCodes(c.Request.Context(), c.Param("system"), c.Query("q"), atoi(c.Query("limit")))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// Queue godoc
//
//	@Summary		Antrean pasien hari ini
//	@Description	Dari SIMRS bila adapter mendukung (supported=true), digabung status sesi MedVoice per pasien dan statistik dokter.
//	@Tags			sessions
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=QueueResponse}
//	@Router			/api/v1/queue [get]
func (h *Handler) Queue(c *gin.Context) {
	out, err := h.svc.Queue(c.Request.Context(), principal(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// ListSessions godoc
//
//	@Summary	Riwayat sesi dokter ini
//	@Tags		sessions
//	@Produce	json
//	@Security	BearerAuth
//	@Param		q		query		string	false	"no. rawat atau nama pasien"
//	@Param		status	query		string	false	"recording | processing | review | approved | submitted | failed | cancelled"
//	@Param		limit	query		int		false	"bawaan 8, maks 50"
//	@Param		offset	query		int		false	"bawaan 0"
//	@Success	200		{object}	response.Envelope{data=SessionListResponse}
//	@Router		/api/v1/sessions [get]
func (h *Handler) ListSessions(c *gin.Context) {
	out, err := h.svc.ListSessions(c.Request.Context(), principal(c), c.Query("q"), c.Query("status"), atoi(c.Query("limit")), atoi(c.Query("offset")))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// ListSubmissions godoc
//
//	@Summary	Riwayat pengiriman SOAP ke SIMRS (admin)
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		status	query		string	false	"succeeded | failed | pending"
//	@Param		limit	query		int		false	"bawaan 20, maks 100"
//	@Param		offset	query		int		false	"bawaan 0"
//	@Success	200		{object}	response.Envelope{data=SubmissionListResponse}
//	@Router		/api/v1/admin/integration/submissions [get]
func (h *Handler) ListSubmissions(c *gin.Context) {
	out, err := h.svc.ListSubmissions(c.Request.Context(), principal(c), c.Query("status"), atoi(c.Query("limit")), atoi(c.Query("offset")))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// RetrySubmission godoc
//
//	@Summary	Kirim ulang SOAP yang gagal terkirim (admin)
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"ID pengiriman (UUID)"
//	@Success	200	{object}	response.Envelope{data=RetryResponse}
//	@Failure	404	{object}	response.Envelope{error=response.ErrorBody}
//	@Failure	409	{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/admin/integration/submissions/{id}/retry [post]
func (h *Handler) RetrySubmission(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		response.Error(c, ErrSubmissionNotFound)
		return
	}
	out, err := h.svc.RetrySubmission(c.Request.Context(), principal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}
