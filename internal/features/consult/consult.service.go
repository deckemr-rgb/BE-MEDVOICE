package consult

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/aiclient"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/simrs"
)

// Settings adalah bagian konfigurasi yang dipakai fitur ini.
type Settings struct {
	AudioDir      string
	MaxAudioBytes int64
	KeepAudio     bool
	RetentionDays int
	Location      *time.Location
}

type Deps struct {
	Repo     Repository
	AI       AI
	Adapters *simrs.Registry
	Users    Users
	Tokens   Tokens
	Settings Settings
}

// AudioPart adalah satu kanal audio yang diunggah (dokter/pasien/mixed).
type AudioPart struct {
	Name     string // dokter | pasien | mixed
	Filename string
	Reader   io.Reader
}

type Service interface {
	Create(ctx context.Context, p middleware.Principal, req CreateSessionRequest) (CreatedSessionResponse, error)
	Get(ctx context.Context, p middleware.Principal, id uuid.UUID) (SessionResponse, error)
	GetJob(ctx context.Context, p middleware.Principal, jobID uuid.UUID) (JobResponse, error)
	UploadAudio(ctx context.Context, p middleware.Principal, id uuid.UUID, parts []AudioPart) (UploadResponse, error)
	Finish(ctx context.Context, p middleware.Principal, id uuid.UUID) (FinishResponse, error)
	Review(ctx context.Context, p middleware.Principal, id uuid.UUID) (ReviewResponse, error)
	SaveSOAP(ctx context.Context, p middleware.Principal, id uuid.UUID, req SOAPRequest) (SOAPResponse, error)
	Approve(ctx context.Context, p middleware.Principal, id uuid.UUID, req ApproveRequest) (ApproveResponse, error)
	SetCode(ctx context.Context, p middleware.Principal, id, suggestionID uuid.UUID, req CodeRequest) (CodeResponse, error)
	Submit(ctx context.Context, p middleware.Principal, id uuid.UUID) (SubmitResponse, error)
	WidgetToken(ctx context.Context, p middleware.Principal, id uuid.UUID) (WidgetTokenResponse, error)
	Warmup(ctx context.Context, p middleware.Principal, id uuid.UUID) error
	LiveChunk(ctx context.Context, p middleware.Principal, id uuid.UUID, chunk AudioPart, accurate, partial bool) (LiveResponse, error)
	// AuthorizeLive memastikan sesi terlihat oleh principal dan masih merekam (untuk WebSocket pratinjau).
	AuthorizeLive(ctx context.Context, p middleware.Principal, id uuid.UUID) error
	Reference(ctx context.Context, system, code string) (*aiclient.CodeReference, error)
	SearchCodes(ctx context.Context, system, q string, limit int) ([]aiclient.CodeRef, error)
	Queue(ctx context.Context, p middleware.Principal) (QueueResponse, error)
	ListSessions(ctx context.Context, p middleware.Principal, q, status string, limit, offset int) (SessionListResponse, error)
	ListSubmissions(ctx context.Context, p middleware.Principal, status string, limit, offset int) (SubmissionListResponse, error)
	RetrySubmission(ctx context.Context, p middleware.Principal, subID uuid.UUID) (RetryResponse, error)

	// Dipakai fitur tenant (kebijakan retensi) lewat interface di sisi tenant.
	Purge(ctx context.Context, clientID uuid.UUID) (int, error)
	ApplyRetention(ctx context.Context, clientID uuid.UUID, days int) (int64, error)
}

type service struct {
	Deps
	now func() time.Time
}

func NewService(d Deps) Service {
	if d.Settings.Location == nil {
		d.Settings.Location = time.UTC
	}
	return &service{Deps: d, now: time.Now}
}

func scopeOf(p middleware.Principal) Scope {
	return Scope{ClientID: p.ClientID, UserID: p.UserID, TokenSID: p.SessionScope}
}

func actorOf(p middleware.Principal) auditlog.Actor {
	t := auditlog.ActorAPIClient
	if p.IsUser() {
		t = auditlog.ActorUser
	}
	return auditlog.Actor{Type: t, ID: p.ActorID(), ClientID: p.ClientID, IP: p.IP}
}

func (s *service) adapter(p middleware.Principal) (simrs.Adapter, error) {
	a, ok := s.Adapters.Get(p.Adapter)
	if !ok {
		return nil, ErrAdapterUnknown
	}
	return a, nil
}

