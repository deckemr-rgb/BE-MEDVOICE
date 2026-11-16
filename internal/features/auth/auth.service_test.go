package auth

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"medvoice-server/internal/pkg/apikey"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/config"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/identity"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/password"
	"medvoice-server/internal/pkg/token"
)

func init() {
	password.Params.Memory, password.Params.Iterations, password.Params.Parallelism = 8*1024, 1, 1
}

type fakeUsers struct {
	accounts []identity.Account
	logins   []uuid.UUID
	revoked  map[uuid.UUID]time.Time
}

func (f *fakeUsers) find(id uuid.UUID) *identity.Account {
	for i := range f.accounts {
		if f.accounts[i].ID == id {
			return &f.accounts[i]
		}
	}
	return nil
}

func (f *fakeUsers) FindForLogin(_ context.Context, ident, client string) ([]identity.Account, error) {
	var out []identity.Account
	for _, a := range f.accounts {
		if a.Active && (a.Email == ident || a.NIP == ident || a.Username == ident) {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *fakeUsers) AccountForToken(_ context.Context, id, jti uuid.UUID) (identity.Account, bool, error) {
	a := f.find(id)
	if a == nil {
		return identity.Account{}, false, identity.ErrUserNotFound
	}
	_, revoked := f.revoked[jti]
	return *a, revoked, nil
}

func (f *fakeUsers) RecordLoginSuccess(_ context.Context, id uuid.UUID, _ time.Time) error {
	f.logins = append(f.logins, id)
	if a := f.find(id); a != nil {
		a.FailedLogins, a.LockedUntil = 0, nil
	}
	return nil
}

// RecordLoginFailure meniru repository: kegagalan ke-max mengunci akun dan mengulang hitungan.
func (f *fakeUsers) RecordLoginFailure(_ context.Context, id uuid.UUID, max int, lock time.Duration, at time.Time) (*time.Time, error) {
	a := f.find(id)
	if a == nil {
		return nil, identity.ErrUserNotFound
	}
	if a.FailedLogins+1 >= max {
		until := at.Add(lock)
		a.FailedLogins, a.LockedUntil = 0, &until
		return &until, nil
	}
	a.FailedLogins++
	return nil, nil
}

func (f *fakeUsers) RevokeToken(_ context.Context, _, jti uuid.UUID, exp time.Time) error {
	if f.revoked == nil {
		f.revoked = map[uuid.UUID]time.Time{}
	}
	f.revoked[jti] = exp
	return nil
}

type fakeClients struct {
	clients map[uuid.UUID]identity.Client
	keys    map[string]uuid.UUID // hash -> client
	touched int
}

func (f *fakeClients) GetClient(_ context.Context, id uuid.UUID) (identity.Client, error) {
	c, ok := f.clients[id]
	if !ok {
		return identity.Client{}, identity.ErrClientNotFound
	}
	return c, nil
}

func (f *fakeClients) FindByAPIKeyHash(_ context.Context, hash string) (identity.Client, uuid.UUID, error) {
	cid, ok := f.keys[hash]
	if !ok {
		return identity.Client{}, uuid.Nil, identity.ErrClientNotFound
	}
	return f.clients[cid], uuid.New(), nil
}

func (f *fakeClients) TouchAPIKey(context.Context, uuid.UUID) error { f.touched++; return nil }

type recorder struct{ entries []auditlog.Entry }

func (r *recorder) Record(_ context.Context, _ database.DBTX, e auditlog.Entry) error {
	r.entries = append(r.entries, e)
	return nil
}

type limiter struct{ allow bool }

func (l limiter) Allow(string, int) bool { return l.allow }

type fixture struct {
	svc     Service
	users   *fakeUsers
	clients *fakeClients
	audit   *recorder
	tokens  *token.Manager
	keys    *apikey.Hasher
	doctor  identity.Account
	client  identity.Client
	rawKey  string
}

func setup(t *testing.T, allow bool) *fixture {
	t.Helper()
	hash, _ := password.Hash("rahasia-dokter")
	mins := 30
	client := identity.Client{ID: uuid.New(), Name: "rs-uji", Adapter: "mock", Active: true, RateLimit: 60, SessionMinutes: &mins, AllowedOrigins: []string{"http://rs.example"}}
	doctor := identity.Account{ID: uuid.New(), ClientID: client.ID, Username: "budi", Email: "budi@rs.example", NIP: "123", SimrsUserID: "D-1",
		DisplayName: "dr. Budi", Role: "dokter", PasswordHash: hash, Active: true,
		Permissions: []string{middleware.PermQueueView, middleware.PermSessionRecord, middleware.PermSessionRead, middleware.PermSOAPEdit}}
	tokens, _ := token.NewManager("0123456789abcdef0123456789abcdef", "test")
	keys, _ := apikey.New("pepper-0123456789abcdef")
	raw, _, h, _ := keys.Generate()
	f := &fixture{users: &fakeUsers{accounts: []identity.Account{doctor}}, clients: &fakeClients{clients: map[uuid.UUID]identity.Client{client.ID: client}, keys: map[string]uuid.UUID{h: client.ID}},
		audit: &recorder{}, tokens: tokens, keys: keys, doctor: doctor, client: client, rawKey: raw}
	svc, err := NewService(Deps{Users: f.users, Clients: f.clients, Tokens: tokens, Keys: keys, Audit: f.audit, Limiter: limiter{allow},
		Config: config.Auth{AccessTokenTTL: 8 * time.Hour, WidgetTokenTTL: time.Hour, SessionMaxAge: 2 * time.Hour, LoginRatePerMin: 10, UserRatePerMin: 300,
			LoginMaxFailures: 3, LoginLockDuration: 15 * time.Minute}})
	require.NoError(t, err)
	f.svc = svc
	return f
}

func TestLoginSuccessUsesClientSessionMinutes(t *testing.T) {
	f := setup(t, true)
	res, err := f.svc.Login(context.Background(), LoginRequest{Username: "budi@rs.example", Password: "rahasia-dokter"}, "10.0.0.1")
	require.NoError(t, err)
	assert.Equal(t, "Bearer", res.TokenType)
	assert.Equal(t, 30*60, res.ExpiresIn, "masa sesi per RS, bukan bawaan 8 jam")
	claims, err := f.tokens.Parse(res.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, f.doctor.ID, claims.UserID)
	assert.Equal(t, f.client.ID, claims.ClientID)
	assert.Equal(t, []uuid.UUID{f.doctor.ID}, f.users.logins)
	require.Len(t, f.audit.entries, 1)
	assert.Equal(t, "auth.login", f.audit.entries[0].Action)
	assert.Equal(t, f.client.ID, f.audit.entries[0].ClientID)
}

func TestLoginByNIPAndUsername(t *testing.T) {
	f := setup(t, true)
	for _, ident := range []string{"123", "budi"} {
		_, err := f.svc.Login(context.Background(), LoginRequest{Username: ident, Password: "rahasia-dokter"}, "ip")
		assert.NoError(t, err, ident)
	}
}

func TestLoginWrongPasswordAuditedOnClient(t *testing.T) {
	f := setup(t, true)
	_, err := f.svc.Login(context.Background(), LoginRequest{Username: "budi@rs.example", Password: "salah"}, "10.0.0.1")
	assert.ErrorIs(t, err, ErrInvalidCredentials)
	require.Len(t, f.audit.entries, 1)
	assert.Equal(t, "auth.login_failed", f.audit.entries[0].Action)
	assert.Equal(t, f.client.ID, f.audit.entries[0].ClientID, "akun dikenal: tercatat di RS-nya")
	assert.Empty(t, f.users.logins)
}

func TestLoginUnknownAndAmbiguousRejected(t *testing.T) {
	f := setup(t, true)
	_, err := f.svc.Login(context.Background(), LoginRequest{Username: "tidak@ada.example", Password: "x"}, "ip")
	assert.ErrorIs(t, err, ErrInvalidCredentials)
	assert.Equal(t, uuid.Nil, f.audit.entries[0].ClientID, "akun tak dikenal: tanpa RS")

	// Identitas yang sama di dua RS -> ditolak (tidak menebak RS).
	dup := f.doctor
	dup.ID, dup.ClientID = uuid.New(), uuid.New()
	f.users.accounts = append(f.users.accounts, dup)
	_, err = f.svc.Login(context.Background(), LoginRequest{Username: "budi@rs.example", Password: "rahasia-dokter"}, "ip")
	assert.ErrorIs(t, err, ErrInvalidCredentials)
}

func TestLoginRateLimited(t *testing.T) {
	f := setup(t, false)
	_, err := f.svc.Login(context.Background(), LoginRequest{Username: "budi@rs.example", Password: "rahasia-dokter"}, "ip")
	assert.ErrorIs(t, err, ErrRateLimited)
}

func TestAuthenticateAPIKey(t *testing.T) {
	f := setup(t, true)
	p, err := f.svc.Authenticate(context.Background(), middleware.Credentials{APIKey: f.rawKey, IP: "1.2.3.4"})
	require.NoError(t, err)
	assert.True(t, p.IsAPIKey())
	assert.Equal(t, f.client.ID, p.ClientID)
	assert.Equal(t, "mock", p.Adapter)
	assert.Equal(t, 60, p.RateLimit, "kunci API: batas RS")
	assert.Equal(t, middleware.APIKeyPermissions, p.Permissions, "kunci API: izin integrasi tetap")
	assert.Equal(t, uuid.Nil, p.UserID)
	assert.Equal(t, 1, f.clients.touched)

	_, err = f.svc.Authenticate(context.Background(), middleware.Credentials{APIKey: "mvk_salah"})
	assert.ErrorIs(t, err, ErrUnauthenticated)
}

func TestAuthenticateTokenAndWidgetScope(t *testing.T) {
	f := setup(t, true)
	res, err := f.svc.Login(context.Background(), LoginRequest{Username: "budi", Password: "rahasia-dokter"}, "ip")
	require.NoError(t, err)
	p, err := f.svc.Authenticate(context.Background(), middleware.Credentials{BearerToken: res.AccessToken})
	require.NoError(t, err)
	assert.True(t, p.IsUser())
	assert.False(t, p.IsScoped())
	assert.Equal(t, "dokter", p.Role)
	assert.Equal(t, 300, p.RateLimit, "pengguna login: batas per orang, bukan batas RS")
	assert.True(t, p.Can(middleware.PermQueueView) && p.Can(middleware.PermSOAPEdit), "izin dari peran akun")
	assert.False(t, p.Can(middleware.PermSOAPApprove))
	assert.Equal(t, "D-1", p.SimrsUserID)
	assert.Equal(t, []string{"http://rs.example"}, p.AllowedOrigins)

	sid := uuid.New()
	tok, ttl, err := f.svc.IssueWidgetToken(f.doctor.ID, f.client.ID, sid)
	require.NoError(t, err)
	assert.Equal(t, time.Hour, ttl)
	p, err = f.svc.Authenticate(context.Background(), middleware.Credentials{BearerToken: tok})
	require.NoError(t, err)
	assert.Equal(t, sid, p.SessionScope)
	assert.Equal(t, []string{middleware.PermSessionRecord, middleware.PermSessionRead, middleware.PermSOAPEdit}, p.Permissions,
		"token widget: irisan izin pemilik dengan izin widget (tanpa queue:view, tanpa izin yang tidak ia miliki)")
}

func TestAuthenticateRejectsInactiveUserOrClient(t *testing.T) {
	f := setup(t, true)
	res, _ := f.svc.Login(context.Background(), LoginRequest{Username: "budi", Password: "rahasia-dokter"}, "ip")

	f.users.accounts[0].Active = false
	_, err := f.svc.Authenticate(context.Background(), middleware.Credentials{BearerToken: res.AccessToken})
	assert.ErrorIs(t, err, ErrUnauthenticated, "akun dinonaktifkan berlaku seketika")

	f.users.accounts[0].Active = true
	c := f.clients.clients[f.client.ID]
	c.Active = false
	f.clients.clients[f.client.ID] = c
	_, err = f.svc.Authenticate(context.Background(), middleware.Credentials{BearerToken: res.AccessToken})
	assert.ErrorIs(t, err, ErrUnauthenticated, "RS dinonaktifkan")
}

func actions(r *recorder) []string {
	out := make([]string, len(r.entries))
	for i, e := range r.entries {
		out[i] = e.Action
	}
	return out
}

func TestLoginLocksAccountAfterRepeatedFailures(t *testing.T) {
	f := setup(t, true)
	ctx := context.Background()
	wrong := LoginRequest{Username: "budi@rs.example", Password: "salah"}
	right := LoginRequest{Username: "budi@rs.example", Password: "rahasia-dokter"}

	for i := 1; i <= 2; i++ {
		_, err := f.svc.Login(ctx, wrong, "ip")
		assert.ErrorIs(t, err, ErrInvalidCredentials, "percobaan %d belum mengunci", i)
	}
	_, err := f.svc.Login(ctx, wrong, "ip")
	assert.ErrorIs(t, err, ErrAccountLocked, "kegagalan ke-3 mengunci akun")
	assert.Equal(t, []string{"auth.login_failed", "auth.login_failed", "auth.login_failed", "auth.account_locked"}, actions(f.audit))
	assert.Equal(t, f.client.ID, f.audit.entries[3].ClientID, "kunci akun tercatat di RS-nya")

	_, err = f.svc.Login(ctx, right, "ip")
	assert.ErrorIs(t, err, ErrAccountLocked, "kata sandi benar pun ditolak selama terkunci")
	assert.Empty(t, f.users.logins)

	// Masa kunci habis: kata sandi benar diterima lagi dan hitungan gagal dikosongkan.
	past := time.Now().Add(-time.Minute)
	f.users.accounts[0].LockedUntil = &past
	_, err = f.svc.Login(ctx, right, "ip")
	require.NoError(t, err)
	assert.Zero(t, f.users.accounts[0].FailedLogins)
	assert.Nil(t, f.users.accounts[0].LockedUntil)
}

func TestLoginSuccessResetsFailureCount(t *testing.T) {
	f := setup(t, true)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		_, err := f.svc.Login(ctx, LoginRequest{Username: "budi", Password: "salah"}, "ip")
		assert.ErrorIs(t, err, ErrInvalidCredentials)
	}
	_, err := f.svc.Login(ctx, LoginRequest{Username: "budi", Password: "rahasia-dokter"}, "ip")
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		_, err := f.svc.Login(ctx, LoginRequest{Username: "budi", Password: "salah"}, "ip")
		assert.ErrorIs(t, err, ErrInvalidCredentials, "hitungan mulai dari nol setelah login berhasil")
	}
}

