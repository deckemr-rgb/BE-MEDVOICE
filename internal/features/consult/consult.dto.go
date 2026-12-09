package consult

import (
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/simrs"
)

// ---- request ----

type ConsentRequest struct {
	Given      bool   `json:"given"`
	RecordedBy string `json:"recorded_by" binding:"required,min=1,max=200" example:"perawat Ani"`
	Note       string `json:"note" binding:"max=1000"`
}

type DoctorRef struct {
	SimrsUserID string `json:"simrs_user_id" binding:"required,max=100"`
	DisplayName string `json:"display_name" binding:"required,max=200"`
}

type CreateSessionRequest struct {
	NoRawat string         `json:"no_rawat" binding:"required,min=1,max=100" example:"2026/10/23/0001"`
	Consent ConsentRequest `json:"consent" binding:"required"`
	// Doctor wajib bila dipanggil kunci API (dokter dikenali lewat kode SIMRS-nya); diabaikan bila login pengguna.
	Doctor *DoctorRef `json:"doctor"`
}

type SentenceRequest struct {
	// ID kalimat lama bila mempertahankan/menyunting kalimat; kosong = kalimat baru.
	ID      string `json:"id" binding:"omitempty,uuid"`
	Section string `json:"section" binding:"required,oneof=S O A P" enums:"S,O,A,P"`
	Text    string `json:"text" binding:"required,min=1,max=4000"`
}

type SOAPRequest struct {
	Sentences []SentenceRequest `json:"sentences" binding:"required,max=400,dive"`
}

type ApproveRequest struct {
	SOAPID             string `json:"soap_id" binding:"required,uuid"`
	AcknowledgeFlagged bool   `json:"acknowledge_flagged"`
}

type CodeRequest struct {
	Reason string `json:"reason,omitempty" binding:"omitempty,oneof=istilah status spesifisitas lainnya"`
	// Code null/kosong = hapus pilihan kode.
	Code *string `json:"code" binding:"omitempty,max=40"`
}

// ---- response ----

type JobResponse struct {
	ID        uuid.UUID `json:"id"`
	Kind      string    `json:"kind" enums:"stt,extract,validate,map_codes,soap"`
	Status    string    `json:"status" enums:"queued,running,succeeded,failed"`
	ErrorCode string    `json:"error_code,omitempty"`
}

type CreatedSessionResponse struct {
	ID     uuid.UUID `json:"id"`
	Status string    `json:"status" example:"recording"`
}

type SessionResponse struct {
	ID         uuid.UUID      `json:"id"`
	Status     string         `json:"status"`
	NoRawat    string         `json:"no_rawat"`
	Jobs       []JobResponse  `json:"jobs"`
	Patient    *simrs.Patient `json:"patient"`
	StartedAt  time.Time      `json:"started_at"`
	FinishedAt *time.Time     `json:"finished_at"`
}

type UploadResponse struct {
	Received []string `json:"received" example:"dokter,pasien"`
}

type FinishResponse struct {
	Status string        `json:"status" example:"processing"`
	Jobs   []JobResponse `json:"jobs"`
}

type SegmentResponse struct {
	AudioReview   string `json:"audio_review,omitempty"`
	AlternateText string `json:"alternate_text,omitempty"`
	RawText       string `json:"raw_text,omitempty"`
	Idx           int    `json:"idx"`
	StartMs       int    `json:"start_ms"`
	EndMs         int    `json:"end_ms"`
	Speaker       string `json:"speaker" enums:"dokter,pasien,tidak_diketahui"`
	Text          string `json:"text"`
}

type TranscriptResponse struct {
	Segments []SegmentResponse `json:"segments"`
	IsEmpty  bool              `json:"is_empty"`
}

type ItemResponse struct {
	DiagnosisRole string    `json:"diagnosis_role,omitempty"`
	ID            uuid.UUID `json:"id"`
	Field         string    `json:"field"`
	Status        string    `json:"status"`
	Teks          string    `json:"teks"`
	Nama          string    `json:"nama,omitempty"`
	Dosis         string    `json:"dosis,omitempty"`
	Evidence      string    `json:"evidence"`
	SegmentIdxs   []int     `json:"segment_idxs"`
	StartMs       int       `json:"start_ms"`
	EndMs         int       `json:"end_ms"`
	Verdict       string    `json:"verdict,omitempty" enums:"diterima,ditandai,ditolak"`
	Reasons       []string  `json:"reasons"`
}

type MissedResponse struct {
	Kind    string `json:"kind" enums:"obat,angka_satuan,istilah_vocab"`
	Mention string `json:"mention"`
	StartMs int    `json:"start_ms"`
	EndMs   int    `json:"end_ms"`
}

type CodeResponse struct {
	ID               uuid.UUID   `json:"id"`
	ItemID           uuid.UUID   `json:"item_id"`
	System           string      `json:"system"`
	Candidates       []Candidate `json:"candidates"`
	SuggestedCode    string      `json:"suggested_code,omitempty"`
	SuggestedDisplay string      `json:"suggested_display,omitempty"`
	Confidence       *float64    `json:"confidence"`
	State            string      `json:"state" enums:"saran,terisi,kosong,dipilih_dokter"`
	FinalCode        string      `json:"final_code,omitempty"`
	FinalDisplay     string      `json:"final_display,omitempty"`
	Reason           string      `json:"reason,omitempty"`
	SystemVersion    string      `json:"system_version,omitempty"`
}