func (s *service) Create(ctx context.Context, p middleware.Principal, req CreateSessionRequest) (CreatedSessionResponse, error) {
	if p.IsScoped() {
		return CreatedSessionResponse{}, ErrScopedCannotCreate
	}
	if !req.Consent.Given {
		return CreatedSessionResponse{}, ErrConsentRequired
	}
	userID, simrsID := p.UserID, p.SimrsUserID
	if p.IsAPIKey() {
		if req.Doctor == nil {
			return CreatedSessionResponse{}, ErrDoctorRequired
		}
		id, err := s.Users.UpsertSimrsUser(ctx, p.ClientID, req.Doctor.SimrsUserID, req.Doctor.DisplayName)
		if err != nil {
			return CreatedSessionResponse{}, err
		}
		userID, simrsID = id, strings.TrimSpace(req.Doctor.SimrsUserID)
	}
	adapter, err := s.adapter(p)
	if err != nil {
		return CreatedSessionResponse{}, err
	}
	ok, err := adapter.VerifyPatientAccess(simrs.WithClient(ctx, p.ClientID), simrsID, req.NoRawat)
	if err != nil {
		return CreatedSessionResponse{}, ErrPatientAccessDenied
	}
	if !ok {
		return CreatedSessionResponse{}, ErrPatientAccessDenied
	}
	if p.MonthlyQuota != nil {
		used, err := s.Repo.CountSessionsThisMonth(ctx, p.ClientID)
		if err != nil {
			return CreatedSessionResponse{}, err
		}
		if used >= *p.MonthlyQuota {
			return CreatedSessionResponse{}, ErrMonthlyQuotaExceeded
		}
	}
	sess := &Session{ClientID: p.ClientID, UserID: userID, NoRawat: strings.TrimSpace(req.NoRawat)}
	e := actorOf(p).Entry("session.create")
	e.After = map[string]any{"consent": true}
	if err := s.Repo.CreateSession(ctx, sess, Consent{RecordedBy: strings.TrimSpace(req.Consent.RecordedBy), Note: strings.TrimSpace(req.Consent.Note)}, e); err != nil {
		return CreatedSessionResponse{}, err
	}
	return CreatedSessionResponse{ID: sess.ID, Status: sess.Status}, nil
}

func (s *service) sessionResponse(ctx context.Context, p middleware.Principal, sess Session) (SessionResponse, error) {
	jobs, err := s.Repo.ListJobs(ctx, sess.ID)
	if err != nil {
		return SessionResponse{}, err
	}
	var patient *simrs.Patient
	if a, ok := s.Adapters.Get(p.Adapter); ok {
		patient = simrs.PatientOf(simrs.WithClient(ctx, p.ClientID), a, sess.NoRawat)
	}
	return SessionResponse{ID: sess.ID, Status: sess.Status, NoRawat: sess.NoRawat, Jobs: toJobResponses(jobs), Patient: patient,
		StartedAt: sess.StartedAt, FinishedAt: sess.FinishedAt}, nil
}

func (s *service) Get(ctx context.Context, p middleware.Principal, id uuid.UUID) (SessionResponse, error) {
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return SessionResponse{}, err
	}
	return s.sessionResponse(ctx, p, sess)
}

func (s *service) GetJob(ctx context.Context, p middleware.Principal, jobID uuid.UUID) (JobResponse, error) {
	j, err := s.Repo.GetJob(ctx, jobID)
	if err != nil {
		return JobResponse{}, err
	}
	if _, err := s.Repo.GetSession(ctx, scopeOf(p), j.SessionID); err != nil {
		return JobResponse{}, ErrJobNotFound
	}
	return JobResponse{ID: j.ID, Kind: j.Kind, Status: j.Status, ErrorCode: j.ErrorCode}, nil
}

func (s *service) sessionDir(id uuid.UUID) string {
	return filepath.Join(s.Settings.AudioDir, id.String())
}

// UploadAudio menyimpan kanal audio ke AUDIO_DIR/<sesi>/<kanal>.<ext>; unggahan ulang kanal yang sama menggantikan yang lama.
func (s *service) UploadAudio(ctx context.Context, p middleware.Principal, id uuid.UUID, parts []AudioPart) (UploadResponse, error) {
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return UploadResponse{}, err
	}
	if sess.Status != StatusRecording {
		return UploadResponse{}, ErrNotRecording
	}
	dir := s.sessionDir(id)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return UploadResponse{}, fmt.Errorf("consult: buat folder audio: %w", err)
	}
	var saved []string
	for _, part := range parts {
		if _, ok := ChannelSpeaker[part.Name]; !ok {
			continue
		}
		ext := strings.ToLower(filepath.Ext(part.Filename))
		if !AllowedAudioExt[ext] {
			return UploadResponse{}, ErrUnsupportedAudio
		}
		old, _ := filepath.Glob(filepath.Join(dir, part.Name+".*"))
		for _, o := range old {
			_ = os.Remove(o)
		}
		dst := filepath.Join(dir, part.Name+ext)
		if err := saveLimited(dst, part.Reader, s.Settings.MaxAudioBytes); err != nil {
			return UploadResponse{}, err
		}
		saved = append(saved, part.Name)
	}
	if len(saved) == 0 {
		return UploadResponse{}, ErrNoAudio
	}
	e := actorOf(p).Entry("audio.upload")
	e.SessionID, e.After = id, map[string]any{"channels": strings.Join(saved, ",")}
	if err := s.Repo.Audit(ctx, e); err != nil {
		return UploadResponse{}, err
	}
	return UploadResponse{Received: saved}, nil
}

