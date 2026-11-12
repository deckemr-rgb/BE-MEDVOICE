package visits

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/simrs"
)

// fakeRepo menyimpan unit dan kunjungan di memori; metode yang tidak dipakai test tidak diimplementasikan (panic bila terpanggil).
type fakeRepo struct {
	Repository
	units   map[uuid.UUID]Unit
	entries map[string]Entry // kunci: client + "|" + no_rawat
	doctors map[string]uuid.UUID
	audits  []auditlog.Entry

	purgeResult map[uuid.UUID]int
	purgedWith  int
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{units: map[uuid.UUID]Unit{}, entries: map[string]Entry{}, doctors: map[string]uuid.UUID{}}
}

func key(clientID uuid.UUID, noRawat string) string { return clientID.String() + "|" + noRawat }

func (f *fakeRepo) GetUnit(_ context.Context, clientID, id uuid.UUID) (Unit, error) {
	u, ok := f.units[id]
	if !ok || u.ClientID != clientID {
		return Unit{}, ErrUnitNotFound
	}
	return u, nil
}

func (f *fakeRepo) EnsureUnit(_ context.Context, clientID uuid.UUID, name string) (uuid.UUID, error) {
	for _, u := range f.units {
		if u.ClientID == clientID && u.Name == name {
			return u.ID, nil
		}
	}
	u := Unit{ID: uuid.New(), ClientID: clientID, Name: name, Active: true}
	f.units[u.ID] = u
	return u.ID, nil
}

func (f *fakeRepo) CreateEntry(_ context.Context, en *Entry, e auditlog.Entry) error {
	if _, dup := f.entries[key(en.ClientID, en.NoRawat)]; dup {
		return ErrNoRawatTaken
	}
	en.ID = uuid.New()
	f.entries[key(en.ClientID, en.NoRawat)] = *en
	f.audits = append(f.audits, e)
	return nil
}

func (f *fakeRepo) GetEntry(_ context.Context, clientID, id uuid.UUID) (Entry, error) {
	for _, e := range f.entries {
		if e.ID == id && e.ClientID == clientID {
			return e, nil
		}
	}
	return Entry{}, ErrEntryNotFound
}

func (f *fakeRepo) UpsertEntry(_ context.Context, en Entry) error {
	f.entries[key(en.ClientID, en.NoRawat)] = en
	return nil
}

func (f *fakeRepo) DoctorBySimrsID(_ context.Context, _ uuid.UUID, simrsUserID string) (uuid.UUID, bool, error) {
	id, ok := f.doctors[simrsUserID]
	return id, ok, nil
}

func (f *fakeRepo) RecordAudit(_ context.Context, e auditlog.Entry) error {
	f.audits = append(f.audits, e)
	return nil
}

