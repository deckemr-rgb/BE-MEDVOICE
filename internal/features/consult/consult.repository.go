package consult

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
)

type repository struct {
	pool  *pgxpool.Pool
	audit auditlog.Recorder
}

// NewRepository: audit ditulis di dalam transaksi yang sama dengan perubahan datanya.
func NewRepository(pool *pgxpool.Pool, audit auditlog.Recorder) Repository {
	return &repository{pool: pool, audit: audit}
}

func nullUUID(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func uuidStrings(ids []uuid.UUID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

func parseUUIDs(ss []string) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ss))
	for _, s := range ss {
		if id, err := uuid.Parse(s); err == nil {
			out = append(out, id)
		}
	}
	return out
}

func toInt32(in []int) []int32 {
	out := make([]int32, len(in))
	for i, v := range in {
		out[i] = int32(v)
	}
	return out
}

func toInt(in []int32) []int {
	out := make([]int, len(in))
	for i, v := range in {
		out[i] = int(v)
	}
	return out
}

func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	var ae *apperror.Error
	if errors.As(err, &ae) {
		return err
	}
	return fmt.Errorf("consult: %s: %w", op, err)
}

// ---- sesi ----

func (r *repository) CreateSession(ctx context.Context, s *Session, consent Consent, e auditlog.Entry) error {
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO consult.session (client_id, user_id, no_rawat, consent_at, consent_by, consent_note)
			VALUES ($1, $2, $3, now(), $4, $5) RETURNING id, status, started_at, created_at`,
			s.ClientID, s.UserID, s.NoRawat, consent.RecordedBy, nullStr(consent.Note)).Scan(&s.ID, &s.Status, &s.StartedAt, &s.CreatedAt); err != nil {
			return err
		}
		e.SessionID, e.Entity, e.EntityID = s.ID, "session", s.ID.String()
		return r.audit.Record(ctx, tx, e)
	})
	return wrap("buat sesi", err)
}

const sessionSelect = `SELECT id, client_id, user_id, no_rawat, status, started_at, finished_at, created_at FROM consult.session`

func scanSession(row pgx.Row) (Session, error) {
	var s Session
	err := row.Scan(&s.ID, &s.ClientID, &s.UserID, &s.NoRawat, &s.Status, &s.StartedAt, &s.FinishedAt, &s.CreatedAt)
	return s, err
}

// GetSession: sesi milik RS ini; pengguna hanya sesinya sendiri; token widget hanya sesi cakupannya. Lainnya 404.
func (r *repository) GetSession(ctx context.Context, sc Scope, id uuid.UUID) (Session, error) {
	if sc.TokenSID != uuid.Nil && sc.TokenSID != id {
		return Session{}, ErrSessionNotFound
	}
	s, err := scanSession(r.pool.QueryRow(ctx, sessionSelect+` WHERE id = $1 AND client_id = $2 AND ($3::uuid IS NULL OR user_id = $3)`,
		id, sc.ClientID, nullUUID(sc.UserID)))
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrSessionNotFound
	}
	return s, wrap("get sesi", err)
}

func (r *repository) CountSessionsThisMonth(ctx context.Context, clientID uuid.UUID) (int, error) {
	var n int
	err := r.pool.QueryRow(ctx, `SELECT count(*) FROM consult.session WHERE client_id = $1 AND created_at >= date_trunc('month', now())`, clientID).Scan(&n)
	return n, wrap("hitung sesi bulan ini", err)
}

func scanJob(row pgx.CollectableRow) (Job, error) {
	var j Job
	var ec *string
	if err := row.Scan(&j.ID, &j.SessionID, &j.Kind, &j.Status, &ec); err != nil {
		return Job{}, err
	}
	if ec != nil {
		j.ErrorCode = *ec
	}
	return j, nil
}

func (r *repository) ListJobs(ctx context.Context, sessionID uuid.UUID) ([]Job, error) {
	rows, err := r.pool.Query(ctx, `SELECT id, session_id, kind, status, error_code FROM consult.job WHERE session_id = $1
		ORDER BY array_position($2::text[], kind)`, sessionID, JobKinds)
	if err != nil {
		return nil, wrap("list job", err)
	}
	out, err := pgx.CollectRows(rows, scanJob)
	return out, wrap("scan job", err)
}

func (r *repository) GetJob(ctx context.Context, id uuid.UUID) (Job, error) {
	rows, err := r.pool.Query(ctx, `SELECT id, session_id, kind, status, error_code FROM consult.job WHERE id = $1`, id)
	if err != nil {
		return Job{}, wrap("get job", err)
	}
	j, err := pgx.CollectExactlyOneRow(rows, scanJob)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, ErrJobNotFound
	}
	return j, wrap("scan job", err)
}

func (r *repository) Finish(ctx context.Context, s Session, e auditlog.Entry) error {
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE consult.session SET status = 'processing', finished_at = now() WHERE id = $1 AND status = 'recording'`, s.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotRecording
		}
		if _, err := tx.Exec(ctx, `INSERT INTO consult.job (client_id, session_id, kind) SELECT $1, $2, unnest($3::text[])`, s.ClientID, s.ID, JobKinds); err != nil {
			return err
		}
		e.SessionID = s.ID
		return r.audit.Record(ctx, tx, e)
	})
	return wrap("selesai rekam", err)
}

