// Package consult adalah inti alur MedVoice: sesi konsultasi (consent -> rekam -> selesai), pipeline asinkron yang
// memanggil ai-backend (STT -> analisis: ekstraksi, validator, pemetaan kode, draf SOAP), review dan persetujuan
// dokter, lalu pengiriman ke SIMRS lewat adapter. Fitur ini memiliki seluruh tabel di skema consult.
//
// Kecerdasan tidak ada di sini: server ini mengirim audio/segmen ke ai-backend dan menyimpan hasilnya; keputusan
// akhir selalu di tangan dokter. Isi transkrip/SOAP tidak pernah masuk log atau audit; hanya id, versi, jumlah, kode galat.
package consult

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/aiclient"
	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
)

// Status sesi.
const (
	StatusRecording  = "recording"
	StatusProcessing = "processing"
	StatusReview     = "review"
	StatusApproved   = "approved"
	StatusSubmitted  = "submitted"
	StatusFailed     = "failed"
	StatusCancelled  = "cancelled"
)

var SessionStatuses = []string{StatusRecording, StatusProcessing, StatusReview, StatusApproved, StatusSubmitted, StatusFailed, StatusCancelled}

// EditableStatuses: SOAP boleh disunting/disetujui (termasuk failed: dokter mengisi manual).
var EditableStatuses = []string{StatusReview, StatusFailed}

// Jenis job pipeline, berurutan. Dipertahankan agar UI menampilkan tahapan walau analisis dilakukan satu panggilan ke ai-backend.
var JobKinds = []string{"stt", "extract", "validate", "map_codes", "soap"}

const (
	JobQueued    = "queued"
	JobRunning   = "running"
	JobSucceeded = "succeeded"
	JobFailed    = "failed"
)

// Pembicara segmen; nama berkas audio (dokter/pasien/mixed) menentukan pembicara.
const (
	SpeakerDoctor  = "dokter"
	SpeakerPatient = "pasien"
	SpeakerUnknown = "tidak_diketahui"
)

var ChannelSpeaker = map[string]string{"dokter": SpeakerDoctor, "pasien": SpeakerPatient, "mixed": SpeakerUnknown}

// Putusan validator (dari ai-backend).
const (
	VerdictAccepted = "diterima"
	VerdictFlagged  = "ditandai"
	VerdictRejected = "ditolak"
)

// Keadaan saran kode.
const (
	CodeStateSuggested = "saran"
	CodeStateFilled    = "terisi"
	CodeStateEmpty     = "kosong"
	CodeStateChosen    = "dipilih_dokter"
)

var CodeSystems = []string{"ICD10", "KFA", "LOINC", "ICD9CM", "KPTL"}

// EmptyText adalah kalimat pengisi bagian SOAP yang tidak punya butir.
const EmptyText = "Tidak disebutkan"

// SectionsSOAP: urutan bagian.
const SectionsSOAP = "SOAP"

var AllowedAudioExt = map[string]bool{".webm": true, ".wav": true, ".mp3": true, ".m4a": true, ".ogg": true, ".opus": true, ".flac": true}

const MaxLiveChunkBytes = 5 << 20

// ---- entitas ----

type Session struct {
	ID         uuid.UUID
	ClientID   uuid.UUID
	UserID     uuid.UUID
	NoRawat    string
	Status     string
	StartedAt  time.Time
	FinishedAt *time.Time
	CreatedAt  time.Time
}

type Consent struct {
	RecordedBy string
	Note       string
}

type Job struct {
	ID        uuid.UUID
	SessionID uuid.UUID
	Kind      string
	Status    string
	ErrorCode string
}

type Segment struct {
	AudioReview   string
	AlternateText string
	RawText       string
	Idx           int
	StartMs       int
	EndMs         int
	Speaker       string
	Text          string
}

type TranscriptInfo struct {
	ID       uuid.UUID
	IsEmpty  bool
	PurgedAt *time.Time
}

// Item adalah butir ekstraksi klinis beserta putusan validator.
type Item struct {
	ID          uuid.UUID
	Seq         int
	Field       string
	Status      string
	Teks        string
	Nama        string
	Dosis       string
	Evidence    string
	SegmentIdxs []int
	StartMs     int
	EndMs       int
	Verdict     string
	Reasons     []string
}

type Missed struct {
	Kind       string
	Mention    string
	SegmentIdx int
	StartMs    int
	EndMs      int
}

type ExtractionInfo struct {
	ID         uuid.UUID
	Manual     bool
	LowQuality bool
	Dropped    int
}

type Sentence struct {
	ID              uuid.UUID
	Section         string
	Idx             int
	Text            string
	EvidenceItemIDs []uuid.UUID
	IsAISuspicion   bool
	Flagged         bool
	Origin          string // ai | dokter_edit | dokter_baru
	AIText          *string
}