func TestLoginWithoutLockoutWhenDisabled(t *testing.T) {
	f := setup(t, true)
	svc, err := NewService(Deps{Users: f.users, Clients: f.clients, Tokens: f.tokens, Keys: f.keys, Audit: f.audit, Limiter: limiter{true},
		Config: config.Auth{AccessTokenTTL: time.Hour, WidgetTokenTTL: time.Hour, LoginRatePerMin: 10}})
	require.NoError(t, err)
	for i := 0; i < 6; i++ {
		_, err := svc.Login(context.Background(), LoginRequest{Username: "budi", Password: "salah"}, "ip")
		assert.ErrorIs(t, err, ErrInvalidCredentials)
	}
	assert.Nil(t, f.users.accounts[0].LockedUntil, "LOGIN_MAX_FAILURES=0: tanpa kunci akun")
}

func TestLogoutRevokesOnlyThatToken(t *testing.T) {
	f := setup(t, true)
	ctx := context.Background()
	login := func() string {
		res, err := f.svc.Login(ctx, LoginRequest{Username: "budi", Password: "rahasia-dokter"}, "ip")
		require.NoError(t, err)
		return res.AccessToken
	}
	laptop, phone := login(), login()

	p, err := f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: laptop, IP: "10.0.0.9"})
	require.NoError(t, err)
	assert.NotEqual(t, uuid.Nil, p.TokenID)
	assert.False(t, p.TokenExpiresAt.IsZero())
	require.NoError(t, f.svc.Logout(ctx, p))
	assert.Equal(t, "auth.logout", f.audit.entries[len(f.audit.entries)-1].Action)

	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: laptop})
	assert.ErrorIs(t, err, ErrUnauthenticated, "token yang di-logout ditolak")
	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: phone})
	assert.NoError(t, err, "token perangkat lain tetap berlaku")

	key, err := f.svc.Authenticate(ctx, middleware.Credentials{APIKey: f.rawKey})
	require.NoError(t, err)
	assert.ErrorIs(t, f.svc.Logout(ctx, key), ErrUserLoginRequired, "kunci API tidak punya sesi login")
}