func (r *repository) SetStatus(ctx context.Context, sessionID uuid.UUID, status string) error {
	_, err := r.pool.Exec(ctx, `UPDATE consult.session SET status = $2 WHERE id = $1`, sessionID, status)
	return wrap("set status", err)
}

func (r *repository) Audit(ctx context.Context, e auditlog.Entry) error {
	return r.audit.Record(ctx, r.pool, e)
}

// ---- hasil pipeline ----

func (r *repository) LatestTranscript(ctx context.Context, sessionID uuid.UUID) (*TranscriptInfo, error) {
	var t TranscriptInfo
	err := r.pool.QueryRow(ctx, `SELECT id, is_empty, purged_at FROM consult.transcript WHERE session_id = $1 ORDER BY created_at DESC LIMIT 1`, sessionID).
		Scan(&t.ID, &t.IsEmpty, &t.PurgedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &t, wrap("transkrip terakhir", err)
}

func (r *repository) Segments(ctx context.Context, transcriptID uuid.UUID) ([]Segment, error) {
	rows, err := r.pool.Query(ctx, `SELECT idx, start_ms, end_ms, speaker, text, COALESCE(raw_text, ''), COALESCE(audio_review,''), COALESCE(alternate_text,'') FROM consult.transcript_segment WHERE transcript_id = $1 ORDER BY idx`, transcriptID)
	if err != nil {
		return nil, wrap("segmen", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Segment, error) {
		var s Segment
		return s, row.Scan(&s.Idx, &s.StartMs, &s.EndMs, &s.Speaker, &s.Text, &s.RawText, &s.AudioReview, &s.AlternateText)
	})
	return out, wrap("scan segmen", err)
}

func (r *repository) LatestExtraction(ctx context.Context, sessionID uuid.UUID) (*ExtractionInfo, error) {
	var x ExtractionInfo
	err := r.pool.QueryRow(ctx, `SELECT id, manual_input, low_quality, dropped_items FROM consult.extraction WHERE session_id = $1 ORDER BY created_at DESC LIMIT 1`, sessionID).
		Scan(&x.ID, &x.Manual, &x.LowQuality, &x.Dropped)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &x, wrap("ekstraksi terakhir", err)
}

func scanItem(row pgx.CollectableRow) (Item, error) {
	var it Item
	var value, reasons []byte
	var segs []int32
	var verdict *string
	if err := row.Scan(&it.ID, &it.Seq, &it.Field, &it.Status, &value, &it.Evidence, &segs, &it.StartMs, &it.EndMs, &verdict, &reasons); err != nil {
		return Item{}, err
	}
	var v struct {
		Teks  string `json:"teks"`
		Nama  string `json:"nama"`
		Dosis string `json:"dosis"`
	}
	_ = json.Unmarshal(value, &v)
	it.Teks, it.Nama, it.Dosis = v.Teks, v.Nama, v.Dosis
	it.SegmentIdxs = toInt(segs)
	if verdict != nil {
		it.Verdict = *verdict
	}
	_ = json.Unmarshal(reasons, &it.Reasons)
	if it.Reasons == nil {
		it.Reasons = []string{}
	}
	return it, nil
}

func (r *repository) Items(ctx context.Context, extractionID uuid.UUID) ([]Item, error) {
	rows, err := r.pool.Query(ctx, `SELECT id, seq, field, status, value, evidence, segment_idxs, start_ms, end_ms, verdict, verdict_reasons
		FROM consult.extraction_item WHERE extraction_id = $1 ORDER BY seq`, extractionID)
	if err != nil {
		return nil, wrap("butir", err)
	}
	out, err := pgx.CollectRows(rows, scanItem)
	return out, wrap("scan butir", err)
}

func (r *repository) MissedItems(ctx context.Context, extractionID uuid.UUID) ([]Missed, error) {
	rows, err := r.pool.Query(ctx, `SELECT kind, mention, start_ms, end_ms FROM consult.missed_item WHERE extraction_id = $1 ORDER BY start_ms, mention`, extractionID)
	if err != nil {
		return nil, wrap("sebutan terlewat", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Missed, error) {
		var m Missed
		return m, row.Scan(&m.Kind, &m.Mention, &m.StartMs, &m.EndMs)
	})
	return out, wrap("scan sebutan", err)
}

const suggestionSelect = `SELECT c.id, c.item_id, c.system, COALESCE(c.system_version, ''), c.candidates, COALESCE(c.suggested_code, ''),
	COALESCE(c.suggested_display, ''), c.confidence, c.state, COALESCE(c.reason, ''), COALESCE(c.final_code, ''), COALESCE(c.final_display, '')
	FROM consult.code_suggestion c JOIN consult.extraction_item i ON i.id = c.item_id`

func scanSuggestion(row pgx.CollectableRow) (CodeSuggestion, error) {
	var s CodeSuggestion
	var cands []byte
	var conf *float32
	if err := row.Scan(&s.ID, &s.ItemID, &s.System, &s.SystemVersion, &cands, &s.SuggestedCode, &s.SuggestedDisplay, &conf, &s.State, &s.Reason, &s.FinalCode, &s.FinalDisplay); err != nil {
		return CodeSuggestion{}, err
	}
	_ = json.Unmarshal(cands, &s.Candidates)
	if s.Candidates == nil {
		s.Candidates = []Candidate{}
	}
	if conf != nil {
		f := float64(*conf)
		s.Confidence = &f
	}
	return s, nil
}

func (r *repository) Codes(ctx context.Context, sessionID uuid.UUID) ([]CodeSuggestion, error) {
	rows, err := r.pool.Query(ctx, suggestionSelect+` WHERE c.session_id = $1 ORDER BY i.seq, c.system`, sessionID)
	if err != nil {
		return nil, wrap("saran kode", err)
	}
	out, err := pgx.CollectRows(rows, scanSuggestion)
	return out, wrap("scan saran kode", err)
}

func (r *repository) GetSuggestion(ctx context.Context, sessionID, id uuid.UUID) (CodeSuggestion, error) {
	rows, err := r.pool.Query(ctx, suggestionSelect+` WHERE c.id = $1 AND c.session_id = $2`, id, sessionID)
	if err != nil {
		return CodeSuggestion{}, wrap("get saran", err)
	}
	s, err := pgx.CollectExactlyOneRow(rows, scanSuggestion)
	if errors.Is(err, pgx.ErrNoRows) {
		return CodeSuggestion{}, ErrSuggestionNotFound
	}
	return s, wrap("scan saran", err)
}

func lockEditable(ctx context.Context, tx pgx.Tx, sessionID uuid.UUID) error {
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM consult.session WHERE id=$1 FOR UPDATE`, sessionID).Scan(&status); err != nil {
		return err
	}
	if !slices.Contains(EditableStatuses, status) {
		return ErrNotEditable
	}
	return nil
}

func (r *repository) SetFinalCode(ctx context.Context, id uuid.UUID, code, display string, userID uuid.UUID, e auditlog.Entry) error {
	state := CodeStateChosen
	if code == "" {
		state = CodeStateEmpty
	}
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockEditable(ctx, tx, e.SessionID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE consult.code_suggestion SET final_code = $2, final_display = $3, state = $4, decided_by = $5, decided_at = now() WHERE id = $1`,
			id, nullStr(code), nullStr(display), state, userID); err != nil {
			return err
		}
		return r.audit.Record(ctx, tx, e)
	})
	return wrap("set kode", err)
}