type SOAPNote struct {
	ID         uuid.UUID
	Version    int
	Source     string // ai | dokter
	ApprovedAt *time.Time
	Sentences  []Sentence
}

type Candidate = aiclient.Candidate

type CodeSuggestion struct {
	ID               uuid.UUID
	ItemID           uuid.UUID
	System           string
	SystemVersion    string
	Candidates       []Candidate
	SuggestedCode    string
	SuggestedDisplay string
	Confidence       *float64
	State            string
	Reason           string
	FinalCode        string
	FinalDisplay     string
}

type Submission struct {
	ID            uuid.UUID
	SessionID     uuid.UUID
	NoRawat       string
	Doctor        string
	Adapter       string
	Status        string
	ResponseCode  *int
	ErrorCode     string
	SubmittedAt   time.Time
	SessionStatus string
	EverSucceeded bool
}

type SessionSummary struct {
	ID         uuid.UUID
	NoRawat    string
	Status     string
	CreatedAt  time.Time
	StartedAt  time.Time
	FinishedAt *time.Time
	ICD10      string
}

type SessionRef struct {
	ID     uuid.UUID
	Status string
}

type DoctorStats struct {
	Today         int
	Done          int
	Review        int
	AvgDocSeconds *int
}

// WebhookDelivery adalah satu baris outbox beserta data yang dibutuhkan untuk mengirimnya.
type WebhookDelivery struct {
	ID         uuid.UUID
	ClientID   uuid.UUID
	SessionID  uuid.UUID
	Event      string
	Attempts   int
	WebhookURL string
	Status     string
	Jobs       map[string]string
}

// Scope: siapa yang melihat sesi. UserID uuid.Nil = kunci API (semua sesi RS); TokenSID = token widget (satu sesi).
type Scope struct {
	ClientID uuid.UUID
	UserID   uuid.UUID
	TokenSID uuid.UUID
}

// ---- kontrak repository ----

type NewTranscript struct {
	ClientID   uuid.UUID
	SessionID  uuid.UUID
	Model      string
	Language   string
	Segments   []Segment
	PurgeAfter time.Time
	// AudioDeleted: audio asli sudah dihapus (bukan mode KEEP_AUDIO).
	AudioDeleted bool
}

// AnalysisResult adalah hasil ai-backend yang siap disimpan: butir, sebutan terlewat, saran kode (merujuk butir lewat
// indeks), dan draf SOAP (merujuk butir lewat indeks). Repository mengubah indeks menjadi id setelah menyisipkan butir.
type AnalysisResult struct {
	ClientID      uuid.UUID
	SessionID     uuid.UUID
	TranscriptID  uuid.UUID
	Model         string
	PromptVersion string
	ParseAttempts int
	Manual        bool
	Dropped       int
	LowQuality    bool
	Items         []Item
	Missed        []Missed
	Codes         []NewSuggestion // ItemIndex merujuk Items
	SOAP          []NewSentence   // EvidenceItemIndexes merujuk Items
}

type NewSuggestion struct {
	ItemIndex        int
	System           string
	SystemVersion    string
	Candidates       []Candidate
	SuggestedCode    string
	SuggestedDisplay string
	Confidence       *float64
	State            string
	Reason           string
	FinalCode        string
}

type NewSentence struct {
	Section             string
	Idx                 int
	Text                string
	EvidenceItemIndexes []int
	IsAISuspicion       bool
	Flagged             bool
}

type NewSubmission struct {
	ClientID     uuid.UUID
	SessionID    uuid.UUID
	SOAPID       uuid.UUID
	Adapter      string
	OK           bool
	ResponseCode *int
	ErrorCode    string
}

