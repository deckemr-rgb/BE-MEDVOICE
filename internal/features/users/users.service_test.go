package users

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/identity"
	"medvoice-server/internal/pkg/password"
)

func init() {
	password.Params.Memory, password.Params.Iterations, password.Params.Parallelism = 8*1024, 1, 1
}

// fakeRepo menyimpan akun di memori; metode yang tidak dipakai test tidak diimplementasikan (panic bila terpanggil).
type fakeRepo struct {
	Repository
	accounts map[uuid.UUID]identity.Account
	platform uuid.UUID
	roles    []customRole
	resets   []ResetEntry
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{accounts: map[uuid.UUID]identity.Account{}, platform: uuid.New()}
}

func (f *fakeRepo) RolesFor(_ context.Context, _ database.DBTX, clientID uuid.UUID) ([]Role, error) {
	if clientID == f.platform {
		return []Role{{Code: "superadmin", Name: "superadmin", Label: "Superadmin", Rank: 3, IsSystem: true, Permissions: []string{"hospital:manage", "user:manage"}}}, nil
	}
	out := []Role{{Code: "dokter", Name: "dokter", Label: "Dokter", Rank: 1, IsSystem: true, Permissions: []string{"queue:view", "session:record", "soap:approve"}},
		{Code: "admin", Name: "admin", Label: "Admin RS", Rank: 2, IsSystem: true, Permissions: []string{"queue:view", "session:record", "soap:approve", "user:manage", "role:manage", "audit:read"}}}
	for _, r := range f.roles {
		if r.client == clientID {
			out = append(out, r.Role)
		}
	}
	return out, nil
}

// customRole: peran buatan RS di memori.
type customRole struct {
	Role
	client uuid.UUID
}

func (f *fakeRepo) Create(_ context.Context, _ database.DBTX, a *identity.Account) error {
	for _, x := range f.accounts {
		if x.Email != "" && x.Email == a.Email {
			return ErrEmailTaken
		}
	}
	a.ID, a.CreatedAt = uuid.New(), time.Now()
	f.accounts[a.ID] = *a
	return nil
}

func (f *fakeRepo) GetInClient(_ context.Context, clientID, id uuid.UUID) (identity.Account, error) {
	a, ok := f.accounts[id]
	if !ok || a.ClientID != clientID {
		return identity.Account{}, identity.ErrUserNotFound
	}
	return a, nil
}

func (f *fakeRepo) Get(_ context.Context, id uuid.UUID) (identity.Account, error) {
	a, ok := f.accounts[id]
	if !ok {
		return identity.Account{}, identity.ErrUserNotFound
	}
	return a, nil
}

func (f *fakeRepo) Update(_ context.Context, a identity.Account) error {
	f.accounts[a.ID] = a
	return nil
}

// SetPasswordHash meniru repository: versi token naik, kunci akun dibuka.
func (f *fakeRepo) SetPasswordHash(_ context.Context, id uuid.UUID, hash string, mustChange bool) error {
	a := f.accounts[id]
	a.PasswordHash, a.MustChangePassword = hash, mustChange
	a.TokenVersion++
	a.FailedLogins, a.LockedUntil = 0, nil
	f.accounts[id] = a
	return nil
}

func (f *fakeRepo) CountActiveManagers(ctx context.Context, clientID, exclude uuid.UUID) (int, error) {
	roles, _ := f.RolesFor(ctx, nil, clientID)
	n := 0
	for _, a := range f.accounts {
		if a.ClientID != clientID || !a.Active || a.ID == exclude {
			continue
		}
		for _, r := range roles {
			if r.Code == a.Role && r.Can("user:manage") {
				n++
			}
		}
	}
	return n, nil
}

func (f *fakeRepo) List(_ context.Context, clientID uuid.UUID) ([]identity.Account, error) {
	var out []identity.Account
	for _, a := range f.accounts {
		if a.ClientID == clientID {
			out = append(out, a)
		}
	}
	return out, nil
}

type recorder struct{ entries []auditlog.Entry }

func (r *recorder) Record(_ context.Context, _ database.DBTX, e auditlog.Entry) error {
	r.entries = append(r.entries, e)
	return nil
}

type limiter struct{ allow bool }

func (l limiter) Allow(string, int) bool { return l.allow }

func admin(clientID uuid.UUID) auditlog.Actor {
	return auditlog.Actor{Type: auditlog.ActorUser, ID: uuid.NewString(), ClientID: clientID}
}