func (r *repository) loadSOAP(ctx context.Context, db database.DBTX, where string, args ...any) (*SOAPNote, error) {
	var n SOAPNote
	err := db.QueryRow(ctx, `SELECT id, version, source, approved_at FROM consult.soap_note `+where, args...).Scan(&n.ID, &n.Version, &n.Source, &n.ApprovedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT id, section, idx, text, evidence_item_ids::text[], is_ai_suspicion, flagged, origin, ai_text
		FROM consult.soap_sentence WHERE soap_id = $1 ORDER BY array_position(ARRAY['S','O','A','P'], section::text), idx`, n.ID)
	if err != nil {
		return nil, err
	}
	n.Sentences, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Sentence, error) {
		var s Sentence
		var ev []string
		if err := row.Scan(&s.ID, &s.Section, &s.Idx, &s.Text, &ev, &s.IsAISuspicion, &s.Flagged, &s.Origin, &s.AIText); err != nil {
			return Sentence{}, err
		}
		s.EvidenceItemIDs = parseUUIDs(ev)
		return s, nil
	})
	return &n, err
}

func (r *repository) LatestSOAP(ctx context.Context, sessionID uuid.UUID) (*SOAPNote, error) {
	n, err := r.loadSOAP(ctx, r.pool, `WHERE session_id = $1 ORDER BY version DESC LIMIT 1`, sessionID)
	return n, wrap("soap terakhir", err)
}

func (r *repository) ApprovedSOAP(ctx context.Context, sessionID uuid.UUID) (*SOAPNote, error) {
	n, err := r.loadSOAP(ctx, r.pool, `WHERE session_id = $1 AND approved_at IS NOT NULL ORDER BY version DESC LIMIT 1`, sessionID)
	return n, wrap("soap disetujui", err)
}

func insertSentences(ctx context.Context, tx pgx.Tx, soapID uuid.UUID, sentences []Sentence) error {
	for _, s := range sentences {
		if _, err := tx.Exec(ctx, `INSERT INTO consult.soap_sentence (soap_id, section, idx, text, evidence_item_ids, is_ai_suspicion, flagged, origin, ai_text)
			VALUES ($1, $2, $3, $4, $5::uuid[], $6, $7, $8, $9)`,
			soapID, s.Section, s.Idx, s.Text, uuidStrings(s.EvidenceItemIDs), s.IsAISuspicion, s.Flagged, s.Origin, s.AIText); err != nil {
			return err
		}
	}
	return nil
}

func (r *repository) SaveSOAP(ctx context.Context, clientID, sessionID, userID uuid.UUID, sentences []Sentence, e auditlog.Entry) (SOAPNote, error) {
	var out *SOAPNote
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockEditable(ctx, tx, sessionID); err != nil {
			return err
		}
		var id uuid.UUID
		var ver int
		if err := tx.QueryRow(ctx, `INSERT INTO consult.soap_note (client_id, session_id, version, source, created_by)
			VALUES ($1, $2, (SELECT COALESCE(MAX(version), 0) + 1 FROM consult.soap_note WHERE session_id = $2), 'dokter', $3) RETURNING id, version`,
			clientID, sessionID, userID).Scan(&id, &ver); err != nil {
			return err
		}
		if err := insertSentences(ctx, tx, id, sentences); err != nil {
			return err
		}
		e.Entity, e.EntityID = "soap_note", id.String()
		if e.Before == nil {
			e.Before = map[string]any{}
		}
		e.Before["version"] = ver - 1
		if e.After == nil {
			e.After = map[string]any{}
		}
		e.After["version"] = ver
		if err := r.audit.Record(ctx, tx, e); err != nil {
			return err
		}
		var err error
		out, err = r.loadSOAP(ctx, tx, `WHERE id = $1`, id)
		return err
	})
	if err != nil {
		return SOAPNote{}, wrap("simpan soap", err)
	}
	return *out, nil
}

func (r *repository) Approve(ctx context.Context, sessionID, soapID, userID uuid.UUID, e auditlog.Entry) error {
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockEditable(ctx, tx, sessionID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE consult.soap_note SET approved_by=$2, approved_at=now()
           WHERE id=$1 AND id=(SELECT id FROM consult.soap_note WHERE session_id=$3 ORDER BY version DESC LIMIT 1)`, soapID, userID, sessionID)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotLatestVersion
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE consult.session SET status = 'approved' WHERE id = $1`, sessionID); err != nil {
			return err
		}
		return r.audit.Record(ctx, tx, e)
	})
	if database.IsCheckViolation(err, "soap_note_ai_unapproved_check") {
		return ErrDoctorVersionRequired
	}
	return wrap("setujui soap", err)
}

func (r *repository) SucceededSubmission(ctx context.Context, sessionID uuid.UUID) (uuid.UUID, bool, error) {
	var id uuid.UUID
	err := r.pool.QueryRow(ctx, `SELECT id FROM consult.submission WHERE session_id = $1 AND status = 'succeeded' ORDER BY submitted_at LIMIT 1`, sessionID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	return id, err == nil, wrap("cek pengiriman", err)
}

func (r *repository) RecordSubmission(ctx context.Context, sub NewSubmission, e auditlog.Entry) (uuid.UUID, error) {
	var id uuid.UUID
	status := "failed"
	if sub.OK {
		status = "succeeded"
	}
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO consult.submission (client_id, session_id, soap_id, adapter, status, response_code, error_code)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
			sub.ClientID, sub.SessionID, sub.SOAPID, sub.Adapter, status, sub.ResponseCode, nullStr(sub.ErrorCode)).Scan(&id); err != nil {
			return err
		}
		if sub.OK {
			if _, err := tx.Exec(ctx, `UPDATE consult.session SET status = 'submitted' WHERE id = $1`, sub.SessionID); err != nil {
				return err
			}
		}
		e.Entity, e.EntityID = "submission", id.String()
		return r.audit.Record(ctx, tx, e)
	})
	if database.IsCheckViolation(err, "submission_requires_approval") {
		return uuid.Nil, ErrNotApproved
	}
	return id, wrap("catat pengiriman", err)
}

func (r *repository) DoctorSimrsID(ctx context.Context, userID uuid.UUID) (string, error) {
	var s string
	err := r.pool.QueryRow(ctx, `SELECT simrs_user_id FROM account.users WHERE id = $1`, userID).Scan(&s)
	return s, wrap("id dokter simrs", err)
}

func (r *repository) EnqueueWebhook(ctx context.Context, clientID, sessionID uuid.UUID, event string) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO consult.webhook_delivery (client_id, session_id, event) VALUES ($1, $2, $3)`, clientID, sessionID, event)
	return wrap("antre webhook", err)
}

