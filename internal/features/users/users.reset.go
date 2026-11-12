package users

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/password"
	"medvoice-server/internal/pkg/response"
)

// Sub-area "lupa kata sandi": pengguna mengajukan permintaan dari halaman login (tanpa login), admin RS atau superadmin
// memverifikasi identitasnya di luar sistem lalu menyetujui (kata sandi sementara tampil SEKALI kepada admin) atau menolak.
// Tidak ada token/tautan reset yang dikirim ke pemohon, jadi tidak ada rahasia yang bisa dicuri di jalan.

const (
	ResetStatusPending  = "pending"
	ResetStatusApproved = "approved"
	ResetStatusRejected = "rejected"

	// ResetRequestTTL: permintaan tertunda yang lebih tua dari ini tidak bisa disetujui (pemohon mengajukan ulang).
	ResetRequestTTL = 24 * time.Hour
	// resetRequestsPerMin: batas pengajuan per IP per menit.
	resetRequestsPerMin = 5
)

var (
	ErrResetRequestNotFound = apperror.NotFound("USER_RESET_REQUEST_NOT_FOUND", "permintaan reset kata sandi tidak ditemukan")
	ErrResetRequestDecided  = apperror.Conflict("USER_RESET_REQUEST_DECIDED", "permintaan ini sudah diputuskan")
	ErrResetRequestExpired  = apperror.Conflict("USER_RESET_REQUEST_EXPIRED", "permintaan sudah kedaluwarsa; minta pengguna mengajukan ulang dari halaman login")
	ErrResetStatusInvalid   = apperror.Invalid("USER_RESET_STATUS_INVALID", "status harus pending, approved, rejected, atau all")
	ErrResetNoteInvalid     = apperror.Invalid("USER_RESET_NOTE_INVALID", "alasan penolakan wajib diisi (3-200 karakter)")
)

// ResetEntry adalah satu baris account.password_reset_request beserta identitas pemohon.
type ResetEntry struct {
	ID            uuid.UUID
	UserID        uuid.UUID
	DisplayName   string
	Username      string
	Email         string
	NIP           string
	Role          string
	Status        string
	RequestedAt   time.Time
	DecidedAt     *time.Time
	DecidedByName string
	Note          string
}

// ResetDecision adalah keputusan admin atas satu permintaan.
type ResetDecision struct {
	By      uuid.UUID
	Approve bool
	Note    string
	// PasswordHash: hash kata sandi sementara (hanya saat Approve).
	PasswordHash string
	Now          time.Time
	// NotBefore: permintaan yang diajukan sebelum waktu ini dianggap kedaluwarsa (hanya saat Approve).
	NotBefore time.Time
}

type PasswordResetRequest struct {
	// Username: email atau NIP (nama pengguna juga diterima), sama seperti saat login.
	Username string `json:"username" binding:"required,max=200" example:"budi@rs-contoh.id"`
	// Client opsional: nama RS untuk mempersempit pencarian.
	Client string `json:"client" binding:"max=60"`
}

type RejectResetRequest struct {
	Note string `json:"note" binding:"required,max=200" example:"identitas pemohon tidak dapat diverifikasi"`
}

type ResetRequestResponse struct {
	ID          uuid.UUID `json:"id"`
	UserID      uuid.UUID `json:"user_id"`
	DisplayName string    `json:"display_name"`
	Username    string    `json:"username"`
	Email       string    `json:"email,omitempty"`
	NIP         string    `json:"nip,omitempty"`
	Role        string    `json:"role"`
	Status      string    `json:"status" enums:"pending,approved,rejected"`
	RequestedAt time.Time `json:"requested_at"`
	// Expired: masih pending tetapi sudah lewat 24 jam; tidak bisa disetujui, hanya ditolak.
	Expired       bool       `json:"expired"`
	DecidedAt     *time.Time `json:"decided_at,omitempty"`
	DecidedByName string     `json:"decided_by_name,omitempty"`
	Note          string     `json:"note,omitempty"`
}

type ResetRequestListResponse struct {
	Total int                    `json:"total"`
	Items []ResetRequestResponse `json:"items"`
}

func toResetResponse(r ResetEntry, now time.Time) ResetRequestResponse {
	return ResetRequestResponse{ID: r.ID, UserID: r.UserID, DisplayName: r.DisplayName, Username: r.Username, Email: r.Email, NIP: r.NIP,
		Role: r.Role, Status: r.Status, RequestedAt: r.RequestedAt, DecidedAt: r.DecidedAt, DecidedByName: r.DecidedByName, Note: r.Note,
		Expired: r.Status == ResetStatusPending && r.RequestedAt.Before(now.Add(-ResetRequestTTL))}
}

// ---- service