func TestPasswordChangeInvalidatesLoginTokensButNotWidget(t *testing.T) {
	f := setup(t, true)
	ctx := context.Background()
	res, err := f.svc.Login(ctx, LoginRequest{Username: "budi", Password: "rahasia-dokter"}, "ip")
	require.NoError(t, err)
	widget, _, err := f.svc.IssueWidgetToken(f.doctor.ID, f.client.ID, uuid.New())
	require.NoError(t, err)

	f.users.accounts[0].TokenVersion++ // yang dilakukan users.SetPasswordHash saat kata sandi diganti/direset

	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: res.AccessToken})
	assert.ErrorIs(t, err, ErrUnauthenticated, "token login lama mati setelah kata sandi berubah")
	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: widget})
	assert.NoError(t, err, "token widget tidak membawa versi")

	res, err = f.svc.Login(ctx, LoginRequest{Username: "budi", Password: "rahasia-dokter"}, "ip")
	require.NoError(t, err)
	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: res.AccessToken})
	assert.NoError(t, err, "login ulang menerbitkan token dengan versi baru")
}

func TestMustChangePasswordFlag(t *testing.T) {
	f := setup(t, true)
	ctx := context.Background()
	f.users.accounts[0].MustChangePassword = true

	res, err := f.svc.Login(ctx, LoginRequest{Username: "budi", Password: "rahasia-dokter"}, "ip")
	require.NoError(t, err)
	assert.True(t, res.MustChangePassword)
	p, err := f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: res.AccessToken})
	require.NoError(t, err)
	assert.True(t, p.MustChangePassword)

	widget, _, err := f.svc.IssueWidgetToken(f.doctor.ID, f.client.ID, uuid.New())
	require.NoError(t, err)
	p, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: widget})
	require.NoError(t, err)
	assert.False(t, p.MustChangePassword, "token widget tidak diwajibkan ganti kata sandi")
}