func (f *fakeRepo) ListEntries(_ context.Context, flt EntryFilter) ([]Entry, error) {
	var out []Entry
	for _, e := range f.entries {
		if e.ClientID == flt.ClientID && e.VisitDate == flt.Date {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeRepo) PurgeOlderThan(_ context.Context, defaultDays int) (map[uuid.UUID]int, error) {
	f.purgedWith = defaultDays
	return f.purgeResult, nil
}

func (f *fakeRepo) EntryByNoRawat(_ context.Context, clientID uuid.UUID, noRawat string) (Entry, bool, error) {
	e, ok := f.entries[key(clientID, noRawat)]
	return e, ok, nil
}

func (f *fakeRepo) QueueForDoctor(_ context.Context, clientID uuid.UUID, doctorSimrsID, date string) ([]Entry, error) {
	var out []Entry
	for _, e := range f.entries {
		if e.ClientID == clientID && e.DoctorSimrsID == doctorSimrsID && e.VisitDate == date && e.State != StateCancelled {
			out = append(out, e)
		}
	}
	return out, nil
}

var jakarta = time.FixedZone("WIB", 7*3600)

func fixedNow() time.Time { return time.Date(2026, 11, 12, 1, 0, 0, 0, time.UTC) } // 08:00 WIB

func TestAgeOn(t *testing.T) {
	assert.Equal(t, 52, ageOn("1974-03-02", "2026-11-12"))
	assert.Equal(t, 51, ageOn("1974-11-13", "2026-11-12"), "belum ulang tahun")
	assert.Equal(t, 52, ageOn("1974-11-12", "2026-11-12"), "tepat ulang tahun")
	assert.Equal(t, 0, ageOn("2026-11-01", "2026-11-12"), "bayi")
	assert.Equal(t, 0, ageOn("bukan-tanggal", "2026-11-12"))
}

func TestCreateEntryValidation(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo, jakarta, 30).(*service)
	svc.now = fixedNow
	cid := uuid.New()
	unit := Unit{ID: uuid.New(), ClientID: cid, Name: "Poli Umum", Active: true}
	off := Unit{ID: uuid.New(), ClientID: cid, Name: "Poli Lama", Active: false}
	repo.units[unit.ID], repo.units[off.ID] = unit, off
	by := auditlog.Actor{Type: auditlog.ActorUser, ID: uuid.NewString(), ClientID: cid}
	ctx := context.Background()
	base := EntryRequest{NoRawat: " 2026/11/12/0001 ", UnitID: unit.ID, DoctorID: uuid.New(), PatientName: "Pasien Uji", PatientRM: "00-01",
		Sex: "l", BirthDate: "1974-03-02"}

	out, err := svc.CreateEntry(ctx, by, base)
	require.NoError(t, err)
	assert.Equal(t, "2026/11/12/0001", out.NoRawat, "dirapikan")
	assert.Equal(t, "L", out.Sex)
	assert.Equal(t, "2026-11-12", out.VisitDate, "tanggal kosong = hari ini di zona waktu RS")
	assert.Equal(t, StateWaiting, out.State)
	assert.Equal(t, 52, out.Age)
	require.Len(t, repo.audits, 1)
	assert.Equal(t, "visit.entry_created", repo.audits[0].Action)
	assert.Nil(t, repo.audits[0].After, "audit tidak memuat data pasien")

	_, err = svc.CreateEntry(ctx, by, base)
	assert.ErrorIs(t, err, ErrNoRawatTaken)

	for name, tc := range map[string]struct {
		mut  func(*EntryRequest)
		want error
	}{
		"jenis kelamin":      {func(r *EntryRequest) { r.Sex = "X" }, ErrSexInvalid},
		"tanggal":            {func(r *EntryRequest) { r.VisitDate = "12-11-2026" }, ErrDateInvalid},
		"jam":                {func(r *EntryRequest) { r.VisitTime = "25:00" }, ErrTimeInvalid},
		"lahir masa depan":   {func(r *EntryRequest) { r.BirthDate = "2027-01-01" }, ErrBirthInvalid},
		"tanpa nama":         {func(r *EntryRequest) { r.PatientName = "  " }, ErrPatientInvalid},
		"status":             {func(r *EntryRequest) { r.State = "pulang" }, ErrStateInvalid},
		"unit RS lain":       {func(r *EntryRequest) { r.UnitID = uuid.New() }, ErrUnitInvalid},
		"unit nonaktif":      {func(r *EntryRequest) { r.UnitID = off.ID }, ErrUnitInactive},
		"nomor rawat kosong": {func(r *EntryRequest) { r.NoRawat = " " }, ErrNoRawatInvalid},
	} {
		r := base
		r.NoRawat = "lain-" + name
		tc.mut(&r)
		_, err := svc.CreateEntry(ctx, by, r)
		assert.ErrorIs(t, err, tc.want, name)
	}
}

func TestSyncReportsBadItemsPerIndex(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo, jakarta, 30).(*service)
	svc.now = fixedNow
	cid := uuid.New()
	repo.doctors["D-1"] = uuid.New()
	by := auditlog.Actor{Type: auditlog.ActorAPIClient, ID: cid.String(), ClientID: cid}
	item := func(noRawat, doctor string) SyncItem {
		return SyncItem{NoRawat: noRawat, Unit: "Poli Anak", DoctorSimrsID: doctor, PatientName: "Pasien", PatientRM: "00-9", Sex: "P", BirthDate: "2015-01-01"}
	}

	out, err := svc.Sync(context.Background(), by, SyncRequest{Items: []SyncItem{item("A-1", "D-1"), item("A-2", "D-X"), item("", "D-1"), item("A-1", "D-1")}})
	require.NoError(t, err)
	assert.Equal(t, 4, out.Received)
	assert.Equal(t, 2, out.Saved, "butir ke-4 memperbarui butir pertama (no_rawat sama)")
	require.Len(t, out.Errors, 2)
	assert.Equal(t, SyncError{Index: 1, NoRawat: "A-2", Code: "VISIT_DOCTOR_INVALID", Message: ErrDoctorInvalid.Message}, out.Errors[0])
	assert.Equal(t, 2, out.Errors[1].Index)
	assert.Len(t, repo.entries, 1)
	assert.Len(t, repo.units, 1, "unit dibuat sekali walau dirujuk berkali-kali")
	require.Len(t, repo.audits, 1)
	assert.Equal(t, "visit.synced", repo.audits[0].Action)
	assert.Equal(t, map[string]any{"received": 4, "saved": 2, "rejected": 2}, repo.audits[0].After, "audit hanya jumlah")

	big := make([]SyncItem, MaxSyncItems+1)
	_, err = svc.Sync(context.Background(), by, SyncRequest{Items: big})
	assert.ErrorIs(t, err, ErrSyncTooLarge)
}

