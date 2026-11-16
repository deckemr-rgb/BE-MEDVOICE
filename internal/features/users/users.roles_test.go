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
)

// Bagian fakeRepo untuk peran & izin: meniru aturan repository (peran sistem terkunci, cakupan per RS, peran terpakai).

func (f *fakeRepo) HospitalPermissions(context.Context) ([]Permission, error) {
	var out []Permission
	for _, c := range []string{"queue:view", "session:record", "session:read", "soap:approve", "user:manage", "role:manage", "audit:read"} {
		out = append(out, Permission{Code: c, Scope: "hospital", Label: c})
	}
	return out, nil
}

func (f *fakeRepo) GetRole(ctx context.Context, clientID uuid.UUID, code string) (Role, error) {
	roles, _ := f.RolesFor(ctx, nil, clientID)
	for _, r := range roles {
		if r.Code == code {
			return r, nil
		}
	}
	return Role{}, ErrRoleNotFound
}

func (f *fakeRepo) CreateRole(_ context.Context, clientID uuid.UUID, role Role, record func(db database.DBTX) error) error {
	for _, r := range f.roles {
		if r.client == clientID && r.Name == role.Name {
			return ErrRoleNameTaken
		}
		if r.client == clientID && r.Label == role.Label {
			return ErrRoleLabelTaken
		}
	}
	f.roles = append(f.roles, customRole{Role: role, client: clientID})
	return record(nil)
}

func (f *fakeRepo) UpdateRole(_ context.Context, clientID uuid.UUID, role Role, setPerms bool, record func(db database.DBTX) error) error {
	for i, r := range f.roles {
		if r.client == clientID && r.Code == role.Code {
			if !setPerms {
				role.Permissions = r.Permissions
			}
			f.roles[i].Role = role
			return record(nil)
		}
	}
	return ErrRoleNotFound
}

func (f *fakeRepo) DeleteRole(_ context.Context, clientID uuid.UUID, code string, record func(db database.DBTX) error) error {
	for _, a := range f.accounts {
		if a.ClientID == clientID && a.Role == code {
			return ErrRoleInUse
		}
	}
	for i, r := range f.roles {
		if r.client == clientID && r.Code == code {
			f.roles = append(f.roles[:i], f.roles[i+1:]...)
			return record(nil)
		}
	}
	return ErrRoleNotFound
}

