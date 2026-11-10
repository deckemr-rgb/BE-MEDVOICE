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

func (f *fakeUsers) GetAccount(_ context.Context, id uuid.UUID) (identity.Account, error) {
	for _, a := range f.accounts {
		if a.ID == id {
			return a, nil
		}
	}
	return identity.Account{}, identity.ErrUserNotFound
}

func (f *fakeUsers) RecordLoginSuccess(_ context.Context, id uuid.UUID, _ time.Time) error {
	f.logins = append(f.logins, id)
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
		DisplayName: "dr. Budi", Role: "dokter", PasswordHash: hash, Active: true}
	tokens, _ := token.NewManager("0123456789abcdef0123456789abcdef", "test")
	keys, _ := apikey.New("pepper-0123456789abcdef")
	raw, _, h, _ := keys.Generate()
	f := &fixture{users: &fakeUsers{accounts: []identity.Account{doctor}}, clients: &fakeClients{clients: map[uuid.UUID]identity.Client{client.ID: client}, keys: map[string]uuid.UUID{h: client.ID}},
		audit: &recorder{}, tokens: tokens, keys: keys, doctor: doctor, client: client, rawKey: raw}
	svc, err := NewService(Deps{Users: f.users, Clients: f.clients, Tokens: tokens, Keys: keys, Audit: f.audit, Limiter: limiter{allow},
		Config: config.Auth{AccessTokenTTL: 8 * time.Hour, WidgetTokenTTL: time.Hour, LoginRatePerMin: 10}})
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
	assert.Equal(t, "D-1", p.SimrsUserID)
	assert.Equal(t, []string{"http://rs.example"}, p.AllowedOrigins)

	sid := uuid.New()
	tok, ttl, err := f.svc.IssueWidgetToken(f.doctor.ID, f.client.ID, sid)
	require.NoError(t, err)
	assert.Equal(t, time.Hour, ttl)
	p, err = f.svc.Authenticate(context.Background(), middleware.Credentials{BearerToken: tok})
	require.NoError(t, err)
	assert.Equal(t, sid, p.SessionScope)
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