// ---- pipeline ----

func (r *repository) ClaimNext(ctx context.Context) (uuid.UUID, uuid.UUID, bool, error) {
	var sessionID, clientID uuid.UUID
	found := false
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		var jobID uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id, session_id, client_id FROM consult.job WHERE kind = 'stt' AND status = 'queued'
			ORDER BY created_at FOR UPDATE SKIP LOCKED LIMIT 1`).Scan(&jobID, &sessionID, &clientID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		_, err = tx.Exec(ctx, `UPDATE consult.job SET status = 'running', attempts = attempts + 1, started_at = COALESCE(started_at, now()) WHERE id = $1`, jobID)
		return err
	})
	return sessionID, clientID, found, wrap("klaim job", err)
}

func (r *repository) SetJob(ctx context.Context, sessionID uuid.UUID, kind, status, errorCode string) error {
	running := status == JobRunning
	finished := status == JobSucceeded || status == JobFailed
	_, err := r.pool.Exec(ctx, `UPDATE consult.job SET status = $3, error_code = $4,
		attempts = attempts + CASE WHEN $5 THEN 1 ELSE 0 END,
		started_at = CASE WHEN $5 THEN COALESCE(started_at, now()) ELSE started_at END,
		finished_at = CASE WHEN $6 THEN now() ELSE finished_at END
		WHERE session_id = $1 AND kind = $2`, sessionID, kind, status, nullStr(errorCode), running, finished)
	return wrap("set job", err)
}

func (r *repository) ClientRetentionDays(ctx context.Context, clientID uuid.UUID) (*int, error) {
	var d *int
	err := r.pool.QueryRow(ctx, `SELECT retention_days FROM tenant.client WHERE id = $1`, clientID).Scan(&d)
	return d, wrap("retensi RS", err)
}

func (r *repository) SaveTranscript(ctx context.Context, t NewTranscript, e auditlog.Entry) (uuid.UUID, error) {
	var id uuid.UUID
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO consult.transcript (client_id, session_id, stt_model, language, is_empty, purge_after)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, t.ClientID, t.SessionID, t.Model, nullStr(t.Language), len(t.Segments) == 0, t.PurgeAfter).Scan(&id); err != nil {
			return err
		}
		if len(t.Segments) > 0 {
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{"consult", "transcript_segment"}, []string{"transcript_id", "idx", "start_ms", "end_ms", "speaker", "text", "raw_text", "audio_review", "alternate_text"},
				pgx.CopyFromSlice(len(t.Segments), func(i int) ([]any, error) {
					s := t.Segments[i]
					return []any{id, s.Idx, s.StartMs, max(s.EndMs, s.StartMs), s.Speaker, s.Text, nullStr(s.RawText), nullStr(s.AudioReview), nullStr(s.AlternateText)}, nil
				})); err != nil {
				return err
			}
		}
		if t.AudioDeleted {
			if _, err := tx.Exec(ctx, `UPDATE consult.session SET audio_deleted_at = now() WHERE id = $1`, t.SessionID); err != nil {
				return err
			}
		}
		e.SessionID = t.SessionID
		return r.audit.Record(ctx, tx, e)
	})
	return id, wrap("simpan transkrip", err)
}

func (r *repository) MarkAudioDeleted(ctx context.Context, sessionID uuid.UUID, e auditlog.Entry) error {
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE consult.session SET audio_deleted_at = now() WHERE id = $1`, sessionID); err != nil {
			return err
		}
		e.SessionID = sessionID
		return r.audit.Record(ctx, tx, e)
	})
	return wrap("tandai audio dihapus", err)
}

