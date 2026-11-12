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

// Bagian fakeRepo untuk permintaan reset: meniru aturan repository (satu pending per akun, cakupan RS, kedaluwarsa).

func (f *fakeRepo) FindForLogin(_ context.Context, ident, _ string) ([]identity.Account, error) {
	var out []identity.Account
	for _, a := range f.accounts {
		if a.Active && (a.Email == ident || a.NIP == ident || a.Username == ident) {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *fakeRepo) CreateResetRequest(_ context.Context, userID uuid.UUID, now, expiredBefore time.Time) (bool, error) {
	for i, q := range f.resets {
		if q.UserID == userID && q.Status == ResetStatusPending {
			if q.RequestedAt.Before(expiredBefore) {
				f.resets[i].RequestedAt = now
				return true, nil
			}
			return false, nil
		}
	}
	a := f.accounts[userID]
	f.resets = append(f.resets, ResetEntry{ID: uuid.New(), UserID: userID, DisplayName: a.DisplayName, Username: a.Username, Email: a.Email,
		Role: a.Role, Status: ResetStatusPending, RequestedAt: now})
	return true, nil
}

func (f *fakeRepo) ListResetRequests(_ context.Context, clientID uuid.UUID, status string) ([]ResetEntry, error) {
	var out []ResetEntry
	for _, q := range f.resets {
		if f.accounts[q.UserID].ClientID == clientID && (status == "" || q.Status == status) {
			out = append(out, q)
		}
	}
	return out, nil
}

func (f *fakeRepo) DecideResetRequest(_ context.Context, clientID, id uuid.UUID, d ResetDecision,
	record func(db database.DBTX, q ResetEntry) error) (ResetEntry, error) {
	for i, q := range f.resets {
		if q.ID != id || f.accounts[q.UserID].ClientID != clientID {
			continue
		}
		if q.Status != ResetStatusPending {
			return ResetEntry{}, ErrResetRequestDecided
		}
		q.Status, q.Note = ResetStatusRejected, d.Note
		if d.Approve {
			if q.RequestedAt.Before(d.NotBefore) {
				return ResetEntry{}, ErrResetRequestExpired
			}
			if q.UserID == d.By {
				return ResetEntry{}, ErrUseProfile
			}
			q.Status, q.Note = ResetStatusApproved, ""
			_ = f.SetPasswordHash(context.Background(), q.UserID, d.PasswordHash, true)
		}
		q.DecidedAt = &d.Now
		f.resets[i] = q
		return q, record(nil, q)
	}
	return ResetEntry{}, ErrResetRequestNotFound
}

func (f *fakeRepo) ClosePendingReset(_ context.Context, userID, _ uuid.UUID, now time.Time) error {
	for i, q := range f.resets {
		if q.UserID == userID && q.Status == ResetStatusPending {
			f.resets[i].Status, f.resets[i].DecidedAt = ResetStatusApproved, &now
		}
	}
	return nil
}

func (f *fakeRepo) Unlock(_ context.Context, clientID, id uuid.UUID) error {
	a, ok := f.accounts[id]
	if !ok || a.ClientID != clientID {
		return identity.ErrUserNotFound
	}
	a.FailedLogins, a.LockedUntil = 0, nil
	f.accounts[id] = a
	return nil
}

func resetFixture(t *testing.T) (*fakeRepo, *recorder, *service, uuid.UUID, identity.Account) {
	t.Helper()
	repo, rec := newFakeRepo(), &recorder{}
	svc := NewService(repo, rec, limiter{true}).(*service)
	cid := uuid.New()
	hash, _ := password.Hash("lama-sekali-10")
	doc := identity.Account{ID: uuid.New(), ClientID: cid, Username: "dok", Email: "dok@rs.id", DisplayName: "dr. Dok", Role: "dokter",
		Active: true, PasswordHash: hash}
	repo.accounts[doc.ID] = doc
	return repo, rec, svc, cid, doc
}

func TestRequestPasswordResetNeverRevealsAccounts(t *testing.T) {
	repo, rec, svc, cid, doc := resetFixture(t)
	ctx := context.Background()

	require.NoError(t, svc.RequestPasswordReset(ctx, "10.0.0.1", PasswordResetRequest{Username: "tidak@ada.id"}))
	assert.Empty(t, repo.resets, "akun tak dikenal: tetap sukses, tanpa baris")

	sso := identity.Account{ID: uuid.New(), ClientID: cid, Username: "D-9", Role: "dokter", Active: true} // dokter SIMRS tanpa kata sandi
	repo.accounts[sso.ID] = sso
	require.NoError(t, svc.RequestPasswordReset(ctx, "10.0.0.1", PasswordResetRequest{Username: "D-9"}))
	assert.Empty(t, repo.resets, "akun tanpa kata sandi tidak bisa direset")

	require.NoError(t, svc.RequestPasswordReset(ctx, "10.0.0.1", PasswordResetRequest{Username: " dok@rs.id "}))
	require.Len(t, repo.resets, 1)
	assert.Equal(t, doc.ID, repo.resets[0].UserID)
	require.Len(t, rec.entries, 1)
	assert.Equal(t, "user.password_reset_requested", rec.entries[0].Action)
	assert.Equal(t, cid, rec.entries[0].ClientID, "tercatat di RS pemilik akun")
	assert.Equal(t, "10.0.0.1", rec.entries[0].IP)

	require.NoError(t, svc.RequestPasswordReset(ctx, "10.0.0.1", PasswordResetRequest{Username: "dok@rs.id"}))
	assert.Len(t, repo.resets, 1, "satu permintaan tertunda per akun")
	assert.Len(t, rec.entries, 1, "pengajuan ulang tidak menambah catatan audit")

	limited := NewService(repo, rec, limiter{false})
	assert.ErrorIs(t, limited.RequestPasswordReset(ctx, "10.0.0.1", PasswordResetRequest{Username: "dok@rs.id"}), ErrRateLimited)
}

func TestApproveResetRequest(t *testing.T) {
	repo, rec, svc, cid, doc := resetFixture(t)
	ctx := context.Background()
	until := time.Now().Add(10 * time.Minute)
	doc.LockedUntil = &until
	repo.accounts[doc.ID] = doc
	require.NoError(t, svc.RequestPasswordReset(ctx, "ip", PasswordResetRequest{Username: "dok"}))
	rid := repo.resets[0].ID
	by := admin(cid)

	_, err := svc.ApproveResetRequest(ctx, by, uuid.New(), rid)
	assert.ErrorIs(t, err, ErrResetRequestNotFound, "permintaan RS lain: 404")
	_, err = svc.ApproveResetRequest(ctx, auditlog.Actor{Type: auditlog.ActorUser, ID: doc.ID.String(), ClientID: cid}, cid, rid)
	assert.ErrorIs(t, err, ErrUseProfile, "tidak boleh menyetujui permintaan sendiri")
	_, err = svc.ApproveResetRequest(ctx, auditlog.Actor{Type: auditlog.ActorSystem}, cid, rid)
	assert.Error(t, err, "keputusan harus oleh pengguna yang login")

	out, err := svc.ApproveResetRequest(ctx, by, cid, rid)
	require.NoError(t, err)
	require.NotEmpty(t, out.TemporaryPassword)
	after := repo.accounts[doc.ID]
	ok, _ := password.Verify(out.TemporaryPassword, after.PasswordHash)
	assert.True(t, ok)
	assert.True(t, after.MustChangePassword)
	assert.Equal(t, 1, after.TokenVersion, "sesi lama berakhir")
	assert.Nil(t, after.LockedUntil, "kunci akun dibuka")
	last := rec.entries[len(rec.entries)-1]
	assert.Equal(t, "admin.password_reset", last.Action)
	assert.Equal(t, doc.ID.String(), last.EntityID)

	_, err = svc.ApproveResetRequest(ctx, by, cid, rid)
	assert.ErrorIs(t, err, ErrResetRequestDecided)
	assert.ErrorIs(t, svc.RejectResetRequest(ctx, by, cid, rid, RejectResetRequest{Note: "terlambat"}), ErrResetRequestDecided)

	list, err := svc.ListResetRequests(ctx, cid, "")
	require.NoError(t, err)
	assert.Zero(t, list.Total, "bawaan hanya yang pending")
	list, err = svc.ListResetRequests(ctx, cid, "all")
	require.NoError(t, err)
	require.Equal(t, 1, list.Total)
	assert.Equal(t, ResetStatusApproved, list.Items[0].Status)
	_, err = svc.ListResetRequests(ctx, cid, "ngawur")
	assert.ErrorIs(t, err, ErrResetStatusInvalid)
}

func TestExpiredAndRejectedResetRequest(t *testing.T) {
	repo, rec, svc, cid, _ := resetFixture(t)
	ctx := context.Background()
	by := admin(cid)
	require.NoError(t, svc.RequestPasswordReset(ctx, "ip", PasswordResetRequest{Username: "dok"}))
	rid := repo.resets[0].ID

	// Lewat 24 jam: tidak bisa disetujui, daftar menandainya kedaluwarsa, pengajuan ulang menyegarkannya.
	svc.now = func() time.Time { return time.Now().Add(ResetRequestTTL + time.Hour) }
	_, err := svc.ApproveResetRequest(ctx, by, cid, rid)
	assert.ErrorIs(t, err, ErrResetRequestExpired)
	list, err := svc.ListResetRequests(ctx, cid, "pending")
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	assert.True(t, list.Items[0].Expired)
	require.NoError(t, svc.RequestPasswordReset(ctx, "ip", PasswordResetRequest{Username: "dok"}))
	require.Len(t, repo.resets, 1, "permintaan kedaluwarsa disegarkan, bukan ditambah")
	list, _ = svc.ListResetRequests(ctx, cid, "pending")
	assert.False(t, list.Items[0].Expired)

	assert.ErrorIs(t, svc.RejectResetRequest(ctx, by, cid, rid, RejectResetRequest{Note: " x "}), ErrResetNoteInvalid)
	require.NoError(t, svc.RejectResetRequest(ctx, by, cid, rid, RejectResetRequest{Note: "identitas tidak cocok"}))
	assert.Equal(t, ResetStatusRejected, repo.resets[0].Status)
	assert.Equal(t, "admin.password_reset_rejected", rec.entries[len(rec.entries)-1].Action)
	assert.Zero(t, repo.accounts[repo.resets[0].UserID].TokenVersion, "penolakan tidak menyentuh kata sandi")
}

func TestDirectResetClosesPendingRequestAndUnlock(t *testing.T) {
	repo, rec, svc, cid, doc := resetFixture(t)
	ctx := context.Background()
	by := admin(cid)
	require.NoError(t, svc.RequestPasswordReset(ctx, "ip", PasswordResetRequest{Username: "dok"}))
	_, err := svc.ResetPassword(ctx, by, cid, doc.ID, ResetRequest{})
	require.NoError(t, err)
	assert.Equal(t, ResetStatusApproved, repo.resets[0].Status, "reset langsung menuntaskan permintaan tertunda")

	until := time.Now().Add(10 * time.Minute)
	a := repo.accounts[doc.ID]
	a.FailedLogins, a.LockedUntil = 2, &until
	repo.accounts[doc.ID] = a
	before := a.PasswordHash
	assert.ErrorIs(t, svc.Unlock(ctx, by, uuid.New(), doc.ID), identity.ErrUserNotFound, "pengguna RS lain: 404")
	require.NoError(t, svc.Unlock(ctx, by, cid, doc.ID))
	a = repo.accounts[doc.ID]
	assert.Nil(t, a.LockedUntil)
	assert.Zero(t, a.FailedLogins)
	assert.Equal(t, before, a.PasswordHash, "buka kunci tidak mengubah kata sandi")
	assert.Equal(t, "admin.user_unlocked", rec.entries[len(rec.entries)-1].Action)

	got, err := svc.Get(ctx, cid, doc.ID, doc.ID)
	require.NoError(t, err)
	assert.True(t, got.IsSelf)
	_, err = svc.Get(ctx, uuid.New(), doc.ID, doc.ID)
	assert.ErrorIs(t, err, identity.ErrUserNotFound)
}