type Repository interface {
	CreateSession(ctx context.Context, s *Session, consent Consent, e auditlog.Entry) error
	GetSession(ctx context.Context, sc Scope, id uuid.UUID) (Session, error)
	CountSessionsThisMonth(ctx context.Context, clientID uuid.UUID) (int, error)
	ListJobs(ctx context.Context, sessionID uuid.UUID) ([]Job, error)
	GetJob(ctx context.Context, id uuid.UUID) (Job, error)
	// Finish: status -> processing, buat 5 job antre, catat audit; satu transaksi.
	Finish(ctx context.Context, s Session, e auditlog.Entry) error
	SetStatus(ctx context.Context, sessionID uuid.UUID, status string) error
	Audit(ctx context.Context, e auditlog.Entry) error

	LatestTranscript(ctx context.Context, sessionID uuid.UUID) (*TranscriptInfo, error)
	Segments(ctx context.Context, transcriptID uuid.UUID) ([]Segment, error)
	LatestExtraction(ctx context.Context, sessionID uuid.UUID) (*ExtractionInfo, error)
	Items(ctx context.Context, extractionID uuid.UUID) ([]Item, error)
	MissedItems(ctx context.Context, extractionID uuid.UUID) ([]Missed, error)
	Codes(ctx context.Context, sessionID uuid.UUID) ([]CodeSuggestion, error)
	LatestSOAP(ctx context.Context, sessionID uuid.UUID) (*SOAPNote, error)
	ApprovedSOAP(ctx context.Context, sessionID uuid.UUID) (*SOAPNote, error)
	// SaveSOAP menyimpan versi dokter baru (versi dihitung dalam transaksi) dan mengembalikannya.
	SaveSOAP(ctx context.Context, clientID, sessionID, userID uuid.UUID, sentences []Sentence, e auditlog.Entry) (SOAPNote, error)
	Approve(ctx context.Context, sessionID, soapID, userID uuid.UUID, e auditlog.Entry) error
	GetSuggestion(ctx context.Context, sessionID, id uuid.UUID) (CodeSuggestion, error)
	SetFinalCode(ctx context.Context, id uuid.UUID, code, display string, userID uuid.UUID, e auditlog.Entry) error
	SucceededSubmission(ctx context.Context, sessionID uuid.UUID) (uuid.UUID, bool, error)
	// RecordSubmission mencatat hasil kirim; bila OK status sesi -> submitted. Trigger DB menolak SOAP yang belum disetujui.
	RecordSubmission(ctx context.Context, sub NewSubmission, e auditlog.Entry) (uuid.UUID, error)
	DoctorSimrsID(ctx context.Context, userID uuid.UUID) (string, error)
	EnqueueWebhook(ctx context.Context, clientID, sessionID uuid.UUID, event string) error

	// pipeline (dipanggil worker)
	ClaimNext(ctx context.Context) (sessionID, clientID uuid.UUID, ok bool, err error)
	SetJob(ctx context.Context, sessionID uuid.UUID, kind, status, errorCode string) error
	ClientRetentionDays(ctx context.Context, clientID uuid.UUID) (*int, error)
	SaveTranscript(ctx context.Context, t NewTranscript, e auditlog.Entry) (uuid.UUID, error)
	// MarkAudioDeleted mencatat bahwa audio sesi sudah dihapus padahal transkripnya tidak jadi tersimpan (transkripsi
	// gagal): penanda di sesi dan entri audit ditulis dalam satu transaksi.
	MarkAudioDeleted(ctx context.Context, sessionID uuid.UUID, e auditlog.Entry) error
	// SaveAnalysis menyimpan ekstraksi, butir, sebutan terlewat, saran kode, dan draf SOAP (versi AI) dalam satu transaksi.
	SaveAnalysis(ctx context.Context, a AnalysisResult, e auditlog.Entry) error

	// retensi & outbox
	PurgeExpired(ctx context.Context, clientID uuid.UUID) (int, error)
	ApplyRetention(ctx context.Context, clientID uuid.UUID, days int) (int64, error)
	ClaimWebhooks(ctx context.Context, limit int, lease time.Duration) ([]WebhookDelivery, error)
	WebhookResult(ctx context.Context, id uuid.UUID, state string, errCode string, nextAt time.Time, e *auditlog.Entry) error

	// daftar untuk UI dokter dan admin
	ListSessions(ctx context.Context, userID uuid.UUID, status string) ([]SessionSummary, error)
	LastSessionsByNoRawat(ctx context.Context, userID uuid.UUID) (map[string]SessionRef, error)
	DoctorStats(ctx context.Context, userID uuid.UUID, loc *time.Location) (DoctorStats, error)
	ListSubmissions(ctx context.Context, clientID uuid.UUID, status string, limit, offset int) (int64, []Submission, error)
	SubmissionSession(ctx context.Context, clientID, subID uuid.UUID) (Session, bool, error)
}

// ---- kontrak layanan luar ----

// AI dipenuhi *aiclient.Client (ai-backend).
type AI interface {
	Transcribe(ctx context.Context, path string, mode aiclient.Mode) (aiclient.TranscribeResult, error)
	Analyze(ctx context.Context, req aiclient.AnalyzeRequest) (aiclient.AnalyzeResult, error)
	CodeExists(ctx context.Context, system, code string) (*aiclient.CodeRef, error)
	Reference(ctx context.Context, system, code string) (*aiclient.CodeReference, error)
	SearchCodes(ctx context.Context, system, q string, limit int) ([]aiclient.CodeRef, error)
	Warmup(ctx context.Context)
	Unload(ctx context.Context)
	StreamURL() string
	StreamHeader() http.Header
}

// Users dipenuhi service users (kunci API membuat sesi atas nama dokter SIMRS).
type Users interface {
	UpsertSimrsUser(ctx context.Context, clientID uuid.UUID, simrsUserID, displayName string) (uuid.UUID, error)
}