func (r *repository) SaveAnalysis(ctx context.Context, a AnalysisResult, e auditlog.Entry) error {
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		var eid uuid.UUID
		if err := tx.QueryRow(ctx, `INSERT INTO consult.extraction (client_id, session_id, transcript_id, llm_model, prompt_version, parse_attempts, manual_input, dropped_items, low_quality)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
			a.ClientID, a.SessionID, a.TranscriptID, a.Model, a.PromptVersion, max(a.ParseAttempts, 1), a.Manual, a.Dropped, a.LowQuality).Scan(&eid); err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(a.Items))
		for i, it := range a.Items {
			value, _ := json.Marshal(map[string]any{"teks": it.Teks, "nama": nullStr(it.Nama), "dosis": nullStr(it.Dosis)})
			reasons, _ := json.Marshal(it.Reasons)
			if it.Reasons == nil {
				reasons = []byte("[]")
			}
			if err := tx.QueryRow(ctx, `INSERT INTO consult.extraction_item (extraction_id, seq, field, value, status, evidence, segment_idxs, start_ms, end_ms, verdict, verdict_reasons)
				VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $8, $9, $10, $11::jsonb) RETURNING id`,
				eid, i, it.Field, string(value), it.Status, it.Evidence, toInt32(it.SegmentIdxs), it.StartMs, it.EndMs, nullStr(it.Verdict), string(reasons)).Scan(&ids[i]); err != nil {
				return err
			}
		}
		for _, m := range a.Missed {
			if _, err := tx.Exec(ctx, `INSERT INTO consult.missed_item (extraction_id, kind, mention, start_ms, end_ms) VALUES ($1, $2, $3, $4, $5)`,
				eid, m.Kind, m.Mention, m.StartMs, m.EndMs); err != nil {
				return err
			}
		}
		for _, c := range a.Codes {
			if c.ItemIndex < 0 || c.ItemIndex >= len(ids) {
				continue
			}
			cands, _ := json.Marshal(c.Candidates)
			if c.Candidates == nil {
				cands = []byte("[]")
			}
			if _, err := tx.Exec(ctx, `INSERT INTO consult.code_suggestion (client_id, session_id, item_id, system, system_version, candidates, suggested_code, suggested_display, confidence, state, reason, final_code, final_display)
				VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9, $10, $11, $12, $13) ON CONFLICT (item_id, system) DO NOTHING`,
				a.ClientID, a.SessionID, ids[c.ItemIndex], c.System, nullStr(c.SystemVersion), string(cands), nullStr(c.SuggestedCode), nullStr(c.SuggestedDisplay),
				c.Confidence, c.State, nullStr(c.Reason), nullStr(c.FinalCode), nullStr(finalDisplay(c))); err != nil {
				return err
			}
		}
		if a.Manual {
			return nil // tidak ada draf SOAP: dokter mengisi sendiri
		}
		var soapID uuid.UUID
		var ver int
		if err := tx.QueryRow(ctx, `INSERT INTO consult.soap_note (client_id, session_id, version, source)
			VALUES ($1, $2, (SELECT COALESCE(MAX(version), 0) + 1 FROM consult.soap_note WHERE session_id = $2), 'ai') RETURNING id, version`,
			a.ClientID, a.SessionID).Scan(&soapID, &ver); err != nil {
			return err
		}
		sentences := make([]Sentence, len(a.SOAP))
		for i, s := range a.SOAP {
			text := s.Text
			var ev []uuid.UUID
			for _, idx := range s.EvidenceItemIndexes {
				if idx >= 0 && idx < len(ids) {
					ev = append(ev, ids[idx])
				}
			}
			sentences[i] = Sentence{Section: s.Section, Idx: s.Idx, Text: s.Text, EvidenceItemIDs: ev, IsAISuspicion: s.IsAISuspicion, Flagged: s.Flagged, Origin: "ai", AIText: &text}
		}
		if err := insertSentences(ctx, tx, soapID, sentences); err != nil {
			return err
		}
		e.SessionID, e.Entity, e.EntityID = a.SessionID, "soap_note", soapID.String()
		e.After = map[string]any{"version": ver, "sentences": len(sentences)}
		return r.audit.Record(ctx, tx, e)
	})
	return wrap("simpan analisis", err)
}

func finalDisplay(c NewSuggestion) string {
	if c.FinalCode != "" && c.FinalCode == c.SuggestedCode {
		return c.SuggestedDisplay
	}
	return ""
}

// ---- retensi & outbox ----

func (r *repository) PurgeExpired(ctx context.Context, clientID uuid.UUID) (int, error) {
	n := 0
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, client_id, session_id FROM consult.transcript WHERE purged_at IS NULL AND purge_after < now()
			AND ($1::uuid IS NULL OR client_id = $1) FOR UPDATE SKIP LOCKED`, nullUUID(clientID))
		if err != nil {
			return err
		}
		type row struct{ id, cid, sid uuid.UUID }
		list, err := pgx.CollectRows(rows, func(rw pgx.CollectableRow) (row, error) {
			var x row
			return x, rw.Scan(&x.id, &x.cid, &x.sid)
		})
		if err != nil {
			return err
		}
		for _, t := range list {
			if _, err := tx.Exec(ctx, `DELETE FROM consult.transcript_segment WHERE transcript_id = $1`, t.id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE consult.transcript SET purged_at = now() WHERE id = $1`, t.id); err != nil {
				return err
			}
			e := auditlog.System(t.cid).Entry("transcript.purged")
			e.SessionID, e.Entity, e.EntityID = t.sid, "transcript", t.id.String()
			if err := r.audit.Record(ctx, tx, e); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, wrap("purge transkrip", err)
}

func (r *repository) ApplyRetention(ctx context.Context, clientID uuid.UUID, days int) (int64, error) {
	tag, err := r.pool.Exec(ctx, `UPDATE consult.transcript SET purge_after = created_at + make_interval(days => $2) WHERE client_id = $1 AND purged_at IS NULL`, clientID, days)
	return tag.RowsAffected(), wrap("terapkan retensi", err)
}

func (r *repository) ClaimWebhooks(ctx context.Context, limit int, lease time.Duration) ([]WebhookDelivery, error) {
	var out []WebhookDelivery
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT w.id, w.client_id, w.session_id, w.event, w.attempts, COALESCE(c.webhook_url, ''), s.status
			FROM consult.webhook_delivery w JOIN tenant.client c ON c.id = w.client_id JOIN consult.session s ON s.id = w.session_id
			WHERE w.state = 'pending' AND w.next_at <= now() ORDER BY w.next_at FOR UPDATE OF w SKIP LOCKED LIMIT $1`, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (WebhookDelivery, error) {
			var d WebhookDelivery
			return d, row.Scan(&d.ID, &d.ClientID, &d.SessionID, &d.Event, &d.Attempts, &d.WebhookURL, &d.Status)
		})
		if err != nil {
			return err
		}
		for i := range out {
			// Sewa: baris tidak diambil worker lain selama pengiriman berlangsung.
			if _, err := tx.Exec(ctx, `UPDATE consult.webhook_delivery SET next_at = now() + $2 WHERE id = $1`, out[i].ID, lease); err != nil {
				return err
			}
			jobs, err := tx.Query(ctx, `SELECT kind, status FROM consult.job WHERE session_id = $1`, out[i].SessionID)
			if err != nil {
				return err
			}
			out[i].Jobs = map[string]string{}
			for jobs.Next() {
				var k, s string
				if err := jobs.Scan(&k, &s); err != nil {
					jobs.Close()
					return err
				}
				out[i].Jobs[k] = s
			}
			jobs.Close()
		}
		return nil
	})
	return out, wrap("klaim webhook", err)
}