func TestCustomRoleLifecycle(t *testing.T) {
	repo, rec := newFakeRepo(), &recorder{}
	svc := NewService(repo, rec, limiter{true})
	cid, other := uuid.New(), uuid.New()
	by := admin(cid)
	ctx := context.Background()

	for _, bad := range []string{"", "P", "Perawat IGD", "1perawat", "perawat-igd"} {
		_, err := svc.CreateRole(ctx, by, cid, RoleRequest{Name: bad})
		assert.ErrorIs(t, err, ErrRoleNameInvalid, "kode %q", bad)
	}
	_, err := svc.CreateRole(ctx, by, cid, RoleRequest{Name: "dokter", Label: "Dokter Tiruan"})
	assert.ErrorIs(t, err, ErrRoleNameTaken, "kode peran bawaan tidak boleh dipakai ulang")
	_, err = svc.CreateRole(ctx, by, cid, RoleRequest{Name: "perawat", Permissions: []string{"queue:view", "hospital:manage"}})
	assert.ErrorIs(t, err, ErrPermissionInvalid, "izin platform tidak boleh masuk peran rumah sakit")

	// Seperti di SIMRS: role dibuat tanpa izin, nama tampilan kosong memakai kode role; izin diatur setelahnya.
	kosong, err := svc.CreateRole(ctx, by, cid, RoleRequest{Name: "auditor"})
	require.NoError(t, err)
	assert.Equal(t, "auditor", kosong.Label)
	assert.Empty(t, kosong.Permissions)
	require.NoError(t, svc.DeleteRole(ctx, by, cid, kosong.Code))

	role, err := svc.CreateRole(ctx, by, cid, RoleRequest{Name: " Perawat ", Label: " Perawat ", Description: "merekam saja", Permissions: []string{"session:record", "QUEUE:VIEW", "queue:view"}})
	require.NoError(t, err)
	assert.Equal(t, "perawat", role.Name, "kode dirapikan ke huruf kecil")
	assert.Equal(t, "Perawat", role.Label)
	assert.Regexp(t, `^r-[0-9a-f]{10}$`, role.Code, "kode acak, bukan dari nama")
	assert.Equal(t, []string{"queue:view", "session:record"}, role.Permissions, "dinormalkan, tanpa duplikat, terurut")
	last := rec.entries[len(rec.entries)-1]
	assert.Equal(t, "admin.role_created", last.Action)
	assert.Equal(t, cid, last.ClientID)

	_, err = svc.CreateRole(ctx, by, cid, RoleRequest{Name: "perawat", Label: "Perawat Lain"})
	assert.ErrorIs(t, err, ErrRoleNameTaken)
	_, err = svc.CreateRole(ctx, by, cid, RoleRequest{Name: "perawat_dua", Label: "Perawat"})
	assert.ErrorIs(t, err, ErrRoleLabelTaken)
	_, err = svc.CreateRole(ctx, by, other, RoleRequest{Name: "perawat", Label: "Perawat"})
	require.NoError(t, err, "RS lain boleh memakai kode yang sama")

	roles, perms, err := svc.ListRoles(ctx, cid)
	require.NoError(t, err)
	assert.Len(t, roles, 3, "dua peran bawaan + satu peran buatan")
	assert.NotEmpty(t, perms)
	roles, _, _ = svc.ListRoles(ctx, other)
	assert.Len(t, roles, 3, "RS lain hanya melihat peran buatannya sendiri")

	// Memasang peran pada pengguna: peran RS lain atau kode ngawur ditolak; kosong = peran bawaan terendah.
	got, err := svc.RolePermissions(ctx, cid, role.Code)
	require.NoError(t, err)
	assert.Equal(t, role.Permissions, got)
	_, err = svc.RolePermissions(ctx, other, role.Code)
	assert.ErrorIs(t, err, ErrRoleInvalid)
	got, err = svc.RolePermissions(ctx, cid, "")
	require.NoError(t, err)
	assert.Contains(t, got, "soap:approve", "kosong = dokter")

	none := []string{}
	cleared, err := svc.UpdateRole(ctx, by, cid, role.Code, RolePatch{Permissions: &none})
	require.NoError(t, err, "semua izin boleh dicabut (role tanpa izin)")
	assert.Empty(t, cleared.Permissions)
	label := "Perawat Poli"
	newPerms := []string{"queue:view", "session:read", "session:record"}
	updated, err := svc.UpdateRole(ctx, by, cid, role.Code, RolePatch{Label: &label, Permissions: &newPerms})
	require.NoError(t, err)
	assert.Equal(t, "Perawat Poli", updated.Label)
	assert.Equal(t, newPerms, updated.Permissions)
	assert.Equal(t, "admin.role_updated", rec.entries[len(rec.entries)-1].Action)
	onlyDesc := "boleh merekam"
	updated, err = svc.UpdateRole(ctx, by, cid, role.Code, RolePatch{Description: &onlyDesc})
	require.NoError(t, err)
	assert.Equal(t, newPerms, updated.Permissions, "izin tidak berubah bila tidak dikirim")

	_, err = svc.UpdateRole(ctx, by, cid, "dokter", RolePatch{Label: &label})
	assert.ErrorIs(t, err, ErrRoleSystem, "peran bawaan terkunci")
	assert.ErrorIs(t, svc.DeleteRole(ctx, by, cid, "admin"), ErrRoleSystem)
	_, err = svc.UpdateRole(ctx, by, other, role.Code, RolePatch{Label: &label})
	assert.ErrorIs(t, err, ErrRoleNotFound, "peran RS lain: 404")

	// Pengguna dengan peran buatan: peran tidak bisa dihapus sampai ia dipindahkan.
	u, err := svc.Create(ctx, by, cid, CreateRequest{DisplayName: "Ners Ani", Email: "ani@rs.id", Role: role.Code})
	require.NoError(t, err)
	assert.Equal(t, role.Code, repo.accounts[u.ID].Role)
	assert.ErrorIs(t, svc.DeleteRole(ctx, by, cid, role.Code), ErrRoleInUse)
	dokter := "dokter"
	require.NoError(t, svc.Update(ctx, by, cid, u.ID, UpdateRequest{Role: &dokter}))
	require.NoError(t, svc.DeleteRole(ctx, by, cid, role.Code))
	assert.Equal(t, "admin.role_deleted", rec.entries[len(rec.entries)-1].Action)
	assert.ErrorIs(t, svc.DeleteRole(ctx, by, cid, role.Code), ErrRoleNotFound)
}

