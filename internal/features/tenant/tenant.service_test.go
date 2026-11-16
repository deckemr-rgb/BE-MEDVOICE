package tenant

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
)

// fakeRepo: hanya method yang dipakai test yang diisi; memanggil method lain = panic (nil interface), sengaja.
type fakeRepo struct {
	Repository
	hospital Hospital
	origins  []string
	updated  struct {
		active bool
		rate   int
		quota  *int
	}
}

func (f *fakeRepo) SetOrigins(_ context.Context, _ uuid.UUID, origins []string) error {
	f.origins = origins
	return nil
}
func (f *fakeRepo) GetHospital(context.Context, uuid.UUID) (Hospital, error) { return f.hospital, nil }
func (f *fakeRepo) UpdateHospital(_ context.Context, _ uuid.UUID, active bool, rate int, quota *int) error {
	f.updated.active, f.updated.rate, f.updated.quota = active, rate, quota
	return nil
}

type fakeAudit struct{ entries []auditlog.Entry }

func (f *fakeAudit) Record(_ context.Context, _ database.DBTX, e auditlog.Entry) error {
	f.entries = append(f.entries, e)
	return nil
}

func ptr[T any](v T) *T { return &v }

func TestSetOriginsValidatesAndDeduplicates(t *testing.T) {
	repo, audit := &fakeRepo{}, &fakeAudit{}
	flushed := 0
	svc := NewService(Deps{Repo: repo, Audit: audit, OnOriginsChanged: func() { flushed++ }})
	by := auditlog.Actor{Type: auditlog.ActorUser, ClientID: uuid.New()}
	ctx := context.Background()

	out, err := svc.SetOrigins(ctx, by, OriginsRequest{Origins: []string{" https://simrs.rs-a.id ", "https://simrs.rs-a.id", "https://lain.rs-a.id:8443"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"https://simrs.rs-a.id", "https://lain.rs-a.id:8443"}, out.AllowedOrigins, "dirapikan dan tanpa duplikat")
	assert.Equal(t, out.AllowedOrigins, repo.origins)
	assert.Equal(t, 1, flushed, "cache CORS dibuang supaya daftar baru langsung berlaku")
	require.Len(t, audit.entries, 1)
	assert.Equal(t, "admin.origins_set", audit.entries[0].Action)
	assert.Equal(t, map[string]any{"count": 2}, audit.entries[0].After, "audit hanya jumlah, bukan isi")

	// Origin dengan path ditolak seluruhnya: tidak ada yang tersimpan, tidak ada audit baru.
	_, err = svc.SetOrigins(ctx, by, OriginsRequest{Origins: []string{"https://simrs.rs-a.id/app"}})
	require.ErrorIs(t, err, ErrOriginInvalid)
	assert.Len(t, audit.entries, 1)
	assert.Equal(t, 1, flushed)
}

func TestUpdateHospitalAppliesOnlySentFields(t *testing.T) {
	id := uuid.New()
	repo, audit := &fakeRepo{hospital: Hospital{Client: Client{Active: true, RateLimit: 60, MonthlyQuota: ptr(100)}}}, &fakeAudit{}
	svc := NewService(Deps{Repo: repo, Audit: audit})
	by := auditlog.Actor{Type: auditlog.ActorUser}
	ctx := context.Background()

	// Hanya batas permintaan yang dikirim: status dan kuota tetap.
	require.NoError(t, svc.UpdateHospital(ctx, by, id, HospitalPatch{RateLimitPerMin: ptr(120)}))
	assert.True(t, repo.updated.active)
	assert.Equal(t, 120, repo.updated.rate)
	require.NotNil(t, repo.updated.quota)
	assert.Equal(t, 100, *repo.updated.quota)
	e := audit.entries[0]
	assert.Equal(t, "platform.hospital_updated", e.Action)
	assert.Equal(t, id, e.ClientID, "tercatat di log audit rumah sakit yang diubah")
	assert.Equal(t, map[string]any{"rate_limit_per_min": 60}, e.Before)
	assert.Equal(t, map[string]any{"rate_limit_per_min": 120}, e.After, "audit hanya memuat yang berubah")

	// reset_quota menghapus kuota walau monthly_quota ikut dikirim.
	require.NoError(t, svc.UpdateHospital(ctx, by, id, HospitalPatch{ResetQuota: true, MonthlyQuota: ptr(50)}))
	assert.Nil(t, repo.updated.quota)

	// Menonaktifkan rumah sakit.
	require.NoError(t, svc.UpdateHospital(ctx, by, id, HospitalPatch{Active: ptr(false)}))
	assert.False(t, repo.updated.active)
	assert.Equal(t, map[string]any{"active": false}, audit.entries[2].After)
}

func TestHospitalNamePattern(t *testing.T) {
	for _, ok := range []string{"rs-harapan-bandung", "klinik-01", "rs1"} {
		assert.True(t, hospitalNameRe.MatchString(ok), ok)
	}
	for _, bad := range []string{"RS-Besar", "rs", "-rs-a", "rs a", "rs_a"} {
		assert.False(t, hospitalNameRe.MatchString(bad), bad)
	}
}