// RequestPasswordReset selalu berhasil dari sudut pandang pemanggil: akun tak dikenal, identitas ganda, akun tanpa
// kata sandi (login lewat SIMRS), dan permintaan yang sudah ada tidak dibedakan (tidak membocorkan keberadaan akun).
func (s *service) RequestPasswordReset(ctx context.Context, ip string, req PasswordResetRequest) error {
	if s.limiter != nil && !s.limiter.Allow("pwreset:"+ip, resetRequestsPerMin) {
		return ErrRateLimited
	}
	accounts, err := s.repo.FindForLogin(ctx, norm(req.Username), norm(req.Client))
	if err != nil {
		return err
	}
	if len(accounts) != 1 || accounts[0].PasswordHash == "" {
		return nil
	}
	acc, now := accounts[0], s.now()
	created, err := s.repo.CreateResetRequest(ctx, acc.ID, now, now.Add(-ResetRequestTTL))
	if err != nil || !created {
		return err
	}
	e := auditlog.Entry{ClientID: acc.ClientID, ActorType: auditlog.ActorUser, ActorID: acc.ID.String(), Action: "user.password_reset_requested",
		Entity: "users", EntityID: acc.ID.String(), IP: ip}
	return s.audit.Record(ctx, nil, e)
}

func (s *service) ListResetRequests(ctx context.Context, clientID uuid.UUID, status string) (ResetRequestListResponse, error) {
	switch status = strings.ToLower(norm(status)); status {
	case "":
		status = ResetStatusPending
	case "all":
		status = ""
	case ResetStatusPending, ResetStatusApproved, ResetStatusRejected:
	default:
		return ResetRequestListResponse{}, ErrResetStatusInvalid
	}
	rows, err := s.repo.ListResetRequests(ctx, clientID, status)
	if err != nil {
		return ResetRequestListResponse{}, err
	}
	now := s.now()
	out := ResetRequestListResponse{Total: len(rows), Items: make([]ResetRequestResponse, len(rows))}
	for i, r := range rows {
		out.Items[i] = toResetResponse(r, now)
	}
	return out, nil
}

func actorUUID(by auditlog.Actor) (uuid.UUID, error) {
	id, err := uuid.Parse(by.ID)
	if err != nil || by.Type != auditlog.ActorUser {
		return uuid.Nil, apperror.Forbidden("USER_LOGIN_REQUIRED", "keputusan reset kata sandi harus oleh pengguna yang login")
	}
	return id, nil
}

// ApproveResetRequest memasang kata sandi sementara acak (tampil SEKALI), mewajibkan pemilik akun menggantinya,
// mematikan semua token lamanya, dan membuka kunci akun; semuanya satu transaksi dengan catatan auditnya.
func (s *service) ApproveResetRequest(ctx context.Context, by auditlog.Actor, clientID, requestID uuid.UUID) (ResetResponse, error) {
	actor, err := actorUUID(by)
	if err != nil {
		return ResetResponse{}, err
	}
	pw, err := password.Random()
	if err != nil {
		return ResetResponse{}, err
	}
	hash, err := password.Hash(pw)
	if err != nil {
		return ResetResponse{}, err
	}
	now := s.now()
	_, err = s.repo.DecideResetRequest(ctx, clientID, requestID,
		ResetDecision{By: actor, Approve: true, PasswordHash: hash, Now: now, NotBefore: now.Add(-ResetRequestTTL)},
		func(db database.DBTX, r ResetEntry) error {
			e := by.Entry("admin.password_reset")
			e.ClientID, e.Entity, e.EntityID, e.After = clientID, "users", r.UserID.String(), map[string]any{"request_id": r.ID.String()}
			return s.audit.Record(ctx, db, e)
		})
	if err != nil {
		return ResetResponse{}, err
	}
	return ResetResponse{OK: true, TemporaryPassword: pw}, nil
}

func (s *service) RejectResetRequest(ctx context.Context, by auditlog.Actor, clientID, requestID uuid.UUID, req RejectResetRequest) error {
	actor, err := actorUUID(by)
	if err != nil {
		return err
	}
	note := norm(req.Note)
	if len(note) < 3 || len(note) > 200 {
		return ErrResetNoteInvalid
	}
	_, err = s.repo.DecideResetRequest(ctx, clientID, requestID, ResetDecision{By: actor, Note: note, Now: s.now()},
		func(db database.DBTX, r ResetEntry) error {
			e := by.Entry("admin.password_reset_rejected")
			e.ClientID, e.Entity, e.EntityID, e.After = clientID, "users", r.UserID.String(), map[string]any{"request_id": r.ID.String()}
			return s.audit.Record(ctx, db, e)
		})
	return err
}

// Unlock membuka kunci akun (gagal login berulang) tanpa mengubah kata sandinya.
func (s *service) Unlock(ctx context.Context, by auditlog.Actor, clientID, userID uuid.UUID) error {
	if err := s.repo.Unlock(ctx, clientID, userID); err != nil {
		return err
	}
	e := by.Entry("admin.user_unlocked")
	e.ClientID, e.Entity, e.EntityID = clientID, "users", userID.String()
	return s.audit.Record(ctx, nil, e)
}