func TestCreateValidation(t *testing.T) {
	repo, rec := newFakeRepo(), &recorder{}
	svc := NewService(repo, rec, limiter{true})
	cid := uuid.New()
	by := admin(cid)
	ctx := context.Background()

	_, err := svc.Create(ctx, by, cid, CreateRequest{DisplayName: "A"})
	assert.ErrorIs(t, err, ErrIdentityRequired)
	_, err = svc.Create(ctx, by, cid, CreateRequest{DisplayName: "A", Email: "bukan-email"})
	assert.ErrorIs(t, err, ErrEmailInvalid)
	_, err = svc.Create(ctx, by, cid, CreateRequest{DisplayName: "A", NIP: "a b"})
	assert.ErrorIs(t, err, ErrNIPInvalid)
	_, err = svc.Create(ctx, by, cid, CreateRequest{DisplayName: "A", Email: "a@b.id", Role: "superadmin"})
	assert.ErrorIs(t, err, ErrRoleInvalid, "superadmin bukan peran RS")
	_, err = svc.Create(ctx, by, cid, CreateRequest{DisplayName: "A", Email: "a@b.id", Password: "pendek"})
	assert.ErrorIs(t, err, ErrPasswordTooShort)

	out, err := svc.Create(ctx, by, cid, CreateRequest{DisplayName: "dr. A", Email: "Dr.A@RS.ID"})
	require.NoError(t, err)
	assert.Equal(t, "dr.a", out.Username, "username dari bagian depan email (huruf kecil)")
	assert.NotEmpty(t, out.TemporaryPassword, "kata sandi kosong -> dibuat acak")
	acc := repo.accounts[out.ID]
	assert.Equal(t, "dokter", acc.Role, "peran bawaan = terendah di RS")
	assert.Equal(t, "dr.a", acc.SimrsUserID, "ID SIMRS bawaan = username")
	assert.Equal(t, "dr.a@rs.id", acc.Email)
	ok, _ := password.Verify(out.TemporaryPassword, acc.PasswordHash)
	assert.True(t, ok)
	assert.True(t, acc.MustChangePassword, "kata sandi dari admin wajib diganti pemilik akun")
	require.Len(t, rec.entries, 1)
	assert.Equal(t, "admin.user_created", rec.entries[0].Action)
	assert.Equal(t, cid, rec.entries[0].ClientID)

	_, err = svc.Create(ctx, by, cid, CreateRequest{DisplayName: "lagi", Email: "dr.a@rs.id"})
	assert.ErrorIs(t, err, ErrEmailTaken)

	chosen, err := svc.Create(ctx, by, cid, CreateRequest{DisplayName: "dr. B", Email: "b@rs.id", Password: "dipilih-admin-10"})
	require.NoError(t, err)
	assert.True(t, repo.accounts[chosen.ID].MustChangePassword, "kata sandi pilihan admin pun wajib diganti")
	seeded, err := svc.Create(ctx, by, cid, CreateRequest{DisplayName: "dr. C", Email: "c@rs.id", Password: "data-contoh-10", PasswordPermanent: true})
	require.NoError(t, err)
	assert.False(t, repo.accounts[seeded.ID].MustChangePassword, "data contoh (seed): kata sandi tetap")

	sa, err := svc.Create(ctx, by, repo.platform, CreateRequest{DisplayName: "SA", Email: "sa@p.id"})
	require.NoError(t, err, "client platform: peran bawaan superadmin")
	assert.Equal(t, "sa.p.id", sa.Username, "bagian depan email terlalu pendek -> email utuh")
	assert.Equal(t, "superadmin", repo.accounts[sa.ID].Role)
}