func TestLastManagerRuleFollowsPermissionNotRoleName(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo, &recorder{}, limiter{true})
	cid := uuid.New()
	ctx := context.Background()
	by := admin(cid)
	// Satu-satunya pengelola RS ini memakai peran buatan "Kepala TU" (user:manage), bukan peran "admin".
	repo.roles = append(repo.roles, customRole{client: cid, Role: Role{Code: "r-tu", Label: "Kepala TU", Permissions: []string{"user:manage"}}})
	tu := identity.Account{ID: uuid.New(), ClientID: cid, Username: "tu", Email: "tu@rs.id", Role: "r-tu", Active: true}
	doc := identity.Account{ID: uuid.New(), ClientID: cid, Username: "dok", Email: "dok@rs.id", Role: "dokter", Active: true}
	repo.accounts[tu.ID], repo.accounts[doc.ID] = tu, doc

	off, dokter, adminRole := false, "dokter", "admin"
	assert.ErrorIs(t, svc.Update(ctx, by, cid, tu.ID, UpdateRequest{Active: &off}), ErrLastAdmin, "pengelola terakhir tidak bisa dinonaktifkan")
	assert.ErrorIs(t, svc.Update(ctx, by, cid, tu.ID, UpdateRequest{Role: &dokter}), ErrLastAdmin, "atau diturunkan ke peran tanpa user:manage")
	require.NoError(t, svc.Update(ctx, by, cid, tu.ID, UpdateRequest{Role: &adminRole}), "pindah ke peran lain yang juga mengelola pengguna: boleh")
	require.NoError(t, svc.Update(ctx, by, cid, doc.ID, UpdateRequest{Role: &adminRole}))
	require.NoError(t, svc.Update(ctx, by, cid, tu.ID, UpdateRequest{Active: &off}), "sudah ada pengelola lain")
}

func (f *fakeRepo) DeleteUnused(_ context.Context, clientID, id uuid.UUID, record func(db database.DBTX) error) error {
	a, ok := f.accounts[id]
	if !ok || a.ClientID != clientID || a.LastLoginAt != nil {
		return ErrUserInUse
	}
	delete(f.accounts, id)
	return record(nil)
}

func TestDeleteOnlyNeverUsedAccounts(t *testing.T) {
	repo := newFakeRepo()
	rec := &recorder{}
	svc := NewService(repo, rec, limiter{true})
	cid := uuid.New()
	ctx := context.Background()
	now := time.Now()
	adminAcc := identity.Account{ID: uuid.New(), ClientID: cid, Username: "admin", Email: "admin@rs.id", Role: "admin", Active: true, DisplayName: "Admin", LastLoginAt: &now}
	typo := identity.Account{ID: uuid.New(), ClientID: cid, Username: "salah", Email: "salah@rs.id", Role: "dokter", Active: true, DisplayName: "Salah Ketik"}
	used := identity.Account{ID: uuid.New(), ClientID: cid, Username: "dok", Email: "dok@rs.id", Role: "dokter", Active: true, DisplayName: "Dok", LastLoginAt: &now}
	repo.accounts[adminAcc.ID], repo.accounts[typo.ID], repo.accounts[used.ID] = adminAcc, typo, used
	by := auditlog.Actor{Type: auditlog.ActorUser, ID: adminAcc.ID.String(), ClientID: cid}

	assert.ErrorIs(t, svc.Delete(ctx, by, cid, adminAcc.ID), ErrCannotModifySelf)
	assert.ErrorIs(t, svc.Delete(ctx, by, cid, used.ID), ErrUserInUse, "sudah pernah login: nonaktifkan saja")
	assert.ErrorIs(t, svc.Delete(ctx, by, uuid.New(), typo.ID), identity.ErrUserNotFound, "akun RS lain tidak terlihat")

	require.NoError(t, svc.Delete(ctx, by, cid, typo.ID))
	_, ok := repo.accounts[typo.ID]
	assert.False(t, ok)
	last := rec.entries[len(rec.entries)-1]
	assert.Equal(t, "admin.user_deleted", last.Action)
	assert.Equal(t, typo.ID.String(), last.EntityID)
	assert.Equal(t, map[string]any{"role": "dokter", "active": true}, last.Before, "audit hanya metadata")

	// Admin pertama RS baru (belum pernah login) adalah pengelola terakhir: tidak boleh dihapus.
	other := uuid.New()
	first := identity.Account{ID: uuid.New(), ClientID: other, Username: "admin", Email: "admin@rs-baru.id", Role: "admin", Active: true, DisplayName: "Admin Baru"}
	repo.accounts[first.ID] = first
	assert.ErrorIs(t, svc.Delete(ctx, auditlog.Actor{Type: auditlog.ActorUser, ID: uuid.NewString(), ClientID: other}, other, first.ID), ErrLastAdmin)
}