// Tokens dipenuhi service auth (token widget).
type Tokens interface {
	IssueWidgetToken(userID, clientID, sessionID uuid.UUID) (string, time.Duration, error)
}

// ---- error ----

var (
	ErrSessionNotFound       = apperror.NotFound("SESSION_NOT_FOUND", "sesi tidak ditemukan")
	ErrJobNotFound           = apperror.NotFound("JOB_NOT_FOUND", "job tidak ditemukan")
	ErrSuggestionNotFound    = apperror.NotFound("CODE_SUGGESTION_NOT_FOUND", "saran kode tidak ditemukan")
	ErrSubmissionNotFound    = apperror.NotFound("SUBMISSION_NOT_FOUND", "pengiriman tidak ditemukan")
	ErrScopedCannotCreate    = apperror.Forbidden("SESSION_SCOPED_TOKEN", "token widget tidak dapat membuat sesi")
	ErrConsentRequired       = apperror.Invalid("SESSION_CONSENT_REQUIRED", "persetujuan pasien wajib tercatat sebelum merekam")
	ErrDoctorRequired        = apperror.Invalid("SESSION_DOCTOR_REQUIRED", "kunci API harus menyertakan dokter (simrs_user_id, display_name)")
	ErrPatientAccessDenied   = apperror.Forbidden("SESSION_PATIENT_ACCESS_DENIED", "dokter tidak berhak atas pasien ini menurut SIMRS")
	ErrMonthlyQuotaExceeded  = apperror.TooManyRequests("SESSION_MONTHLY_QUOTA_EXCEEDED", "kuota sesi bulan ini sudah habis")
	ErrNotRecording          = apperror.Conflict("SESSION_NOT_RECORDING", "sesi tidak sedang merekam")
	ErrNotEditable           = apperror.Conflict("SESSION_NOT_EDITABLE", "sesi tidak dalam tahap review")
	ErrNotApproved           = apperror.Conflict("SESSION_NOT_APPROVED", "SOAP belum disetujui dokter")
	ErrAlreadySubmitted      = apperror.Conflict("SESSION_ALREADY_SUBMITTED", "sesi sudah berhasil terkirim ke SIMRS")
	ErrNotLatestVersion      = apperror.Conflict("SOAP_NOT_LATEST_VERSION", "bukan versi SOAP terbaru; muat ulang")
	ErrDoctorVersionRequired = apperror.Conflict("SOAP_DOCTOR_VERSION_REQUIRED", "dokter harus menyimpan/menyunting SOAP sebelum menyetujui")
	ErrSOAPEmpty             = apperror.Conflict("SOAP_EMPTY", "SOAP kosong tidak dapat disetujui")
	ErrFlaggedNotAcked       = apperror.Conflict("SOAP_FLAGGED_NOT_ACKNOWLEDGED", "ada kalimat bertanda; konfirmasi dulu (acknowledge_flagged)")
	ErrCodeNotInTerminology  = apperror.Invalid("CODE_NOT_IN_TERMINOLOGY", "kode tidak ada di tabel resmi")
	ErrTerminologyQuery      = apperror.Invalid("TERMINOLOGY_QUERY_INVALID", "sistem kode tidak dikenal atau kata kunci kurang dari 2 karakter")
	ErrUnsupportedAudio      = apperror.UnsupportedMedia("AUDIO_UNSUPPORTED_TYPE", "format audio tidak didukung")
	ErrAudioTooLarge         = apperror.PayloadTooLarge("AUDIO_TOO_LARGE", "berkas audio melebihi batas")
	ErrNoAudio               = apperror.Invalid("AUDIO_MISSING", "tidak ada berkas audio (dokter/pasien/mixed)")
	ErrChunkTooLarge         = apperror.PayloadTooLarge("AUDIO_CHUNK_TOO_LARGE", "potongan audio melebihi 5 MB")
	ErrAIUnavailable         = apperror.Unavailable("AI_UNAVAILABLE", "layanan AI (ai-backend) tidak tersedia")
	ErrAPIKeyRequired        = apperror.Forbidden("API_KEY_REQUIRED", "endpoint ini hanya untuk kunci API")
	ErrInvalidStatus         = apperror.Invalid("SESSION_STATUS_INVALID", "status sesi tidak dikenal")
	ErrSubmissionStatus      = apperror.Invalid("SUBMISSION_STATUS_INVALID", "status pengiriman tidak dikenal")
	ErrSimrsSubmitFailed     = apperror.BadGateway("SIMRS_SUBMIT_FAILED", "SIMRS menolak atau tidak dapat dihubungi")
	ErrAdapterUnknown        = apperror.Unavailable("ADAPTER_UNKNOWN", "adapter SIMRS rumah sakit ini tidak terpasang")
)
