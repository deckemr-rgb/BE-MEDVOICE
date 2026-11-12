package visits

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
)

type service struct {
	repo Repository
	loc  *time.Location
	now  func() time.Time
	// retentionDays: masa simpan bawaan server (hari) untuk RS yang tidak mengaturnya sendiri.
	retentionDays int

	mu     sync.Mutex
	viewed map[string]time.Time // pelaku + tanggal -> kapan terakhir dicatat di audit
}

// NewService: loc adalah zona waktu rumah sakit (menentukan "hari ini" pada antrean); retentionDays adalah masa simpan
// bawaan data kunjungan (sama dengan retensi transkrip).
func NewService(repo Repository, loc *time.Location, retentionDays int) Service {
	if loc == nil {
		loc = time.UTC
	}
	return &service{repo: repo, loc: loc, now: time.Now, retentionDays: retentionDays, viewed: map[string]time.Time{}}
}

// PurgeExpired: identitas pasien tidak disimpan lebih lama dari masa simpan RS. Sesi konsultasi lama tetap ada (dengan
// nomor rawatnya), hanya nama/RM pasien dari antrean yang hilang. Audit mencatat jumlah per RS, tanpa data pasien.
func (s *service) PurgeExpired(ctx context.Context) (int, error) {
	if s.retentionDays < 1 {
		return 0, nil
	}
	gone, err := s.repo.PurgeOlderThan(ctx, s.retentionDays)
	if err != nil {
		return 0, err
	}
	total := 0
	for clientID, n := range gone {
		total += n
		e := auditlog.System(clientID).Entry("visit.purged")
		e.After = map[string]any{"count": n}
		if err := s.repo.RecordAudit(ctx, e); err != nil {
			return total, err
		}
	}
	return total, nil
}

func norm(s string) string { return strings.TrimSpace(s) }

func (s *service) today() string { return s.now().In(s.loc).Format(dateLayout) }

func validDate(d string) bool {
	_, err := time.Parse(dateLayout, d)
	return err == nil
}

// ---- unit

func (s *service) ListUnits(ctx context.Context, clientID uuid.UUID) (UnitListResponse, error) {
	units, err := s.repo.ListUnits(ctx, clientID)
	if err != nil {
		return UnitListResponse{}, err
	}
	out := UnitListResponse{Total: len(units), Items: make([]UnitResponse, len(units))}
	for i, u := range units {
		out.Items[i] = toUnitResponse(u)
	}
	return out, nil
}

func (s *service) CreateUnit(ctx context.Context, by auditlog.Actor, req UnitRequest) (UnitResponse, error) {
	name := norm(req.Name)
	if name == "" || len(name) > 80 {
		return UnitResponse{}, ErrUnitNameBad
	}
	u := Unit{ClientID: by.ClientID, Name: name}
	if err := s.repo.CreateUnit(ctx, &u, by.Entry("visit.unit_created")); err != nil {
		return UnitResponse{}, err
	}
	return toUnitResponse(u), nil
}

func (s *service) UpdateUnit(ctx context.Context, by auditlog.Actor, id uuid.UUID, req UnitPatch) (UnitResponse, error) {
	u, err := s.repo.GetUnit(ctx, by.ClientID, id)
	if err != nil {
		return UnitResponse{}, err
	}
	before := map[string]any{"active": u.Active}
	if req.Name != nil {
		if u.Name = norm(*req.Name); u.Name == "" || len(u.Name) > 80 {
			return UnitResponse{}, ErrUnitNameBad
		}
	}
	if req.Active != nil {
		u.Active = *req.Active
	}
	e := by.Entry("visit.unit_updated")
	e.Before, e.After = before, map[string]any{"active": u.Active, "renamed": req.Name != nil}
	if err := s.repo.UpdateUnit(ctx, u, e); err != nil {
		return UnitResponse{}, err
	}
	return toUnitResponse(u), nil
}

func (s *service) ListDoctors(ctx context.Context, clientID uuid.UUID) (DoctorListResponse, error) {
	docs, err := s.repo.ListDoctors(ctx, clientID)
	if err != nil {
		return DoctorListResponse{}, err
	}
	if docs == nil {
		docs = []Doctor{}
	}
	return DoctorListResponse{Total: len(docs), Items: docs}, nil
}

// ---- kunjungan

// shouldAuditView melaporkan apakah tampilan daftar ini perlu dicatat (belum dicatat dalam viewAuditEvery terakhir).
func (s *service) shouldAuditView(by auditlog.Actor, date string) bool {
	key, now := by.ID+"|"+date, s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, ok := s.viewed[key]; ok && now.Sub(last) < viewAuditEvery {
		return false
	}
	if len(s.viewed) > 2048 { // buang catatan lama agar peta tidak tumbuh tanpa batas
		for k, t := range s.viewed {
			if now.Sub(t) >= viewAuditEvery {
				delete(s.viewed, k)
			}
		}
	}
	s.viewed[key] = now
	return true
}