func (r *repository) WebhookResult(ctx context.Context, id uuid.UUID, state string, errCode string, nextAt time.Time, e *auditlog.Entry) error {
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE consult.webhook_delivery SET state = $2, attempts = attempts + 1, next_at = $3, last_error = $4 WHERE id = $1`,
			id, state, nextAt, nullStr(errCode)); err != nil {
			return err
		}
		if e != nil {
			return r.audit.Record(ctx, tx, *e)
		}
		return nil
	})
	return wrap("hasil webhook", err)
}

// ---- daftar ----

func (r *repository) ListSessions(ctx context.Context, userID uuid.UUID, status string) ([]SessionSummary, error) {
	rows, err := r.pool.Query(ctx, `SELECT s.id, s.no_rawat, s.status, s.created_at, s.started_at, s.finished_at,
		COALESCE((SELECT string_agg(DISTINCT COALESCE(c.final_code, c.suggested_code), ', ') FROM consult.code_suggestion c
		          WHERE c.session_id = s.id AND c.system = 'ICD10' AND COALESCE(c.final_code, c.suggested_code) IS NOT NULL), '')
		FROM consult.session s WHERE s.user_id = $1 AND ($2 = '' OR s.status = $2) ORDER BY s.created_at DESC`, userID, status)
	if err != nil {
		return nil, wrap("list sesi", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SessionSummary, error) {
		var s SessionSummary
		return s, row.Scan(&s.ID, &s.NoRawat, &s.Status, &s.CreatedAt, &s.StartedAt, &s.FinishedAt, &s.ICD10)
	})
	return out, wrap("scan sesi", err)
}

func (r *repository) LastSessionsByNoRawat(ctx context.Context, userID uuid.UUID) (map[string]SessionRef, error) {
	rows, err := r.pool.Query(ctx, `SELECT DISTINCT ON (no_rawat) no_rawat, id, status FROM consult.session WHERE user_id = $1 ORDER BY no_rawat, created_at DESC`, userID)
	if err != nil {
		return nil, wrap("sesi terakhir", err)
	}
	defer rows.Close()
	out := map[string]SessionRef{}
	for rows.Next() {
		var nr string
		var ref SessionRef
		if err := rows.Scan(&nr, &ref.ID, &ref.Status); err != nil {
			return nil, wrap("scan sesi terakhir", err)
		}
		out[nr] = ref
	}
	return out, wrap("scan sesi terakhir", rows.Err())
}

func (r *repository) DoctorStats(ctx context.Context, userID uuid.UUID, loc *time.Location) (DoctorStats, error) {
	var st DoctorStats
	tz := loc.String()
	err := r.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE (created_at AT TIME ZONE $2)::date = (now() AT TIME ZONE $2)::date),
		count(*) FILTER (WHERE (created_at AT TIME ZONE $2)::date = (now() AT TIME ZONE $2)::date AND status IN ('approved','submitted')),
		count(*) FILTER (WHERE status = 'review') FROM consult.session WHERE user_id = $1`, userID, tz).Scan(&st.Today, &st.Done, &st.Review)
	if err != nil {
		return st, wrap("statistik dokter", err)
	}
	var avg *float64
	if err := r.pool.QueryRow(ctx, `SELECT avg(extract(epoch FROM (n.approved_at - s.finished_at))) FROM consult.session s
		JOIN consult.soap_note n ON n.session_id = s.id AND n.approved_at IS NOT NULL
		WHERE s.user_id = $1 AND s.finished_at IS NOT NULL AND s.created_at > now() - interval '7 days'`, userID).Scan(&avg); err != nil {
		return st, wrap("rata-rata dokumentasi", err)
	}
	if avg != nil {
		v := int(*avg + 0.5)
		st.AvgDocSeconds = &v
	}
	return st, nil
}