func (s *service) Get(ctx context.Context, clientID, userID, me uuid.UUID) (UserResponse, error) {
	a, err := s.repo.GetInClient(ctx, clientID, userID)
	if err != nil {
		return UserResponse{}, err
	}
	return ToUserResponse(a, me, s.now()), nil
}

// ---- handler

func requestParam(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("rid"))
	if err != nil {
		response.Error(c, ErrResetRequestNotFound)
		return uuid.Nil, false
	}
	return id, true
}

// RequestPasswordReset godoc
//
//	@Summary		Ajukan reset kata sandi (lupa kata sandi)
//	@Description	Dari halaman login, tanpa autentikasi. Jawaban selalu 202 baik akun dikenal maupun tidak. Permintaan
//	@Description	masuk ke daftar admin RS; admin memverifikasi identitas pemohon di luar sistem lalu menyetujui (kata sandi
//	@Description	sementara diberikan admin kepada pemohon) atau menolak. Dibatasi 5 pengajuan per menit per IP.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		PasswordResetRequest	true	"Identitas login"
//	@Success		202		{object}	response.Envelope{data=map[string]bool}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		429		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/auth/password-reset-requests [post]
func (h *Handler) RequestPasswordReset(c *gin.Context) {
	var req PasswordResetRequest
	if !bindJSON(c, &req) {
		return
	}
	if err := h.svc.RequestPasswordReset(c.Request.Context(), c.ClientIP(), req); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusAccepted, gin.H{"ok": true})
}

// ListResetRequests godoc
//
//	@Summary		Daftar permintaan reset kata sandi
//	@Description	Bawaan hanya yang pending, terlama dulu. Superadmin: /platform/hospitals/{hid}/users/password-reset-requests.
//	@Tags			users
//	@Produce		json
//	@Security		BearerAuth
//	@Param			status	query		string	false	"pending (bawaan) | approved | rejected | all"
//	@Success		200		{object}	response.Envelope{data=ResetRequestListResponse}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/users/password-reset-requests [get]
func (h *Handler) ListResetRequests(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	out, err := h.svc.ListResetRequests(c.Request.Context(), cid, c.Query("status"))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// ApproveResetRequest godoc
//
//	@Summary		Setujui permintaan reset kata sandi
//	@Description	Memasang kata sandi sementara acak yang tampil SEKALI di respons; pemilik akun wajib menggantinya saat login.
//	@Description	Semua sesi login pemilik akun berakhir dan kunci akun dibuka. Permintaan lebih dari 24 jam ditolak (409).
//	@Tags			users
//	@Produce		json
//	@Security		BearerAuth
//	@Param			rid	path		string	true	"ID permintaan (UUID)"
//	@Success		200	{object}	response.Envelope{data=ResetResponse}
//	@Failure		404	{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/users/password-reset-requests/{rid}/approve [post]
func (h *Handler) ApproveResetRequest(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	rid, ok := requestParam(c)
	if !ok {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.ApproveResetRequest(c.Request.Context(), actorOf(p), cid, rid)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// RejectResetRequest godoc
//
//	@Summary	Tolak permintaan reset kata sandi
//	@Tags		users
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		rid		path		string				true	"ID permintaan (UUID)"
//	@Param		body	body		RejectResetRequest	true	"Alasan penolakan"
//	@Success	200		{object}	response.Envelope{data=map[string]bool}
//	@Failure	400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure	404		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure	409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/admin/users/password-reset-requests/{rid}/reject [post]
func (h *Handler) RejectResetRequest(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	rid, ok := requestParam(c)
	if !ok {
		return
	}
	var req RejectResetRequest
	if !bindJSON(c, &req) {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	if err := h.svc.RejectResetRequest(c.Request.Context(), actorOf(p), cid, rid, req); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}

// Unlock godoc
//
//	@Summary		Buka kunci akun
//	@Description	Membuka akun yang terkunci karena gagal login berulang tanpa mengubah kata sandinya.
//	@Tags			users
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"ID pengguna (UUID)"
//	@Success		200	{object}	response.Envelope{data=map[string]bool}
//	@Failure		404	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/users/{id}/unlock [post]
func (h *Handler) Unlock(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	uid, ok := userParam(c)
	if !ok {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	if err := h.svc.Unlock(c.Request.Context(), actorOf(p), cid, uid); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}

// Get godoc
//
//	@Summary	Detail pengguna
//	@Tags		users
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"ID pengguna (UUID)"
//	@Success	200	{object}	response.Envelope{data=UserResponse}
//	@Failure	404	{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/admin/users/{id} [get]
func (h *Handler) Get(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	uid, ok := userParam(c)
	if !ok {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	out, err := h.svc.Get(c.Request.Context(), cid, uid, p.UserID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}