func TestAdapterReadsQueueOfServedHospital(t *testing.T) {
	repo := newFakeRepo()
	a := NewAdapter(repo, jakarta)
	a.now = fixedNow
	rs, lain := uuid.New(), uuid.New()
	add := func(clientID uuid.UUID, noRawat, doctor, date, state string) {
		repo.entries[key(clientID, noRawat)] = Entry{ID: uuid.New(), ClientID: clientID, NoRawat: noRawat, DoctorSimrsID: doctor, VisitDate: date,
			VisitTime: "08:00", PatientName: "Pasien " + noRawat, PatientRM: "RM-" + noRawat, Sex: "L", BirthDate: "1974-03-02", State: state, UnitName: "Poli Umum"}
	}
	add(rs, "R-1", "D-1", "2026-11-12", StateWaiting)
	add(rs, "R-2", "D-2", "2026-11-12", StateWaiting)   // dokter lain
	add(rs, "R-3", "D-1", "2026-11-11", StateWaiting)   // kemarin
	add(rs, "R-4", "D-1", "2026-11-12", StateCancelled) // batal
	add(lain, "R-1", "D-1", "2026-11-12", StateWaiting) // RS lain, nomor rawat sama
	ctx := simrs.WithClient(context.Background(), rs)

	_, err := a.ListQueue(context.Background(), "D-1")
	assert.Error(t, err, "tanpa konteks RS adapter menolak, tidak pernah mengembalikan data lintas RS")

	q, err := a.ListQueue(ctx, "D-1")
	require.NoError(t, err)
	require.Len(t, q.Items, 1, "hanya kunjungan dokter ini, hari ini, tidak batal, di RS ini")
	assert.Equal(t, simrs.QueueItem{NoRawat: "R-1", Time: "08:00", Name: "Pasien R-1", RM: "RM-R-1", Sex: "L", Age: 52, State: StateWaiting}, q.Items[0])
	assert.Equal(t, "Poli Umum", q.Unit)

	for noRawat, want := range map[string]bool{"R-1": true, "R-2": false, "R-4": false, "BELUM-TERDAFTAR": true} {
		ok, err := a.VerifyPatientAccess(ctx, "D-1", noRawat)
		require.NoError(t, err)
		assert.Equal(t, want, ok, noRawat)
	}

	p, err := a.PatientInfo(ctx, "R-2")
	require.NoError(t, err)
	assert.Equal(t, &simrs.Patient{Name: "Pasien R-2", RM: "RM-R-2", Sex: "L", Age: 52, Unit: "Poli Umum"}, p)
	p, err = a.PatientInfo(ctx, "TIDAK-ADA")
	require.NoError(t, err)
	assert.Nil(t, p)
	assert.Equal(t, AdapterName, a.Name())
}