func TestSuperadminIsNotRateLimited(t *testing.T) {
	f := setup(t, true)
	f.users.accounts[0].Role = middleware.RoleSuperadmin
	f.users.accounts[0].Permissions = []string{middleware.PermHospitalManage, middleware.PermSystemRead}
	res, err := f.svc.Login(context.Background(), LoginRequest{Username: "budi", Password: "rahasia-dokter"}, "ip")
	require.NoError(t, err)
	p, err := f.svc.Authenticate(context.Background(), middleware.Credentials{BearerToken: res.AccessToken})
	require.NoError(t, err)
	assert.Zero(t, p.RateLimit, "0 = middleware tidak menerapkan batas")
}

func TestPlatformManagerWorksInsideAHospital(t *testing.T) {
	f := setup(t, true)
	ctx := context.Background()
	platform := identity.Client{ID: uuid.New(), Name: "medvoice-platform", IsPlatform: true, Active: true}
	f.clients.clients[platform.ID] = platform
	hash, _ := password.Hash("rahasia-superadmin")
	sa := identity.Account{ID: uuid.New(), ClientID: platform.ID, Username: "sa", Email: "sa@p.example", Role: "superadmin", PasswordHash: hash, Active: true,
		Permissions: []string{middleware.PermHospitalManage, middleware.PermSystemRead, middleware.PermUserManage, middleware.PermAuditRead}}
	f.users.accounts = append(f.users.accounts, sa)
	res, err := f.svc.Login(ctx, LoginRequest{Username: "sa", Password: "rahasia-superadmin"}, "ip")
	require.NoError(t, err)

	p, err := f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: res.AccessToken})
	require.NoError(t, err)
	assert.Equal(t, platform.ID, p.ClientID)
	assert.False(t, p.ActingInHospital)
	assert.False(t, p.Can(middleware.PermVisitManage), "tanpa konteks RS: tidak ada izin data rumah sakit")

	p, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: res.AccessToken, Hospital: f.client.ID.String()})
	require.NoError(t, err)
	assert.True(t, p.ActingInHospital)
	assert.Equal(t, f.client.ID, p.ClientID, "data dan audit request ini milik RS yang dipilih")
	assert.Equal(t, "rs-uji", p.ClientName)
	assert.Equal(t, platform.ID, p.HomeClientID)
	assert.Equal(t, sa.ID, p.UserID, "pelaku tetap akun superadmin")
	for _, perm := range middleware.HospitalPermissions {
		assert.True(t, p.Can(perm), perm)
	}
	assert.True(t, p.Can(middleware.PermHospitalManage) && p.Can(middleware.PermSystemRead), "izin platform tetap ada")

	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: res.AccessToken, Hospital: uuid.NewString()})
	assert.ErrorIs(t, err, ErrHospitalContextNotFound)
	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: res.AccessToken, Hospital: "bukan-uuid"})
	assert.ErrorIs(t, err, ErrHospitalContextNotFound)
	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: res.AccessToken, Hospital: platform.ID.String()})
	assert.ErrorIs(t, err, ErrHospitalContextNotFound, "client platform bukan rumah sakit")

	// Pengguna RS (dokter/admin) tidak bisa memakai header ini untuk masuk ke RS lain.
	doc, err := f.svc.Login(ctx, LoginRequest{Username: "budi", Password: "rahasia-dokter"}, "ip")
	require.NoError(t, err)
	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: doc.AccessToken, Hospital: f.client.ID.String()})
	assert.ErrorIs(t, err, ErrHospitalContextForbidden)
	// Kunci API mengabaikannya: tetap RS pemilik kunci.
	key, err := f.svc.Authenticate(ctx, middleware.Credentials{APIKey: f.rawKey, Hospital: uuid.NewString()})
	require.NoError(t, err)
	assert.Equal(t, f.client.ID, key.ClientID)
}

