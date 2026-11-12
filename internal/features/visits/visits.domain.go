// Package visits mengelola unit/poli dan antrean kunjungan pasien per rumah sakit, dan menyediakan adapter SIMRS
// bawaan "internal" yang membaca antrean itu dari database. Sumber datanya dua: petugas RS lewat halaman admin
// (/admin/units, /admin/visits) atau SIMRS lewat kunci API (POST /visits/sync).
//
// Tabel visit.entry memuat identitas pasien. Catatan audit dan log dari paket ini hanya berisi id dan jumlah.
package visits

import (
	"context"
	"regexp"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
)

// AdapterName adalah nama adapter bawaan pada tenant.client.simrs_adapter.
const AdapterName = "internal"

const (
	StateWaiting   = "menunggu"
	StateAbsent    = "belum_hadir"
	StateCancelled = "batal"

	dateLayout = "2006-01-02"
	// MaxSyncItems: batas kunjungan per panggilan sinkronisasi.
	MaxSyncItems = 500
	// viewAuditEvery: jarak minimal antar catatan audit "melihat daftar kunjungan" untuk pengguna dan tanggal yang sama.
	viewAuditEvery = 5 * time.Minute
)

var timeRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// Unit adalah satu poli/unit layanan milik RS.
type Unit struct {
	ID        uuid.UUID
	ClientID  uuid.UUID
	Name      string
	Active    bool
	CreatedAt time.Time
}

// Entry adalah satu kunjungan pasien pada antrean. Tanggal berformat YYYY-MM-DD, jam HH:MM (boleh kosong).
type Entry struct {
	ID            uuid.UUID
	ClientID      uuid.UUID
	UnitID        uuid.UUID
	UnitName      string
	DoctorID      uuid.UUID
	DoctorName    string
	DoctorSimrsID string
	NoRawat       string
	VisitDate     string
	VisitTime     string
	PatientName   string
	PatientRM     string
	Sex           string
	BirthDate     string
	Complaint     string
	State         string
}

// Doctor adalah pengguna yang bisa ditugaskan pada kunjungan (hanya yang perlu untuk memilih: tanpa email/NIP).
type Doctor struct {
	ID          uuid.UUID `json:"id"`
	DisplayName string    `json:"display_name"`
	SimrsUserID string    `json:"simrs_user_id"`
	Title       string    `json:"title,omitempty"`
}

// EntryFilter menyaring daftar kunjungan satu RS pada satu tanggal; uuid.Nil = tanpa saringan.
type EntryFilter struct {
	ClientID uuid.UUID
	Date     string
	UnitID   uuid.UUID
	DoctorID uuid.UUID
}

type Repository interface {
	ListUnits(ctx context.Context, clientID uuid.UUID) ([]Unit, error)
	CreateUnit(ctx context.Context, u *Unit, e auditlog.Entry) error
	UpdateUnit(ctx context.Context, u Unit, e auditlog.Entry) error
	GetUnit(ctx context.Context, clientID, id uuid.UUID) (Unit, error)
	// EnsureUnit mengembalikan id unit bernama name (tanpa membedakan huruf besar/kecil), membuatnya bila belum ada.
	EnsureUnit(ctx context.Context, clientID uuid.UUID, name string) (uuid.UUID, error)

	ListEntries(ctx context.Context, f EntryFilter) ([]Entry, error)
	GetEntry(ctx context.Context, clientID, id uuid.UUID) (Entry, error)
	CreateEntry(ctx context.Context, en *Entry, e auditlog.Entry) error
	UpdateEntry(ctx context.Context, en Entry, e auditlog.Entry) error
	// UpsertEntry menyimpan kunjungan menurut (RS, no_rawat); dipakai sinkronisasi dari SIMRS.
	UpsertEntry(ctx context.Context, en Entry) error
	// ListDoctors: pengguna aktif RS yang perannya boleh merekam konsultasi (izin session:record), urut nama.
	ListDoctors(ctx context.Context, clientID uuid.UUID) ([]Doctor, error)
	// DoctorBySimrsID mencari pengguna aktif RS menurut kode dokter di SIMRS.
	DoctorBySimrsID(ctx context.Context, clientID uuid.UUID, simrsUserID string) (uuid.UUID, bool, error)

	// PurgeOlderThan menghapus kunjungan yang tanggalnya lebih tua dari masa simpan RS-nya (tenant.client.retention_days,
	// atau defaultDays bila RS tidak mengaturnya) dan mengembalikan jumlah yang terhapus per RS.
	PurgeOlderThan(ctx context.Context, defaultDays int) (map[uuid.UUID]int, error)
	// RecordAudit mencatat kejadian tanpa perubahan data tunggal (ringkasan sinkronisasi).
	RecordAudit(ctx context.Context, e auditlog.Entry) error

	// Dipakai adapter "internal".
	QueueForDoctor(ctx context.Context, clientID uuid.UUID, doctorSimrsID, date string) ([]Entry, error)
	EntryByNoRawat(ctx context.Context, clientID uuid.UUID, noRawat string) (Entry, bool, error)
}