func saveLimited(dst string, r io.Reader, limit int64) error {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return fmt.Errorf("consult: simpan audio: %w", err)
	}
	n, err := io.Copy(f, io.LimitReader(r, limit+1))
	f.Close()
	if err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("consult: tulis audio: %w", err)
	}
	if n > limit {
		_ = os.Remove(dst)
		return ErrAudioTooLarge
	}
	return nil
}

func (s *service) Finish(ctx context.Context, p middleware.Principal, id uuid.UUID) (FinishResponse, error) {
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return FinishResponse{}, err
	}
	if sess.Status != StatusRecording {
		return FinishResponse{}, ErrNotRecording
	}
	if err := s.Repo.Finish(ctx, sess, actorOf(p).Entry("session.finish")); err != nil {
		return FinishResponse{}, err
	}
	jobs, err := s.Repo.ListJobs(ctx, id)
	if err != nil {
		return FinishResponse{}, err
	}
	return FinishResponse{Status: StatusProcessing, Jobs: toJobResponses(jobs)}, nil
}

func toCodeResponses(codes []CodeSuggestion) []CodeResponse {
	out := make([]CodeResponse, len(codes))
	for i, c := range codes {
		out[i] = CodeResponse{ID: c.ID, ItemID: c.ItemID, System: c.System, Candidates: c.Candidates, SuggestedCode: c.SuggestedCode,
			SuggestedDisplay: c.SuggestedDisplay, Confidence: c.Confidence, State: c.State, FinalCode: c.FinalCode, FinalDisplay: c.FinalDisplay,
			Reason: c.Reason, SystemVersion: c.SystemVersion}
	}
	return out
}

// Hanya kelompokkan diagnosis yang dinyatakan eksplisit dalam satu klausa.
func explicitDiagnosisRole(item Item) string {
	if item.Field != "diagnosis" || item.Status != "dinyatakan_dokter" || item.Verdict != "diterima" {
		return ""
	}
	term := strings.ToLower(strings.Trim(strings.TrimSpace(item.Teks), ".!"))
	if term == "" {
		return ""
	}
	quote := strings.ToLower(strings.TrimSpace(item.Evidence))
	for _, role := range []string{"utama", "sekunder", "kerja", "banding", "komorbiditas"} {
		label := "diagnosis " + role
		if role == "komorbiditas" {
			label = role
		}
		for _, sep := range []string{" adalah ", ": ", " "} {
			if strings.TrimRight(quote, ".!") == label+sep+term {
				return role
			}
		}
	}
	return ""
}

func (s *service) Review(ctx context.Context, p middleware.Principal, id uuid.UUID) (ReviewResponse, error) {
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return ReviewResponse{}, err
	}
	head, err := s.sessionResponse(ctx, p, sess)
	if err != nil {
		return ReviewResponse{}, err
	}
	out := ReviewResponse{Session: head, Transcript: TranscriptResponse{Segments: []SegmentResponse{}}, Items: []ItemResponse{}, Missed: []MissedResponse{},
		Codes: []CodeResponse{}, Notices: []string{}, JobErrors: map[string]string{}}
	for _, j := range head.Jobs {
		if j.ErrorCode != "" {
			out.JobErrors[j.Kind] = j.ErrorCode
		}
	}
	tr, err := s.Repo.LatestTranscript(ctx, id)
	if err != nil {
		return ReviewResponse{}, err
	}
	if tr != nil {
		out.Transcript.IsEmpty = tr.IsEmpty
		if tr.PurgedAt == nil {
			segs, err := s.Repo.Segments(ctx, tr.ID)
			if err != nil {
				return ReviewResponse{}, err
			}
			for _, sg := range segs {
				out.Transcript.Segments = append(out.Transcript.Segments, SegmentResponse{Idx: sg.Idx, StartMs: sg.StartMs, EndMs: sg.EndMs, Speaker: sg.Speaker, Text: sg.Text, RawText: sg.RawText, AudioReview: sg.AudioReview, AlternateText: sg.AlternateText})
			}
		}
	}
	ex, err := s.Repo.LatestExtraction(ctx, id)
	if err != nil {
		return ReviewResponse{}, err
	}
	if ex != nil {
		items, err := s.Repo.Items(ctx, ex.ID)
		if err != nil {
			return ReviewResponse{}, err
		}
		for _, it := range items {
			segs := it.SegmentIdxs
			if segs == nil {
				segs = []int{}
			}
			out.Items = append(out.Items, ItemResponse{DiagnosisRole: explicitDiagnosisRole(it), ID: it.ID, Field: it.Field, Status: it.Status, Teks: it.Teks, Nama: it.Nama, Dosis: it.Dosis, Evidence: it.Evidence,
				SegmentIdxs: segs, StartMs: it.StartMs, EndMs: it.EndMs, Verdict: it.Verdict, Reasons: it.Reasons})
		}
		missed, err := s.Repo.MissedItems(ctx, ex.ID)
		if err != nil {
			return ReviewResponse{}, err
		}
		for _, m := range missed {
			out.Missed = append(out.Missed, MissedResponse{Kind: m.Kind, Mention: m.Mention, StartMs: m.StartMs, EndMs: m.EndMs})
		}
	}
	codes, err := s.Repo.Codes(ctx, id)
	if err != nil {
		return ReviewResponse{}, err
	}
	out.Codes = toCodeResponses(codes)
	if tr != nil && tr.IsEmpty {
		out.Notices = append(out.Notices, "stt_kosong_isi_manual")
	}
	if ex != nil && ex.Manual {
		out.Notices = append(out.Notices, "json_llm_rusak_isi_manual")
	}
	if ex != nil && ex.LowQuality {
		out.Notices = append(out.Notices, "kualitas_draft_rendah")
	}
	if sess.Status == StatusFailed && len(out.Notices) == 0 {
		out.Notices = append(out.Notices, "pipeline_gagal_isi_manual")
	}
	if tr != nil && tr.PurgedAt != nil {
		out.Notices = append(out.Notices, "transkrip_sudah_dihapus_sesuai_retensi")
	}
	note, err := s.Repo.LatestSOAP(ctx, id)
	if err != nil {
		return ReviewResponse{}, err
	}
	out.SOAP = toSOAPResponse(note)
	e := actorOf(p).Entry("review.view")
	e.SessionID = id
	if err := s.Repo.Audit(ctx, e); err != nil {
		return ReviewResponse{}, err
	}
	return out, nil
}