type SentenceResponse struct {
	ID              uuid.UUID   `json:"id"`
	Section         string      `json:"section"`
	Idx             int         `json:"idx"`
	Text            string      `json:"text"`
	EvidenceItemIDs []uuid.UUID `json:"evidence_item_ids"`
	IsAISuspicion   bool        `json:"is_ai_suspicion"`
	Flagged         bool        `json:"flagged"`
	Origin          string      `json:"origin" enums:"ai,dokter_edit,dokter_baru"`
	AIText          *string     `json:"ai_text"`
}

type SOAPResponse struct {
	ID         uuid.UUID          `json:"id"`
	Version    int                `json:"version"`
	Source     string             `json:"source" enums:"ai,dokter"`
	Approved   bool               `json:"approved"`
	ApprovedAt *time.Time         `json:"approved_at"`
	Sentences  []SentenceResponse `json:"sentences"`
}

type ReviewResponse struct {
	Session    SessionResponse    `json:"session"`
	Transcript TranscriptResponse `json:"transcript"`
	Items      []ItemResponse     `json:"items"`
	Missed     []MissedResponse   `json:"missed"`
	Codes      []CodeResponse     `json:"codes"`
	SOAP       *SOAPResponse      `json:"soap"`
	// Notices: kode pemberitahuan untuk UI (stt_kosong_isi_manual, json_llm_rusak_isi_manual, kualitas_draft_rendah, ...).
	Notices   []string          `json:"notices"`
	JobErrors map[string]string `json:"job_errors"`
}

type ApproveResponse struct {
	Status string    `json:"status" example:"approved"`
	SOAPID uuid.UUID `json:"soap_id"`
}

type SubmitResponse struct {
	Status       string    `json:"status" example:"submitted"`
	SubmissionID uuid.UUID `json:"submission_id"`
	Idempotent   bool      `json:"idempotent,omitempty"`
}

type WidgetTokenResponse struct {
	Token     string `json:"token"`
	ExpiresIn int    `json:"expires_in"`
	UIPath    string `json:"ui_path"`
}

type LiveSegment struct {
	StartMs int    `json:"start_ms"`
	EndMs   int    `json:"end_ms"`
	Text    string `json:"text"`
}

type LiveResponse struct {
	Text     string        `json:"text"`
	Segments []LiveSegment `json:"segments"`
}

type QueueItemResponse struct {
	simrs.QueueItem
	Session *SessionRefResponse `json:"session"`
}

type SessionRefResponse struct {
	ID     uuid.UUID `json:"id"`
	Status string    `json:"status"`
}

type QueueStats struct {
	Today         int  `json:"today"`
	Done          int  `json:"done"`
	Review        int  `json:"review"`
	AvgDocSeconds *int `json:"avg_doc_seconds"`
}

type QueueResponse struct {
	Supported bool                `json:"supported"`
	Unit      string              `json:"unit,omitempty"`
	Date      string              `json:"date"`
	Items     []QueueItemResponse `json:"items"`
	Stats     QueueStats          `json:"stats"`
}

type SessionSummaryResponse struct {
	ID        uuid.UUID      `json:"id"`
	NoRawat   string         `json:"no_rawat"`
	Status    string         `json:"status"`
	CreatedAt time.Time      `json:"created_at"`
	DurationS *int           `json:"duration_s"`
	ICD10     string         `json:"icd10,omitempty"`
	Patient   *simrs.Patient `json:"patient"`
}

type SessionListResponse struct {
	Total int                      `json:"total"`
	Items []SessionSummaryResponse `json:"items"`
}

type SubmissionResponse struct {
	ID           uuid.UUID `json:"id"`
	SessionID    uuid.UUID `json:"session_id"`
	NoRawat      string    `json:"no_rawat"`
	Doctor       string    `json:"doctor,omitempty"`
	Adapter      string    `json:"adapter"`
	Status       string    `json:"status" enums:"pending,succeeded,failed"`
	ResponseCode *int      `json:"response_code"`
	ErrorCode    string    `json:"error_code,omitempty"`
	SubmittedAt  time.Time `json:"submitted_at"`
	// CanRetry: gagal, sesinya masih berstatus disetujui, dan belum pernah berhasil terkirim.
	CanRetry bool `json:"can_retry"`
}

type SubmissionListResponse struct {
	Total int64                `json:"total"`
	Items []SubmissionResponse `json:"items"`
}

type RetryResponse struct {
	OK           bool      `json:"ok"`
	ErrorCode    string    `json:"error_code,omitempty"`
	SubmissionID uuid.UUID `json:"submission_id"`
}

func toJobResponses(jobs []Job) []JobResponse {
	out := make([]JobResponse, len(jobs))
	for i, j := range jobs {
		out[i] = JobResponse{ID: j.ID, Kind: j.Kind, Status: j.Status, ErrorCode: j.ErrorCode}
	}
	return out
}

func toSOAPResponse(n *SOAPNote) *SOAPResponse {
	if n == nil {
		return nil
	}
	out := &SOAPResponse{ID: n.ID, Version: n.Version, Source: n.Source, Approved: n.ApprovedAt != nil, ApprovedAt: n.ApprovedAt, Sentences: make([]SentenceResponse, len(n.Sentences))}
	for i, s := range n.Sentences {
		ev := s.EvidenceItemIDs
		if ev == nil {
			ev = []uuid.UUID{}
		}
		out.Sentences[i] = SentenceResponse{ID: s.ID, Section: s.Section, Idx: s.Idx, Text: s.Text, EvidenceItemIDs: ev, IsAISuspicion: s.IsAISuspicion,
			Flagged: s.Flagged, Origin: s.Origin, AIText: s.AIText}
	}
	return out
}