func TestUpdateProtectsSelfAndLastAdmin(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo, &recorder{}, limiter{true})
	cid := uuid.New()
	ctx := context.Background()
	adminAcc := identity.Account{ID: uuid.New(), ClientID: cid, Username: "admin", Email: "admin@rs.id", Role: "admin", Active: true, SimrsUserID: "admin", DisplayName: "Admin"}
	doc := identity.Account{ID: uuid.New(), ClientID: cid, Username: "dok", Email: "dok@rs.id", Role: "dokter", Active: true, SimrsUserID: "D-1", DisplayName: "Dok"}
	repo.accounts[adminAcc.ID], repo.accounts[doc.ID] = adminAcc, doc
	self := auditlog.Actor{Type: auditlog.ActorUser, ID: adminAcc.ID.String(), ClientID: cid}
	off, on := false, true
	dokter := "dokter"

	assert.ErrorIs(t, svc.Update(ctx, self, cid, adminAcc.ID, UpdateRequest{Active: &off}), ErrCannotModifySelf)
	assert.ErrorIs(t, svc.Update(ctx, self, cid, adminAcc.ID, UpdateRequest{Role: &dokter}), ErrCannotModifySelf)

	other := admin(cid)
	assert.ErrorIs(t, svc.Update(ctx, other, cid, adminAcc.ID, UpdateRequest{Active: &off}), ErrLastAdmin, "pengelola aktif terakhir")

	name := "Dokter Baru"
	require.NoError(t, svc.Update(ctx, self, cid, doc.ID, UpdateRequest{DisplayName: &name, Active: &on}))
	assert.Equal(t, "Dokter Baru", repo.accounts[doc.ID].DisplayName)

	empty := ""
	assert.ErrorIs(t, svc.Update(ctx, self, cid, doc.ID, UpdateRequest{Email: &empty}), ErrIdentityRequired, "menghapus email tanpa NIP")

	assert.ErrorIs(t, svc.Update(ctx, self, uuid.New(), doc.ID, UpdateRequest{DisplayName: &name}), identity.ErrUserNotFound, "pengguna RS lain = 404")
}

func TestResetAndChangePassword(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo, &recorder{}, limiter{true})
	cid := uuid.New()
	ctx := context.Background()
	hash, _ := password.Hash("lama-sekali-10")
	doc := identity.Account{ID: uuid.New(), ClientID: cid, Username: "dok", Email: "dok@rs.id", Role: "dokter", Active: true, PasswordHash: hash}
	repo.accounts[doc.ID] = doc
	self := auditlog.Actor{Type: auditlog.ActorUser, ID: doc.ID.String(), ClientID: cid}

	_, err := svc.ResetPassword(ctx, self, cid, doc.ID, ResetRequest{})
	assert.ErrorIs(t, err, ErrUseProfile, "kata sandi sendiri lewat profil")
	until := time.Now().Add(10 * time.Minute)
	doc.FailedLogins, doc.LockedUntil = 2, &until
	repo.accounts[doc.ID] = doc
	list, err := svc.List(ctx, cid, uuid.Nil, "")
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	assert.NotNil(t, list.Items[0].LockedUntil, "admin melihat akun yang sedang terkunci")

	out, err := svc.ResetPassword(ctx, admin(cid), cid, doc.ID, ResetRequest{})
	require.NoError(t, err)
	assert.NotEmpty(t, out.TemporaryPassword)
	after := repo.accounts[doc.ID]
	assert.True(t, after.MustChangePassword, "reset oleh admin: wajib ganti kata sandi")
	assert.Equal(t, 1, after.TokenVersion, "reset mematikan semua token lama")
	assert.Nil(t, after.LockedUntil, "reset membuka kunci akun")
	assert.Zero(t, after.FailedLogins)

	err = svc.ChangePassword(ctx, self, doc.ID, ChangePasswordRequest{CurrentPassword: "salah", NewPassword: "baru-sekali-10"})
	assert.ErrorIs(t, err, ErrWrongPassword)
	err = svc.ChangePassword(ctx, self, doc.ID, ChangePasswordRequest{CurrentPassword: out.TemporaryPassword, NewPassword: "pendek"})
	assert.ErrorIs(t, err, ErrPasswordTooShort)
	err = svc.ChangePassword(ctx, self, doc.ID, ChangePasswordRequest{CurrentPassword: out.TemporaryPassword, NewPassword: out.TemporaryPassword})
	assert.ErrorIs(t, err, ErrPasswordUnchanged)
	require.NoError(t, svc.ChangePassword(ctx, self, doc.ID, ChangePasswordRequest{CurrentPassword: out.TemporaryPassword, NewPassword: "baru-sekali-10"}))
	ok, _ := password.Verify("baru-sekali-10", repo.accounts[doc.ID].PasswordHash)
	assert.True(t, ok)
	assert.False(t, repo.accounts[doc.ID].MustChangePassword, "diganti pemiliknya sendiri: tidak wajib ganti lagi")
	assert.Equal(t, 2, repo.accounts[doc.ID].TokenVersion, "ganti kata sandi mematikan semua token lama")

	limited := NewService(repo, &recorder{}, limiter{false})
	err = limited.ChangePassword(ctx, self, doc.ID, ChangePasswordRequest{CurrentPassword: "x", NewPassword: "baru-sekali-10"})
	assert.ErrorIs(t, err, ErrRateLimited)
}