// SaveSOAP menyimpan versi dokter: kalimat yang id-nya dikenal dipertahankan (teks sama) atau ditandai disunting
// (teks asli AI disimpan di ai_text); kalimat tanpa id = baru. Bagian kosong diisi EmptyText.
func (s *service) SaveSOAP(ctx context.Context, p middleware.Principal, id uuid.UUID, req SOAPRequest) (SOAPResponse, error) {
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return SOAPResponse{}, err
	}
	if !slices.Contains(EditableStatuses, sess.Status) {
		return SOAPResponse{}, ErrNotEditable
	}
	prev := map[uuid.UUID]Sentence{}
	if note, err := s.Repo.LatestSOAP(ctx, id); err != nil {
		return SOAPResponse{}, err
	} else if note != nil {
		for _, sn := range note.Sentences {
			prev[sn.ID] = sn
		}
	}
	stats := map[string]int{"unchanged": 0, "edited": 0, "new": 0, "deleted": 0}
	kept := map[uuid.UUID]bool{}
	bySection := map[string][]SentenceRequest{}
	for _, sr := range req.Sentences {
		t := strings.TrimSpace(sr.Text)
		if t == "" {
			continue
		}
		sr.Text = t
		bySection[sr.Section] = append(bySection[sr.Section], sr)
	}
	var out []Sentence
	for _, sec := range SectionsSOAP {
		section := string(sec)
		var real []SentenceRequest
		for _, sr := range bySection[section] {
			if sr.Text != EmptyText {
				real = append(real, sr)
			}
		}
		rows := real
		if len(rows) == 0 {
			rows = []SentenceRequest{{Section: section, Text: EmptyText}}
		}
		for n, sr := range rows {
			sn := Sentence{Section: section, Idx: n, Text: sr.Text, Origin: "dokter_baru", EvidenceItemIDs: []uuid.UUID{}}
			oldID, _ := uuid.Parse(sr.ID)
			if old, ok := prev[oldID]; ok && old.Section == section {
				kept[oldID] = true
				same := old.Text == sr.Text
				sn.Origin = "dokter_edit"
				if same {
					sn.Origin = old.Origin
				}
				sn.AIText = old.AIText
				if sn.AIText == nil && old.Origin == "ai" {
					t := old.Text
					sn.AIText = &t
				}
				sn.EvidenceItemIDs, sn.IsAISuspicion = old.EvidenceItemIDs, old.IsAISuspicion
				if same {
					sn.Flagged = old.Flagged
					stats["unchanged"]++
				} else {
					stats["edited"]++
				}
			} else if sr.Text != EmptyText {
				stats["new"]++
			}
			out = append(out, sn)
		}
	}
	for pid, old := range prev {
		if !kept[pid] && old.Text != EmptyText {
			stats["deleted"]++
		}
	}
	e := actorOf(p).Entry("soap.edit")
	e.SessionID = id
	e.After = map[string]any{"unchanged": stats["unchanged"], "edited": stats["edited"], "new": stats["new"], "deleted": stats["deleted"]}
	note, err := s.Repo.SaveSOAP(ctx, p.ClientID, id, p.UserID, out, e)
	if err != nil {
		return SOAPResponse{}, err
	}
	return *toSOAPResponse(&note), nil
}