// Sesi bergulir: token yang masih berlaku ditukar dengan token baru; token lama mati, waktu login tetap terbawa.
func TestRefreshIssuesNewTokenAndRevokesOld(t *testing.T) {
	f := setup(t, true)
	ctx := context.Background()
	res, err := f.svc.Login(ctx, LoginRequest{Username: "budi@rs.example", Password: "rahasia-dokter"}, "10.0.0.1")
	require.NoError(t, err)
	old, err := f.tokens.Parse(res.AccessToken)
	require.NoError(t, err)
	p, err := f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: res.AccessToken, IP: "10.0.0.1"})
	require.NoError(t, err)

	fresh, err := f.svc.Refresh(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, 30*60, fresh.ExpiresIn, "masa berlaku penuh lagi (pengaturan RS)")
	next, err := f.tokens.Parse(fresh.AccessToken)
	require.NoError(t, err)
	assert.NotEqual(t, old.ID, next.ID)
	assert.Equal(t, old.AuthAt.Unix(), next.AuthAt.Unix(), "waktu login tidak ikut bergeser")
	assert.Equal(t, f.doctor.ID, next.UserID)

	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: res.AccessToken})
	require.ErrorIs(t, err, ErrUnauthenticated, "token lama dicabut")
	_, err = f.svc.Authenticate(ctx, middleware.Credentials{BearerToken: fresh.AccessToken})
	require.NoError(t, err)
	assert.Equal(t, "auth.token_refreshed", f.audit.entries[len(f.audit.entries)-1].Action)
}

