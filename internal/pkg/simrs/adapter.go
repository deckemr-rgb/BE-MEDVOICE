// Package simrs memuat antarmuka adapter SIMRS. Engine TIDAK menulis ke SIMRS langsung; semua lewat adapter.
// Satu adapter per SIMRS; dipilih per RS lewat kolom tenant.client.simrs_adapter.
package simrs

import (
	"context"
	"sort"
	"sync"

	"github.com/google/uuid"
)

// SOAPPayload adalah SOAP final (sudah disetujui dokter) yang dikirim ke SIMRS: kalimat per bagian dan kode final.
type SOAPPayload struct {
	S     []string `json:"S"`
	O     []string `json:"O"`
	A     []string `json:"A"`
	P     []string `json:"P"`
	Codes []Code   `json:"codes"`
}

type Code struct {
	System  string `json:"system"`
	Code    string `json:"code"`
	Display string `json:"display,omitempty"`
}

type SubmitRequest struct {
	NoRawat        string
	DoctorSimrsID  string
	SOAP           SOAPPayload
	IdempotencyKey string
}

// SubmitResult: ErrorCode hanya kode singkat tanpa data pasien.
type SubmitResult struct {
	OK         bool
	HTTPStatus *int
	ErrorCode  string
}

// Adapter adalah kontrak minimal setiap SIMRS.
type Adapter interface {
	Name() string
	// VerifyPatientAccess: apakah dokter ini berhak atas pasien/no_rawat ini.
	VerifyPatientAccess(ctx context.Context, doctorSimrsID, noRawat string) (bool, error)
	// SubmitSOAP menyimpan SOAP final yang sudah disetujui. Galat transport dikembalikan sebagai error; penolakan
	// SIMRS sebagai SubmitResult{OK:false}.
	SubmitSOAP(ctx context.Context, req SubmitRequest) (SubmitResult, error)
}

// Kemampuan opsional (UI antrean/riwayat). Adapter yang tidak mengimplementasikannya tetap valid: UI jatuh ke "sesi manual".

type QueueItem struct {
	NoRawat   string `json:"no_rawat"`
	Time      string `json:"time"`
	Name      string `json:"name"`
	RM        string `json:"rm"`
	Sex       string `json:"sex"`
	Age       int    `json:"age"`
	Complaint string `json:"complaint"`
	// State: menunggu | belum_hadir (dari SIMRS); engine menimpanya dengan diperiksa/selesai menurut sesi MedVoice.
	State string `json:"state"`
}

type Queue struct {
	Unit  string
	Items []QueueItem
}

type QueueLister interface {
	ListQueue(ctx context.Context, doctorSimrsID string) (Queue, error)
}

type Patient struct {
	Name string `json:"name"`
	RM   string `json:"rm"`
	Sex  string `json:"sex"`
	Age  int    `json:"age"`
	Unit string `json:"unit"`
}

type PatientLookup interface {
	// PatientInfo mengembalikan nil bila tidak dikenal.
	PatientInfo(ctx context.Context, noRawat string) (*Patient, error)
}

// Registry: adapter yang terpasang, dicari menurut nama.
type Registry struct {
	mu       sync.RWMutex
	adapters map[string]Adapter
}

func NewRegistry(adapters ...Adapter) *Registry {
	r := &Registry{adapters: map[string]Adapter{}}
	for _, a := range adapters {
		r.Register(a)
	}
	return r
}

func (r *Registry) Register(a Adapter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.adapters[a.Name()] = a
}

func (r *Registry) Get(name string) (Adapter, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.adapters[name]
	return a, ok
}

func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.adapters))
	for n := range r.adapters {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// PatientOf membaca info pasien bila adapter mendukung; gangguan SIMRS menghasilkan nil (UI tetap jalan tanpa nama).
func PatientOf(ctx context.Context, a Adapter, noRawat string) *Patient {
	pl, ok := a.(PatientLookup)
	if !ok {
		return nil
	}
	p, err := pl.PatientInfo(ctx, noRawat)
	if err != nil {
		return nil
	}
	return p
}

// Konteks RS: satu adapter melayani banyak RS, jadi pemanggil menaruh RS yang sedang dilayani di context sebelum
// memanggil adapter. Adapter yang datanya per RS (antrean dari database, konfigurasi SIMRS per RS) membacanya dari sini.

type clientKey struct{}

// WithClient menandai RS (tenant.client.id) yang sedang dilayani pada context.
func WithClient(ctx context.Context, clientID uuid.UUID) context.Context {
	return context.WithValue(ctx, clientKey{}, clientID)
}

// ClientFrom mengembalikan RS yang ditaruh WithClient; false bila tidak ada.
func ClientFrom(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(clientKey{}).(uuid.UUID)
	return id, ok && id != uuid.Nil
}