func (s *service) ListEntries(ctx context.Context, by auditlog.Actor, q EntryQuery) (EntryListResponse, error) {
	clientID := by.ClientID
	f := EntryFilter{ClientID: clientID, Date: norm(q.Date)}
	if f.Date == "" {
		f.Date = s.today()
	} else if !validDate(f.Date) {
		return EntryListResponse{}, ErrDateInvalid
	}
	var err error
	if q.UnitID != "" {
		if f.UnitID, err = uuid.Parse(q.UnitID); err != nil {
			return EntryListResponse{}, ErrUnitInvalid
		}
	}
	if q.DoctorID != "" {
		if f.DoctorID, err = uuid.Parse(q.DoctorID); err != nil {
			return EntryListResponse{}, ErrDoctorInvalid
		}
	}
	rows, err := s.repo.ListEntries(ctx, f)
	if err != nil {
		return EntryListResponse{}, err
	}
	out := EntryListResponse{Date: f.Date, Total: len(rows), Items: make([]EntryResponse, len(rows))}
	for i, r := range rows {
		out.Items[i] = toEntryResponse(r)
	}
	// Daftar ini memuat identitas pasien: catat siapa yang melihatnya (hanya tanggal dan jumlah, tanpa data pasien).
	if s.shouldAuditView(by, f.Date) {
		e := by.Entry("visit.list_viewed")
		e.After = map[string]any{"date": f.Date, "count": len(rows)}
		if err := s.repo.RecordAudit(ctx, e); err != nil {
			return EntryListResponse{}, err
		}
	}
	return out, nil
}

// check menormalkan dan memeriksa isi kunjungan (tanpa menyentuh database).
func (s *service) check(en *Entry) error {
	en.NoRawat, en.PatientName, en.PatientRM = norm(en.NoRawat), norm(en.PatientName), norm(en.PatientRM)
	en.Sex, en.VisitDate, en.VisitTime, en.BirthDate = strings.ToUpper(norm(en.Sex)), norm(en.VisitDate), norm(en.VisitTime), norm(en.BirthDate)
	en.Complaint, en.State = norm(en.Complaint), strings.ToLower(norm(en.State))
	if en.NoRawat == "" || len(en.NoRawat) > 100 {
		return ErrNoRawatInvalid
	}
	if en.PatientName == "" || len(en.PatientName) > 200 || en.PatientRM == "" || len(en.PatientRM) > 40 {
		return ErrPatientInvalid
	}
	if en.Sex != "L" && en.Sex != "P" {
		return ErrSexInvalid
	}
	if en.VisitDate == "" {
		en.VisitDate = s.today()
	} else if !validDate(en.VisitDate) {
		return ErrDateInvalid
	}
	if en.VisitTime != "" && !timeRe.MatchString(en.VisitTime) {
		return ErrTimeInvalid
	}
	if !validDate(en.BirthDate) || en.BirthDate > en.VisitDate || en.BirthDate < "1900-01-01" {
		return ErrBirthInvalid
	}
	if len(en.Complaint) > 300 {
		return ErrComplaintLong
	}
	switch en.State {
	case "":
		en.State = StateWaiting
	case StateWaiting, StateAbsent, StateCancelled:
	default:
		return ErrStateInvalid
	}
	return nil
}

func (s *service) activeUnit(ctx context.Context, clientID, unitID uuid.UUID) error {
	u, err := s.repo.GetUnit(ctx, clientID, unitID)
	if errors.Is(err, ErrUnitNotFound) {
		return ErrUnitInvalid
	}
	if err != nil {
		return err
	}
	if !u.Active {
		return ErrUnitInactive
	}
	return nil
}

func (s *service) CreateEntry(ctx context.Context, by auditlog.Actor, req EntryRequest) (EntryResponse, error) {
	en := Entry{ClientID: by.ClientID, UnitID: req.UnitID, DoctorID: req.DoctorID, NoRawat: req.NoRawat, VisitDate: req.VisitDate,
		VisitTime: req.VisitTime, PatientName: req.PatientName, PatientRM: req.PatientRM, Sex: req.Sex, BirthDate: req.BirthDate,
		Complaint: req.Complaint, State: req.State}
	if err := s.check(&en); err != nil {
		return EntryResponse{}, err
	}
	if err := s.activeUnit(ctx, by.ClientID, en.UnitID); err != nil {
		return EntryResponse{}, err
	}
	if err := s.repo.CreateEntry(ctx, &en, by.Entry("visit.entry_created")); err != nil {
		return EntryResponse{}, err
	}
	saved, err := s.repo.GetEntry(ctx, by.ClientID, en.ID)
	if err != nil {
		return EntryResponse{}, err
	}
	return toEntryResponse(saved), nil
}