func (s *service) Approve(ctx context.Context, p middleware.Principal, id uuid.UUID, req ApproveRequest) (ApproveResponse, error) {
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return ApproveResponse{}, err
	}
	if !slices.Contains(EditableStatuses, sess.Status) {
		return ApproveResponse{}, ErrNotEditable
	}
	latest, err := s.Repo.LatestSOAP(ctx, id)
	if err != nil {
		return ApproveResponse{}, err
	}
	if latest == nil || latest.ID.String() != req.SOAPID {
		return ApproveResponse{}, ErrNotLatestVersion
	}
	if latest.Source != "dokter" {
		return ApproveResponse{}, ErrDoctorVersionRequired // dokter harus menyimpan/menyunting dulu
	}
	real, flagged := 0, 0
	for _, sn := range latest.Sentences {
		if sn.Text != EmptyText {
			real++
		}
		if sn.Flagged {
			flagged++
		}
	}
	if real == 0 {
		return ApproveResponse{}, ErrSOAPEmpty // jangan kirim catatan tanpa isi ke SIMRS
	}
	if flagged > 0 && !req.AcknowledgeFlagged {
		return ApproveResponse{}, ErrFlaggedNotAcked
	}
	e := actorOf(p).Entry("soap.approve")
	e.SessionID, e.Entity, e.EntityID, e.After = id, "soap_note", latest.ID.String(), map[string]any{"flagged_acknowledged": flagged}
	if err := s.Repo.Approve(ctx, id, latest.ID, p.UserID, e); err != nil {
		return ApproveResponse{}, err
	}
	if err := s.Repo.EnqueueWebhook(ctx, p.ClientID, id, "session.approved"); err != nil {
		return ApproveResponse{}, err
	}
	return ApproveResponse{Status: StatusApproved, SOAPID: latest.ID}, nil
}

// SetCode: dokter memilih/mengganti/menghapus kode. Kode WAJIB ada di tabel resmi (diperiksa ke ai-backend).
func (s *service) SetCode(ctx context.Context, p middleware.Principal, id, suggestionID uuid.UUID, req CodeRequest) (CodeResponse, error) {
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return CodeResponse{}, err
	}
	if !slices.Contains(EditableStatuses, sess.Status) {
		return CodeResponse{}, ErrNotEditable
	}
	sug, err := s.Repo.GetSuggestion(ctx, id, suggestionID)
	if err != nil {
		return CodeResponse{}, err
	}
	code, display := "", ""
	if req.Code != nil && strings.TrimSpace(*req.Code) != "" {
		code = strings.TrimSpace(*req.Code)
		// Kode yang sudah disarankan untuk butir ini (saran utama atau kandidatnya) berasal dari tabel terminologi saat
		// analisis, jadi tidak perlu ditanyakan lagi ke ai-backend: dokter tetap bisa menerima saran walau AI sedang mati.
		if d, ok := knownCode(sug, code); ok {
			display = d
		} else {
			ref, err := s.AI.CodeExists(ctx, sug.System, code)
			if err != nil {
				return CodeResponse{}, ErrAIUnavailable
			}
			if ref == nil {
				return CodeResponse{}, ErrCodeNotInTerminology
			}
			display = ref.Display
		}
	}
	e := actorOf(p).Entry("code.set")
	e.SessionID, e.Entity, e.EntityID = id, "code_suggestion", suggestionID.String()
	e.Before, e.After = map[string]any{"code": sug.FinalCode}, map[string]any{"code": code}
	if req.Reason != "" {
		e.After["reason"] = req.Reason
	}
	if err := s.Repo.SetFinalCode(ctx, suggestionID, code, display, p.UserID, e); err != nil {
		return CodeResponse{}, err
	}
	sug, err = s.Repo.GetSuggestion(ctx, id, suggestionID)
	if err != nil {
		return CodeResponse{}, err
	}
	return toCodeResponses([]CodeSuggestion{sug})[0], nil
}