func (r *repository) ListSubmissions(ctx context.Context, clientID uuid.UUID, status string, limit, offset int) (int64, []Submission, error) {
	var total int64
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM consult.submission WHERE client_id = $1 AND ($2 = '' OR status = $2)`, clientID, status).Scan(&total); err != nil {
		return 0, nil, wrap("hitung pengiriman", err)
	}
	rows, err := r.pool.Query(ctx, `SELECT sub.id, sub.session_id, s.no_rawat, COALESCE(u.display_name, ''), sub.adapter, sub.status, sub.response_code,
		COALESCE(sub.error_code, ''), sub.submitted_at, s.status,
		EXISTS (SELECT 1 FROM consult.submission x WHERE x.session_id = sub.session_id AND x.status = 'succeeded')
		FROM consult.submission sub JOIN consult.session s ON s.id = sub.session_id LEFT JOIN account.users u ON u.id = s.user_id
		WHERE sub.client_id = $1 AND ($2 = '' OR sub.status = $2) ORDER BY sub.submitted_at DESC, sub.id LIMIT $3 OFFSET $4`, clientID, status, limit, offset)
	if err != nil {
		return 0, nil, wrap("list pengiriman", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Submission, error) {
		var s Submission
		return s, row.Scan(&s.ID, &s.SessionID, &s.NoRawat, &s.Doctor, &s.Adapter, &s.Status, &s.ResponseCode, &s.ErrorCode, &s.SubmittedAt, &s.SessionStatus, &s.EverSucceeded)
	})
	return total, out, wrap("scan pengiriman", err)
}

func (r *repository) SubmissionSession(ctx context.Context, clientID, subID uuid.UUID) (Session, bool, error) {
	var s Session
	var ever bool
	err := r.pool.QueryRow(ctx, `SELECT s.id, s.client_id, s.user_id, s.no_rawat, s.status, s.started_at, s.finished_at, s.created_at,
		EXISTS (SELECT 1 FROM consult.submission x WHERE x.session_id = s.id AND x.status = 'succeeded')
		FROM consult.submission sub JOIN consult.session s ON s.id = sub.session_id WHERE sub.id = $1 AND sub.client_id = $2`, subID, clientID).
		Scan(&s.ID, &s.ClientID, &s.UserID, &s.NoRawat, &s.Status, &s.StartedAt, &s.FinishedAt, &s.CreatedAt, &ever)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, false, ErrSubmissionNotFound
	}
	return s, ever, wrap("sesi pengiriman", err)
}
