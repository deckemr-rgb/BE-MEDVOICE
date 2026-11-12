package visits

import (
	"context"
	"errors"
	"strings"
	"time"

	"medvoice-server/internal/pkg/simrs"
)

// Adapter adalah adapter SIMRS bawaan ("internal"): antrean dan data pasien dibaca dari tabel visit.entry milik RS yang
// sedang dilayani (simrs.ClientFrom). Dipakai RS yang belum punya adapter SIMRS sendiri, atau yang SIMRS-nya mengirim
// antrean lewat POST /visits/sync.
type Adapter struct {
	repo Repository
	loc  *time.Location
	now  func() time.Time
}

func NewAdapter(repo Repository, loc *time.Location) *Adapter {
	if loc == nil {
		loc = time.UTC
	}
	return &Adapter{repo: repo, loc: loc, now: time.Now}
}

var errNoClient = errors.New("visits: adapter internal dipanggil tanpa konteks rumah sakit")

func (*Adapter) Name() string { return AdapterName }

// VerifyPatientAccess: kunjungan yang terdaftar hanya boleh dibuka dokter yang ditugaskan dan belum dibatalkan.
// Nomor rawat yang belum terdaftar diizinkan (sesi manual: dokter mengetik nomor rawat sendiri).
func (a *Adapter) VerifyPatientAccess(ctx context.Context, doctorSimrsID, noRawat string) (bool, error) {
	clientID, ok := simrs.ClientFrom(ctx)
	if !ok {
		return false, errNoClient
	}
	e, found, err := a.repo.EntryByNoRawat(ctx, clientID, strings.TrimSpace(noRawat))
	if err != nil {
		return false, err
	}
	if !found {
		return true, nil
	}
	return e.DoctorSimrsID == doctorSimrsID && e.State != StateCancelled, nil
}

// SubmitSOAP: tidak ada sistem luar. SOAP final sudah tersimpan di database MedVoice (consult), jadi pengiriman dicatat berhasil.
func (*Adapter) SubmitSOAP(context.Context, simrs.SubmitRequest) (simrs.SubmitResult, error) {
	return simrs.SubmitResult{OK: true}, nil
}

// ListQueue: kunjungan hari ini (zona waktu RS) untuk dokter ini, tanpa yang dibatalkan.
func (a *Adapter) ListQueue(ctx context.Context, doctorSimrsID string) (simrs.Queue, error) {
	clientID, ok := simrs.ClientFrom(ctx)
	if !ok {
		return simrs.Queue{}, errNoClient
	}
	today := a.now().In(a.loc).Format(dateLayout)
	rows, err := a.repo.QueueForDoctor(ctx, clientID, doctorSimrsID, today)
	if err != nil {
		return simrs.Queue{}, err
	}
	q := simrs.Queue{Items: make([]simrs.QueueItem, len(rows))}
	var units []string
	seen := map[string]bool{}
	for i, r := range rows {
		q.Items[i] = simrs.QueueItem{NoRawat: r.NoRawat, Time: r.VisitTime, Name: r.PatientName, RM: r.PatientRM, Sex: r.Sex,
			Age: ageOn(r.BirthDate, r.VisitDate), Complaint: r.Complaint, State: r.State}
		if !seen[r.UnitName] {
			seen[r.UnitName] = true
			units = append(units, r.UnitName)
		}
	}
	q.Unit = strings.Join(units, ", ")
	return q, nil
}

func (a *Adapter) PatientInfo(ctx context.Context, noRawat string) (*simrs.Patient, error) {
	clientID, ok := simrs.ClientFrom(ctx)
	if !ok {
		return nil, errNoClient
	}
	e, found, err := a.repo.EntryByNoRawat(ctx, clientID, noRawat)
	if err != nil || !found {
		return nil, err
	}
	return &simrs.Patient{Name: e.PatientName, RM: e.PatientRM, Sex: e.Sex, Age: ageOn(e.BirthDate, e.VisitDate), Unit: e.UnitName}, nil
}