// doSubmit mengirim SOAP yang SUDAH disetujui ke SIMRS lewat adapter dan mencatat hasilnya. Dipakai endpoint submit
// (dokter/kunci API) dan tombol Kirim ulang di halaman Integrasi (admin). Pemanggil memastikan sesi approved dan belum terkirim.
func (s *service) doSubmit(ctx context.Context, p middleware.Principal, sess Session, action string) (simrs.SubmitResult, uuid.UUID, error) {
	note, err := s.Repo.ApprovedSOAP(ctx, sess.ID)
	if err != nil {
		return simrs.SubmitResult{}, uuid.Nil, err
	}
	if note == nil {
		return simrs.SubmitResult{}, uuid.Nil, ErrNotApproved
	}
	doctorID, err := s.Repo.DoctorSimrsID(ctx, sess.UserID)
	if err != nil {
		return simrs.SubmitResult{}, uuid.Nil, err
	}
	payload := simrs.SOAPPayload{S: []string{}, O: []string{}, A: []string{}, P: []string{}, Codes: []simrs.Code{}}
	for _, sn := range note.Sentences {
		switch sn.Section {
		case "S":
			payload.S = append(payload.S, sn.Text)
		case "O":
			payload.O = append(payload.O, sn.Text)
		case "A":
			payload.A = append(payload.A, sn.Text)
		case "P":
			payload.P = append(payload.P, sn.Text)
		}
	}
	codes, err := s.Repo.Codes(ctx, sess.ID)
	if err != nil {
		return simrs.SubmitResult{}, uuid.Nil, err
	}
	for _, c := range codes {
		if c.FinalCode != "" {
			payload.Codes = append(payload.Codes, simrs.Code{System: c.System, Code: c.FinalCode, Display: c.FinalDisplay})
		}
	}
	adapter, err := s.adapter(p)
	if err != nil {
		return simrs.SubmitResult{}, uuid.Nil, err
	}
	res, err := adapter.SubmitSOAP(simrs.WithClient(ctx, p.ClientID), simrs.SubmitRequest{NoRawat: sess.NoRawat, DoctorSimrsID: doctorID, SOAP: payload, IdempotencyKey: note.ID.String()})
	if err != nil {
		res = simrs.SubmitResult{ErrorCode: errKind(err)} // hanya jenis galat, tanpa isi
	}
	e := actorOf(p).Entry(action)
	e.SessionID, e.After = sess.ID, map[string]any{"ok": res.OK, "error_code": nullable(res.ErrorCode)}
	subID, err := s.Repo.RecordSubmission(ctx, NewSubmission{ClientID: p.ClientID, SessionID: sess.ID, SOAPID: note.ID, Adapter: adapter.Name(),
		OK: res.OK, ResponseCode: res.HTTPStatus, ErrorCode: res.ErrorCode}, e)
	if err != nil {
		return simrs.SubmitResult{}, uuid.Nil, err
	}
	if res.OK {
		if err := s.Repo.EnqueueWebhook(ctx, p.ClientID, sess.ID, "session.submitted"); err != nil {
			return simrs.SubmitResult{}, uuid.Nil, err
		}
	}
	return res, subID, nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func errKind(err error) string {
	var ae *aiclient.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return fmt.Sprintf("%T", err)
}

func (s *service) Submit(ctx context.Context, p middleware.Principal, id uuid.UUID) (SubmitResponse, error) {
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return SubmitResponse{}, err
	}
	if doneID, done, err := s.Repo.SucceededSubmission(ctx, id); err != nil {
		return SubmitResponse{}, err
	} else if done {
		return SubmitResponse{Status: StatusSubmitted, SubmissionID: doneID, Idempotent: true}, nil
	}
	if sess.Status != StatusApproved {
		return SubmitResponse{}, ErrNotApproved
	}
	res, subID, err := s.doSubmit(ctx, p, sess, "simrs.submit")
	if err != nil {
		return SubmitResponse{}, err
	}
	if !res.OK {
		return SubmitResponse{}, ErrSimrsSubmitFailed.WithDetails(map[string]any{"error_code": res.ErrorCode, "submission_id": subID})
	}
	return SubmitResponse{Status: StatusSubmitted, SubmissionID: subID}, nil
}

// WidgetToken dipanggil SERVER RS (kunci API) untuk menyematkan widget: token singkat yang hanya berlaku untuk satu sesi
// dan bertindak sebagai dokter pemilik sesi. Kunci API tidak pernah dikirim ke browser.
func (s *service) WidgetToken(ctx context.Context, p middleware.Principal, id uuid.UUID) (WidgetTokenResponse, error) {
	if !p.IsAPIKey() {
		return WidgetTokenResponse{}, ErrAPIKeyRequired
	}
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return WidgetTokenResponse{}, err
	}
	tok, ttl, err := s.Tokens.IssueWidgetToken(sess.UserID, p.ClientID, id)
	if err != nil {
		return WidgetTokenResponse{}, err
	}
	e := actorOf(p).Entry("widget.token_issued")
	e.SessionID = id
	if err := s.Repo.Audit(ctx, e); err != nil {
		return WidgetTokenResponse{}, err
	}
	return WidgetTokenResponse{Token: tok, ExpiresIn: int(ttl.Seconds()), UIPath: "/ui/?embed=1#session=" + id.String() + "&token=" + tok}, nil
}

func (s *service) Warmup(ctx context.Context, p middleware.Principal, id uuid.UUID) error {
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return err
	}
	if sess.Status != StatusRecording {
		return ErrNotRecording
	}
	go s.AI.Warmup(context.WithoutCancel(ctx))
	return nil
}