func (s *service) UpdateEntry(ctx context.Context, by auditlog.Actor, id uuid.UUID, req EntryPatch) (EntryResponse, error) {
	cur, err := s.repo.GetEntry(ctx, by.ClientID, id)
	if err != nil {
		return EntryResponse{}, err
	}
	en := cur
	if req.UnitID != nil {
		en.UnitID = *req.UnitID
	}
	if req.DoctorID != nil {
		en.DoctorID = *req.DoctorID
	}
	for dst, src := range map[*string]*string{&en.VisitDate: req.VisitDate, &en.VisitTime: req.VisitTime, &en.PatientName: req.PatientName,
		&en.PatientRM: req.PatientRM, &en.Sex: req.Sex, &en.BirthDate: req.BirthDate, &en.Complaint: req.Complaint, &en.State: req.State} {
		if src != nil {
			*dst = *src
		}
	}
	if err := s.check(&en); err != nil {
		return EntryResponse{}, err
	}
	if en.UnitID != cur.UnitID {
		if err := s.activeUnit(ctx, by.ClientID, en.UnitID); err != nil {
			return EntryResponse{}, err
		}
	}
	e := by.Entry("visit.entry_updated")
	e.Before, e.After = map[string]any{"state": cur.State}, map[string]any{"state": en.State}
	if err := s.repo.UpdateEntry(ctx, en, e); err != nil {
		return EntryResponse{}, err
	}
	saved, err := s.repo.GetEntry(ctx, by.ClientID, id)
	if err != nil {
		return EntryResponse{}, err
	}
	return toEntryResponse(saved), nil
}

// Sync menyimpan tiap butir menurut no_rawat. Butir yang salah tidak menggagalkan butir lain: dilaporkan per indeks.
func (s *service) Sync(ctx context.Context, by auditlog.Actor, req SyncRequest) (SyncResponse, error) {
	if len(req.Items) > MaxSyncItems {
		return SyncResponse{}, ErrSyncTooLarge
	}
	out := SyncResponse{Received: len(req.Items), Errors: []SyncError{}}
	units := map[string]uuid.UUID{}   // nama unit (huruf kecil) -> id, agar satu panggilan tidak mencari berulang
	doctors := map[string]uuid.UUID{} // kode SIMRS -> id pengguna
	for i, it := range req.Items {
		err := s.syncOne(ctx, by.ClientID, it, units, doctors)
		if err == nil {
			out.Saved++
			continue
		}
		ae := apperror.From(err)
		if ae.Kind == apperror.KindInternal {
			return SyncResponse{}, err // gangguan server: hentikan, jangan laporkan sebagai kesalahan data
		}
		out.Errors = append(out.Errors, SyncError{Index: i, NoRawat: norm(it.NoRawat), Code: ae.Code, Message: ae.Message})
	}
	e := by.Entry("visit.synced")
	e.After = map[string]any{"received": out.Received, "saved": out.Saved, "rejected": len(out.Errors)}
	if err := s.repo.RecordAudit(ctx, e); err != nil {
		return SyncResponse{}, err
	}
	return out, nil
}

func (s *service) syncOne(ctx context.Context, clientID uuid.UUID, it SyncItem, units, doctors map[string]uuid.UUID) error {
	en := Entry{ClientID: clientID, NoRawat: it.NoRawat, VisitDate: it.VisitDate, VisitTime: it.VisitTime, PatientName: it.PatientName,
		PatientRM: it.PatientRM, Sex: it.Sex, BirthDate: it.BirthDate, Complaint: it.Complaint, State: it.State}
	if err := s.check(&en); err != nil {
		return err
	}
	unit := norm(it.Unit)
	if unit == "" || len(unit) > 80 {
		return ErrUnitNameBad
	}
	simrsID := norm(it.DoctorSimrsID)
	if simrsID == "" {
		return ErrDoctorInvalid
	}
	var ok bool
	if en.DoctorID, ok = doctors[simrsID]; !ok {
		id, found, err := s.repo.DoctorBySimrsID(ctx, clientID, simrsID)
		if err != nil {
			return err
		}
		if !found {
			return ErrDoctorInvalid
		}
		doctors[simrsID], en.DoctorID = id, id
	}
	if en.UnitID, ok = units[strings.ToLower(unit)]; !ok {
		id, err := s.repo.EnsureUnit(ctx, clientID, unit)
		if err != nil {
			return err
		}
		units[strings.ToLower(unit)], en.UnitID = id, id
	}
	return s.repo.UpsertEntry(ctx, en)
}
