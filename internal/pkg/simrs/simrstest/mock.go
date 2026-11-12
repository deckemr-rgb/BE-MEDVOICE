package simrs

import (
	"context"
	"sync"
)

const mockUnit = "Poli Umum"

// Data contoh (BUKAN pasien nyata) untuk antrean pada lingkungan dev/demo.
var mockQueue = []QueueItem{
	{"2026/10/23/0001", "08:00", "Budi Santoso", "00-12-45-88", "L", 52, "Kontrol hipertensi", "menunggu"},
	{"2026/10/23/0002", "08:20", "Siti Rahmawati", "00-13-02-17", "P", 45, "Sakit kepala 5 hari", "menunggu"},
	{"2026/10/23/0003", "08:40", "Andi Pratama", "00-09-77-31", "L", 29, "Demam & batuk 3 hari", "menunggu"},
	{"2026/10/23/0004", "09:00", "Dewi Lestari", "00-14-20-05", "P", 34, "Nyeri ulu hati", "menunggu"},
	{"2026/10/23/0005", "09:20", "Rudi Hartono", "00-11-63-90", "L", 61, "Kontrol DM tipe 2", "menunggu"},
	{"2026/10/23/0006", "09:40", "Maya Kusuma", "00-15-08-42", "P", 8, "Ruam kulit", "belum_hadir"},
	{"2026/10/23/0007", "10:00", "Hendra Wijaya", "00-10-34-56", "L", 40, "Nyeri pinggang", "menunggu"},
}

// Mock: adapter uji yang selalu mengizinkan dan menerima; menyimpan kiriman per idempotency key (untuk test).
type Mock struct {
	mu        sync.Mutex
	Submitted map[string]SubmitRequest
}

func NewMock() *Mock { return &Mock{Submitted: map[string]SubmitRequest{}} }

func (*Mock) Name() string { return "mock" }

func (*Mock) VerifyPatientAccess(context.Context, string, string) (bool, error) { return true, nil }

func (m *Mock) SubmitSOAP(_ context.Context, req SubmitRequest) (SubmitResult, error) {
	m.mu.Lock()
	m.Submitted[req.IdempotencyKey] = req
	m.mu.Unlock()
	status := 200
	return SubmitResult{OK: true, HTTPStatus: &status}, nil
}

func (*Mock) ListQueue(context.Context, string) (Queue, error) {
	items := make([]QueueItem, len(mockQueue))
	copy(items, mockQueue)
	return Queue{Unit: mockUnit, Items: items}, nil
}

func (*Mock) PatientInfo(_ context.Context, noRawat string) (*Patient, error) {
	for _, q := range mockQueue {
		if q.NoRawat == noRawat {
			return &Patient{Name: q.Name, RM: q.RM, Sex: q.Sex, Age: q.Age, Unit: mockUnit}, nil
		}
	}
	return nil, nil
}