// LiveChunk: pratinjau transkrip dari potongan audio mandiri. HANYA tampilan: tidak disimpan, tidak dipakai untuk SOAP.
func (s *service) LiveChunk(ctx context.Context, p middleware.Principal, id uuid.UUID, chunk AudioPart, accurate, partial bool) (LiveResponse, error) {
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return LiveResponse{}, err
	}
	if sess.Status != StatusRecording {
		return LiveResponse{}, ErrNotRecording
	}
	ext := strings.ToLower(filepath.Ext(chunk.Filename))
	if !AllowedAudioExt[ext] {
		return LiveResponse{}, ErrUnsupportedAudio
	}
	dir := filepath.Join(s.Settings.AudioDir, "live-"+uuid.NewString())
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return LiveResponse{}, fmt.Errorf("consult: folder live: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "c"+ext)
	if err := saveLimited(path, chunk.Reader, MaxLiveChunkBytes); err != nil {
		if errors.Is(err, ErrAudioTooLarge) {
			return LiveResponse{}, ErrChunkTooLarge
		}
		return LiveResponse{}, err
	}
	mode := aiclient.ModeLive
	switch {
	case partial:
		mode = aiclient.ModePartial
	case accurate:
		mode = aiclient.ModeRefine
	}
	res, err := s.AI.Transcribe(ctx, path, mode)
	if err != nil {
		return LiveResponse{}, ErrAIUnavailable
	}
	out := LiveResponse{Segments: make([]LiveSegment, len(res.Segments))}
	var texts []string
	for i, sg := range res.Segments {
		out.Segments[i] = LiveSegment{StartMs: sg.StartMs, EndMs: sg.EndMs, Text: sg.Text}
		texts = append(texts, sg.Text)
	}
	out.Text = strings.TrimSpace(strings.Join(texts, " "))
	return out, nil
}

func (s *service) AuthorizeLive(ctx context.Context, p middleware.Principal, id uuid.UUID) error {
	if !p.IsUser() {
		return ErrSessionNotFound
	}
	sess, err := s.Repo.GetSession(ctx, scopeOf(p), id)
	if err != nil {
		return err
	}
	if sess.Status != StatusRecording {
		return ErrNotRecording
	}
	return nil
}

func (s *service) Reference(ctx context.Context, system, code string) (*aiclient.CodeReference, error) {
	system = strings.ToUpper(system)
	if (system != "ICD10" && system != "ICD9CM") || len(code) > 40 {
		return nil, ErrTerminologyQuery
	}
	result, err := s.AI.Reference(ctx, system, code)
	if err != nil {
		return nil, ErrAIUnavailable
	}
	if result == nil {
		return nil, ErrCodeNotInTerminology
	}
	return result, nil
}

func (s *service) SearchCodes(ctx context.Context, system, q string, limit int) ([]aiclient.CodeRef, error) {
	system = strings.ToUpper(system)
	if !slices.Contains([]string{"ICD10", "KFA", "LOINC", "ICD9CM"}, system) || len([]rune(strings.TrimSpace(q))) < 2 {
		return nil, ErrTerminologyQuery
	}
	if limit < 1 {
		limit = 10
	}
	if limit > 25 {
		limit = 25
	}
	out, err := s.AI.SearchCodes(ctx, system, strings.TrimSpace(q), limit)
	if err != nil {
		return nil, ErrAIUnavailable
	}
	if out == nil {
		out = []aiclient.CodeRef{}
	}
	return out, nil
}

// Queue: antrean pasien hari ini dari SIMRS (bila adapter mendukung) + status sesi MedVoice per pasien.
func (s *service) Queue(ctx context.Context, p middleware.Principal) (QueueResponse, error) {
	var q *simrs.Queue
	if a, ok := s.Adapters.Get(p.Adapter); ok {
		if ql, ok := a.(simrs.QueueLister); ok {
			if res, err := ql.ListQueue(simrs.WithClient(ctx, p.ClientID), p.SimrsUserID); err == nil { // SIMRS gangguan: UI jatuh ke "sesi manual"
				q = &res
			}
		}
	}
	last, err := s.Repo.LastSessionsByNoRawat(ctx, p.UserID)
	if err != nil {
		return QueueResponse{}, err
	}
	out := QueueResponse{Supported: q != nil, Date: s.now().In(s.Settings.Location).Format("2006-01-02"), Items: []QueueItemResponse{}}
	if q != nil {
		out.Unit = q.Unit
		for _, it := range q.Items {
			item := QueueItemResponse{QueueItem: it}
			if ref, ok := last[it.NoRawat]; ok {
				item.Session = &SessionRefResponse{ID: ref.ID, Status: ref.Status}
				switch ref.Status {
				case StatusApproved, StatusSubmitted:
					item.State = "selesai"
				case StatusRecording, StatusProcessing, StatusReview, StatusFailed:
					item.State = "diperiksa"
				}
			}
			if item.State == "" {
				item.State = "menunggu"
			}
			out.Items = append(out.Items, item)
		}
	}
	st, err := s.Repo.DoctorStats(ctx, p.UserID, s.Settings.Location)
	if err != nil {
		return QueueResponse{}, err
	}
	out.Stats = QueueStats{Today: st.Today, Done: st.Done, Review: st.Review, AvgDocSeconds: st.AvgDocSeconds}
	if q != nil {
		out.Stats.Today = len(out.Items)
	}
	return out, nil
}