// Batas umur sesi dihitung dari login: mendekati batas, token terakhir dipendekkan; melewati batas, wajib login lagi.
func TestRefreshStopsAtSessionMaxAge(t *testing.T) {
	f := setup(t, true)
	ctx := context.Background()
	base := middleware.Principal{Kind: middleware.KindUser, UserID: f.doctor.ID, ClientID: f.client.ID, HomeClientID: f.client.ID, TokenID: uuid.New(),
		TokenExpiresAt: time.Now().Add(10 * time.Minute)}

	near := base
	near.TokenAuthAt = time.Now().Add(-2*time.Hour + 5*time.Minute) // sisa 5 menit dari batas 2 jam
	res, err := f.svc.Refresh(ctx, near)
	require.NoError(t, err)
	assert.InDelta(t, 5*60, res.ExpiresIn, 5, "tidak melewati batas umur sesi walau masa token RS 30 menit")

	past := base
	past.TokenAuthAt = time.Now().Add(-2*time.Hour - time.Minute)
	_, err = f.svc.Refresh(ctx, past)
	require.ErrorIs(t, err, ErrSessionExpired)
}

func TestRefreshRejectsWidgetTokenAndAPIKey(t *testing.T) {
	f := setup(t, true)
	ctx := context.Background()
	widget := middleware.Principal{Kind: middleware.KindUser, UserID: f.doctor.ID, ClientID: f.client.ID, SessionScope: uuid.New(), TokenAuthAt: time.Now()}
	_, err := f.svc.Refresh(ctx, widget)
	require.ErrorIs(t, err, ErrUserLoginRequired, "token widget hanya untuk satu sesi konsultasi dan tidak diperpanjang")
	_, err = f.svc.Refresh(ctx, middleware.Principal{Kind: middleware.KindAPIKey, ClientID: f.client.ID})
	require.ErrorIs(t, err, ErrUserLoginRequired)
}