func TestListEntriesAuditsViewOncePerWindow(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo, jakarta, 30).(*service)
	now := fixedNow()
	svc.now = func() time.Time { return now }
	cid := uuid.New()
	repo.entries[key(cid, "R-1")] = Entry{ID: uuid.New(), ClientID: cid, NoRawat: "R-1", VisitDate: "2026-11-12", PatientName: "Pasien Rahasia", BirthDate: "1974-03-02"}
	admin := auditlog.Actor{Type: auditlog.ActorUser, ID: uuid.NewString(), ClientID: cid}
	lain := auditlog.Actor{Type: auditlog.ActorUser, ID: uuid.NewString(), ClientID: cid}
	ctx := context.Background()

	out, err := svc.ListEntries(ctx, admin, EntryQuery{})
	require.NoError(t, err)
	assert.Equal(t, 1, out.Total)
	require.Len(t, repo.audits, 1)
	assert.Equal(t, "visit.list_viewed", repo.audits[0].Action)
	assert.Equal(t, map[string]any{"date": "2026-11-12", "count": 1}, repo.audits[0].After, "tanpa nama atau nomor pasien")

	_, err = svc.ListEntries(ctx, admin, EntryQuery{})
	require.NoError(t, err)
	assert.Len(t, repo.audits, 1, "muat ulang dalam 5 menit tidak dicatat lagi")
	_, _ = svc.ListEntries(ctx, admin, EntryQuery{Date: "2026-11-11"})
	_, _ = svc.ListEntries(ctx, lain, EntryQuery{})
	assert.Len(t, repo.audits, 3, "tanggal lain dan pengguna lain dicatat sendiri")

	now = now.Add(viewAuditEvery + time.Second)
	_, _ = svc.ListEntries(ctx, admin, EntryQuery{})
	assert.Len(t, repo.audits, 4, "setelah jendela lewat dicatat lagi")

	_, err = svc.ListEntries(ctx, admin, EntryQuery{Date: "bukan-tanggal"})
	assert.ErrorIs(t, err, ErrDateInvalid)
}

func TestPurgeExpiredAuditsCountPerHospital(t *testing.T) {
	repo := newFakeRepo()
	a, b := uuid.New(), uuid.New()
	repo.purgeResult = map[uuid.UUID]int{a: 3, b: 1}
	n, err := NewService(repo, jakarta, 30).PurgeExpired(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 4, n)
	assert.Equal(t, 30, repo.purgedWith, "masa simpan bawaan server diteruskan ke query")
	require.Len(t, repo.audits, 2)
	seen := map[uuid.UUID]any{}
	for _, e := range repo.audits {
		assert.Equal(t, "visit.purged", e.Action)
		assert.Equal(t, auditlog.ActorSystem, e.ActorType)
		seen[e.ClientID] = e.After["count"]
	}
	assert.Equal(t, map[uuid.UUID]any{a: 3, b: 1}, seen)

	n, err = NewService(repo, jakarta, 0).PurgeExpired(context.Background())
	require.NoError(t, err)
	assert.Zero(t, n, "retensi 0 (seed/CLI) tidak menghapus apa pun")
}