// ListSessions: riwayat sesi milik dokter ini (terbaru dulu). q mencocokkan no. rawat atau nama pasien dari SIMRS.
func (s *service) ListSessions(ctx context.Context, p middleware.Principal, q, status string, limit, offset int) (SessionListResponse, error) {
	if status != "" && !slices.Contains(SessionStatuses, status) {
		return SessionListResponse{}, ErrInvalidStatus
	}
	if limit < 1 {
		limit = 8
	}
	if limit > 50 {
		limit = 50
	}
	offset = max(offset, 0)
	rows, err := s.Repo.ListSessions(ctx, p.UserID, status)
	if err != nil {
		return SessionListResponse{}, err
	}
	adapter, _ := s.Adapters.Get(p.Adapter)
	needle := strings.ToLower(strings.TrimSpace(q))
	all := make([]SessionSummaryResponse, 0, len(rows))
	for _, r := range rows {
		var pat *simrs.Patient
		if adapter != nil {
			pat = simrs.PatientOf(simrs.WithClient(ctx, p.ClientID), adapter, r.NoRawat)
		}
		if needle != "" && !strings.Contains(strings.ToLower(r.NoRawat), needle) && (pat == nil || !strings.Contains(strings.ToLower(pat.Name+" "+pat.RM), needle)) {
			continue
		}
		item := SessionSummaryResponse{ID: r.ID, NoRawat: r.NoRawat, Status: r.Status, CreatedAt: r.CreatedAt, ICD10: r.ICD10, Patient: pat}
		if r.FinishedAt != nil {
			d := int(r.FinishedAt.Sub(r.StartedAt).Seconds() + 0.5)
			item.DurationS = &d
		}
		all = append(all, item)
	}
	out := SessionListResponse{Total: len(all), Items: []SessionSummaryResponse{}}
	if offset < len(all) {
		out.Items = all[offset:min(offset+limit, len(all))]
	}
	return out, nil
}

func (s *service) ListSubmissions(ctx context.Context, p middleware.Principal, status string, limit, offset int) (SubmissionListResponse, error) {
	if status != "" && !slices.Contains([]string{"succeeded", "failed", "pending"}, status) {
		return SubmissionListResponse{}, ErrSubmissionStatus
	}
	if limit < 1 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	total, rows, err := s.Repo.ListSubmissions(ctx, p.ClientID, status, limit, max(offset, 0))
	if err != nil {
		return SubmissionListResponse{}, err
	}
	out := SubmissionListResponse{Total: total, Items: make([]SubmissionResponse, len(rows))}
	for i, r := range rows {
		out.Items[i] = SubmissionResponse{ID: r.ID, SessionID: r.SessionID, NoRawat: r.NoRawat, Doctor: r.Doctor, Adapter: r.Adapter, Status: r.Status,
			ResponseCode: r.ResponseCode, ErrorCode: r.ErrorCode, SubmittedAt: r.SubmittedAt,
			CanRetry: r.Status == "failed" && r.SessionStatus == StatusApproved && !r.EverSucceeded}
	}
	return out, nil
}

// RetrySubmission: kirim ulang SOAP yang gagal (admin). Memakai logika kirim yang sama dengan tombol kirim dokter.
func (s *service) RetrySubmission(ctx context.Context, p middleware.Principal, subID uuid.UUID) (RetryResponse, error) {
	sess, ever, err := s.Repo.SubmissionSession(ctx, p.ClientID, subID)
	if err != nil {
		return RetryResponse{}, err
	}
	if ever {
		return RetryResponse{}, ErrAlreadySubmitted
	}
	if sess.Status != StatusApproved {
		return RetryResponse{}, ErrNotApproved
	}
	res, newID, err := s.doSubmit(ctx, p, sess, "simrs.resubmit")
	if err != nil {
		return RetryResponse{}, err
	}
	return RetryResponse{OK: res.OK, ErrorCode: res.ErrorCode, SubmissionID: newID}, nil
}

func (s *service) Purge(ctx context.Context, clientID uuid.UUID) (int, error) {
	return s.Repo.PurgeExpired(ctx, clientID)
}

func (s *service) ApplyRetention(ctx context.Context, clientID uuid.UUID, days int) (int64, error) {
	return s.Repo.ApplyRetention(ctx, clientID, days)
}

// knownCode: kode yang sudah tersimpan sebagai saran/kandidat butir ini, beserta nama tampilannya.
func knownCode(sug CodeSuggestion, code string) (string, bool) {
	if code == sug.SuggestedCode && sug.SuggestedDisplay != "" {
		return sug.SuggestedDisplay, true
	}
	for _, c := range sug.Candidates {
		if c.Code == code && c.Display != "" {
			return c.Display, true
		}
	}
	return "", false
}