type Service interface {
	ListUnits(ctx context.Context, clientID uuid.UUID) (UnitListResponse, error)
	CreateUnit(ctx context.Context, by auditlog.Actor, req UnitRequest) (UnitResponse, error)
	UpdateUnit(ctx context.Context, by auditlog.Actor, id uuid.UUID, req UnitPatch) (UnitResponse, error)

	// ListEntries mencatat audit "visit.list_viewed" (siapa melihat daftar pasien tanggal berapa), paling sering sekali per
	// viewAuditEvery untuk pengguna dan tanggal yang sama supaya pemuatan ulang halaman tidak membanjiri audit.
	ListEntries(ctx context.Context, by auditlog.Actor, q EntryQuery) (EntryListResponse, error)
	// ListDoctors: dokter yang bisa dipilih pada form pendaftaran kunjungan.
	ListDoctors(ctx context.Context, clientID uuid.UUID) (DoctorListResponse, error)
	CreateEntry(ctx context.Context, by auditlog.Actor, req EntryRequest) (EntryResponse, error)
	UpdateEntry(ctx context.Context, by auditlog.Actor, id uuid.UUID, req EntryPatch) (EntryResponse, error)
	// Sync: SIMRS (kunci API) mengirim kunjungan; tiap butir disimpan menurut no_rawat, butir yang salah dilaporkan per indeks.
	Sync(ctx context.Context, by auditlog.Actor, req SyncRequest) (SyncResponse, error)
	// PurgeExpired menghapus kunjungan (identitas pasien) yang sudah lewat masa simpan; dipanggil berkala oleh worker.
	PurgeExpired(ctx context.Context) (int, error)
}

var (
	ErrUnitNotFound   = apperror.NotFound("VISIT_UNIT_NOT_FOUND", "unit tidak ditemukan")
	ErrUnitNameTaken  = apperror.Conflict("VISIT_UNIT_NAME_TAKEN", "nama unit sudah dipakai di rumah sakit ini")
	ErrUnitNameBad    = apperror.Invalid("VISIT_UNIT_NAME_INVALID", "nama unit wajib diisi (maksimal 80 karakter)")
	ErrUnitInvalid    = apperror.Invalid("VISIT_UNIT_INVALID", "unit tidak dikenal di rumah sakit ini")
	ErrUnitInactive   = apperror.Conflict("VISIT_UNIT_INACTIVE", "unit sudah dinonaktifkan")
	ErrDoctorInvalid  = apperror.Invalid("VISIT_DOCTOR_INVALID", "dokter tidak dikenal di rumah sakit ini")
	ErrEntryNotFound  = apperror.NotFound("VISIT_NOT_FOUND", "kunjungan tidak ditemukan")
	ErrNoRawatTaken   = apperror.Conflict("VISIT_NO_RAWAT_TAKEN", "nomor rawat sudah terdaftar di rumah sakit ini")
	ErrNoRawatInvalid = apperror.Invalid("VISIT_NO_RAWAT_INVALID", "nomor rawat wajib diisi (maksimal 100 karakter)")
	ErrPatientInvalid = apperror.Invalid("VISIT_PATIENT_INVALID", "nama pasien dan nomor rekam medis wajib diisi")
	ErrSexInvalid     = apperror.Invalid("VISIT_SEX_INVALID", "jenis kelamin harus L atau P")
	ErrDateInvalid    = apperror.Invalid("VISIT_DATE_INVALID", "tanggal harus berformat YYYY-MM-DD")
	ErrTimeInvalid    = apperror.Invalid("VISIT_TIME_INVALID", "jam harus berformat HH:MM")
	ErrBirthInvalid   = apperror.Invalid("VISIT_BIRTH_DATE_INVALID", "tanggal lahir tidak valid (YYYY-MM-DD, tidak setelah tanggal kunjungan)")
	ErrComplaintLong  = apperror.Invalid("VISIT_COMPLAINT_TOO_LONG", "keluhan maksimal 300 karakter")
	ErrStateInvalid   = apperror.Invalid("VISIT_STATE_INVALID", "status harus menunggu, belum_hadir, atau batal")
	ErrSyncTooLarge   = apperror.Invalid("VISIT_SYNC_TOO_LARGE", "maksimal 500 kunjungan per panggilan")
)
