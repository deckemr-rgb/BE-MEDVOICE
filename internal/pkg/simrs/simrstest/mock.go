// Package simrstest berisi adapter SIMRS tiruan untuk unit test. TIDAK didaftarkan di server: antrean aplikasi berasal
// dari database (adapter "internal", fitur visits) atau dari SIMRS sungguhan.
package simrstest

import (
	"context"
	"sync"

	"medvoice-server/internal/pkg/simrs"
)

// Mock selalu mengizinkan dan menerima; menyimpan kiriman per idempotency key. Antrean diisi test lewat field Queue.
type Mock struct {
	mu        sync.Mutex
	Submitted map[string]simrs.SubmitRequest
	Queue     simrs.Queue
}

func NewMock() *Mock { return &Mock{Submitted: map[string]simrs.SubmitRequest{}} }

func (*Mock) Name() string { return "mock" }

func (*Mock) VerifyPatientAccess(context.Context, string, string) (bool, error) { return true, nil }

func (m *Mock) SubmitSOAP(_ context.Context, req simrs.SubmitRequest) (simrs.SubmitResult, error) {
	m.mu.Lock()
	m.Submitted[req.IdempotencyKey] = req
	m.mu.Unlock()
	status := 200
	return simrs.SubmitResult{OK: true, HTTPStatus: &status}, nil
}

func (m *Mock) ListQueue(context.Context, string) (simrs.Queue, error) {
	items := make([]simrs.QueueItem, len(m.Queue.Items))
	copy(items, m.Queue.Items)
	return simrs.Queue{Unit: m.Queue.Unit, Items: items}, nil
}

func (m *Mock) PatientInfo(_ context.Context, noRawat string) (*simrs.Patient, error) {
	for _, q := range m.Queue.Items {
		if q.NoRawat == noRawat {
			return &simrs.Patient{Name: q.Name, RM: q.RM, Sex: q.Sex, Age: q.Age, Unit: m.Queue.Unit}, nil
		}
	}
	return nil, nil
}
