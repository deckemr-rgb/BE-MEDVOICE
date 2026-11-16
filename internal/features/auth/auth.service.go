package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apikey"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/config"
	"medvoice-server/internal/pkg/identity"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/password"
	"medvoice-server/internal/pkg/token"
)

type Deps struct {
	Users   UserDirectory
	Clients ClientDirectory
	Tokens  *token.Manager
	Keys    *apikey.Hasher
	Audit   auditlog.Recorder
	Limiter Limiter
	Config  config.Auth
}

type service struct {
	Deps
	now       func() time.Time
	dummyHash string // menyamakan waktu respons saat akun tidak ada (anti user enumeration)
}

func NewService(d Deps) (Service, error) {
	dummy, err := password.Hash(uuid.NewString())
	if err != nil {
		return nil, fmt.Errorf("auth: siapkan dummy hash: %w", err)
	}
	return &service{Deps: d, now: time.Now, dummyHash: dummy}, nil
}

func (s *service) Login(ctx context.Context, req LoginRequest, ip string) (TokenResponse, error) {
	if s.Limiter != nil && !s.Limiter.Allow("login:"+ip, s.Config.LoginRatePerMin) {
		return TokenResponse{}, ErrRateLimited
	}
	ident := strings.TrimSpace(req.Username)
	accounts, err := s.Users.FindForLogin(ctx, ident, strings.TrimSpace(req.Client))
	if err != nil {
		return TokenResponse{}, err
	}
	// Tak ditemukan / identitas ganda di beberapa RS -> ditolak (tidak menebak RS).
	if len(accounts) != 1 {
		_, _ = password.Verify(req.Password, s.dummyHash)
		return TokenResponse{}, s.loginFailed(ctx, uuid.Nil, ident, ip)
	}
	acc := accounts[0]
	now := s.now()
	// Terkunci: ditolak tanpa memeriksa kata sandi, jadi tebakan yang benar pun tidak lolos selama masa kunci.
	if acc.LockedAt(now) {
		if err := s.loginFailed(ctx, acc.ClientID, ident, ip); !errors.Is(err, ErrInvalidCredentials) {
			return TokenResponse{}, err
		}
		return TokenResponse{}, ErrAccountLocked
	}
	ok, err := password.Verify(req.Password, acc.PasswordHash)
	if err != nil {
		return TokenResponse{}, fmt.Errorf("auth: verifikasi password: %w", err)
	}
	if !ok {
		// Akun dikenal tapi kata sandi salah -> tercatat di RS-nya (admin RS bisa melihat percobaan masuk yang gagal).
		failed := s.loginFailed(ctx, acc.ClientID, ident, ip)
		if !errors.Is(failed, ErrInvalidCredentials) || s.Config.LoginMaxFailures <= 0 {
			return TokenResponse{}, failed
		}
		until, err := s.Users.RecordLoginFailure(ctx, acc.ID, s.Config.LoginMaxFailures, s.Config.LoginLockDuration, now)
		if err != nil {
			return TokenResponse{}, err
		}
		if until == nil {
			return TokenResponse{}, failed
		}
		e := auditlog.Entry{ClientID: acc.ClientID, ActorType: auditlog.ActorUser, ActorID: acc.ID.String(), Action: "auth.account_locked",
			Entity: "users", EntityID: acc.ID.String(), IP: ip, After: map[string]any{"failures": s.Config.LoginMaxFailures}}
		if err := s.Audit.Record(ctx, nil, e); err != nil {
			return TokenResponse{}, err
		}
		return TokenResponse{}, ErrAccountLocked
	}
	client, err := s.Clients.GetClient(ctx, acc.ClientID)
	if err != nil {
		return TokenResponse{}, err
	}
	if err := s.Users.RecordLoginSuccess(ctx, acc.ID, now); err != nil {
		return TokenResponse{}, err
	}
	signed, exp, err := s.Tokens.Issue(token.Claims{UserID: acc.ID, ClientID: acc.ClientID, Version: acc.TokenVersion, AuthAt: now}, s.tokenTTL(client))
	if err != nil {
		return TokenResponse{}, err
	}
	e := auditlog.Entry{ClientID: acc.ClientID, ActorType: auditlog.ActorUser, ActorID: acc.ID.String(), Action: "auth.login", IP: ip}
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return TokenResponse{}, err
	}
	return TokenResponse{AccessToken: signed, TokenType: "Bearer", ExpiresIn: int(exp.Sub(now).Seconds()),
		MustChangePassword: acc.MustChangePassword}, nil
}

// tokenTTL: masa berlaku satu token login: pengaturan RS (Pengaturan > Keamanan) atau bawaan server.
func (s *service) tokenTTL(client identity.Client) time.Duration {
	if client.SessionMinutes != nil {
		return time.Duration(*client.SessionMinutes) * time.Minute
	}
	return s.Config.AccessTokenTTL
}

func (s *service) Refresh(ctx context.Context, p middleware.Principal) (TokenResponse, error) {
	if !p.IsUser() || p.SessionScope != uuid.Nil { // kunci API dan token widget tidak diperpanjang
		return TokenResponse{}, ErrUserLoginRequired
	}
	now := s.now()
	// Batas umur sesi dihitung dari login dengan kata sandi, bukan dari perpanjangan terakhir.
	deadline := p.TokenAuthAt.Add(s.Config.SessionMaxAge)
	if s.Config.SessionMaxAge <= 0 || p.TokenAuthAt.IsZero() || !now.Before(deadline) {
		return TokenResponse{}, ErrSessionExpired
	}
	// Masa berlaku mengikuti RS asal akun (bukan RS yang sedang dimasuki pengelola platform).
	home := p.HomeClientID
	if home == uuid.Nil {
		home = p.ClientID
	}
	client, err := s.Clients.GetClient(ctx, home)
	if err != nil {
		return TokenResponse{}, err
	}
	ttl := s.tokenTTL(client)
	if left := deadline.Sub(now); ttl > left {
		ttl = left // token terakhir berakhir tepat di batas umur sesi
	}
	signed, exp, err := s.Tokens.Issue(token.Claims{UserID: p.UserID, ClientID: home, Version: p.TokenVersion, AuthAt: p.TokenAuthAt}, ttl)
	if err != nil {
		return TokenResponse{}, err
	}
	// Token lama dicabut supaya satu sesi hanya punya satu token hidup (dan logout benar-benar mengakhirinya).
	if p.TokenID != uuid.Nil {
		if err := s.Users.RevokeToken(ctx, p.UserID, p.TokenID, p.TokenExpiresAt); err != nil {
			return TokenResponse{}, err
		}
	}
	e := auditlog.Entry{ClientID: home, ActorType: auditlog.ActorUser, ActorID: p.UserID.String(), Action: "auth.token_refreshed", IP: p.IP}
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return TokenResponse{}, err
	}
	return TokenResponse{AccessToken: signed, TokenType: "Bearer", ExpiresIn: int(exp.Sub(now).Seconds()), MustChangePassword: p.MustChangePassword}, nil
}

func (s *service) Logout(ctx context.Context, p middleware.Principal) error {
	if !p.IsUser() {
		return ErrUserLoginRequired
	}
	if p.TokenID != uuid.Nil { // token lama tanpa jti tidak bisa dicabut satu per satu; ia tetap mati saat kedaluwarsa
		if err := s.Users.RevokeToken(ctx, p.UserID, p.TokenID, p.TokenExpiresAt); err != nil {
			return err
		}
	}
	e := auditlog.Entry{ClientID: p.ClientID, ActorType: auditlog.ActorUser, ActorID: p.UserID.String(), Action: "auth.logout", IP: p.IP}
	return s.Audit.Record(ctx, nil, e)
}

func (s *service) loginFailed(ctx context.Context, clientID uuid.UUID, ident, ip string) error {
	e := auditlog.Entry{ClientID: clientID, ActorType: auditlog.ActorUser, ActorID: ident, Action: "auth.login_failed", IP: ip}
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return err
	}
	return ErrInvalidCredentials
}

// Authenticate: kunci API -> RS; token -> pengguna aktif di RS aktif (token widget membawa cakupan sesi).
func (s *service) Authenticate(ctx context.Context, cred middleware.Credentials) (middleware.Principal, error) {
	if cred.APIKey != "" {
		client, keyID, err := s.Clients.FindByAPIKeyHash(ctx, s.Keys.Hash(cred.APIKey))
		if err != nil {
			if errors.Is(err, identity.ErrClientNotFound) {
				return middleware.Principal{}, ErrUnauthenticated
			}
			return middleware.Principal{}, err
		}
		if err := s.Clients.TouchAPIKey(ctx, keyID); err != nil {
			return middleware.Principal{}, err
		}
		p := principalFor(client, middleware.KindAPIKey, identity.Account{}, uuid.Nil, cred.IP)
		p.Permissions = middleware.APIKeyPermissions
		return p, nil
	}
	claims, err := s.Tokens.Parse(cred.BearerToken)
	if err != nil {
		return middleware.Principal{}, ErrUnauthenticated
	}
	acc, revoked, err := s.Users.AccountForToken(ctx, claims.UserID, claims.ID)
	if err != nil {
		if errors.Is(err, identity.ErrUserNotFound) {
			return middleware.Principal{}, ErrUnauthenticated
		}
		return middleware.Principal{}, err
	}
	if !acc.Active || acc.ClientID != claims.ClientID || revoked {
		return middleware.Principal{}, ErrUnauthenticated
	}
	// Token login mati begitu kata sandi berubah. Token widget (satu sesi, berumur pendek, diterbitkan lewat kunci API
	// untuk dokter SIMRS tanpa kata sandi) tidak membawa versi.
	widget := claims.SessionID != uuid.Nil
	if !widget && claims.Version != acc.TokenVersion {
		return middleware.Principal{}, ErrUnauthenticated
	}
	client, err := s.Clients.GetClient(ctx, acc.ClientID)
	if err != nil {
		if errors.Is(err, identity.ErrClientNotFound) {
			return middleware.Principal{}, ErrUnauthenticated
		}
		return middleware.Principal{}, err
	}
	if !client.Active {
		return middleware.Principal{}, ErrUnauthenticated
	}
	p := principalFor(client, middleware.KindUser, acc, claims.SessionID, cred.IP)
	p.Permissions = acc.Permissions
	if widget { // token widget: hanya izin klinis yang memang dimiliki pemiliknya
		p.Permissions = intersect(acc.Permissions, middleware.WidgetPermissions)
	}
	p.HomeClientID = acc.ClientID
	p.RateLimit = s.Config.UserRatePerMin // batas RS (client.RateLimit) hanya untuk kunci API
	if p.Can(middleware.PermHospitalManage) {
		p.RateLimit = 0 // pengelola platform tidak dibatasi (0 = tanpa batas); login tetap dibatasi LOGIN_RATE_PER_MIN
	}
	if cred.Hospital != "" && !widget {
		if err := s.enterHospital(ctx, &p, cred.Hospital); err != nil {
			return middleware.Principal{}, err
		}
	}
	p.TokenID, p.TokenExpiresAt = claims.ID, claims.ExpiresAt
	p.TokenAuthAt, p.TokenVersion = claims.AuthAt, claims.Version
	p.MustChangePassword = acc.MustChangePassword && !widget
	return p, nil
}

func principalFor(c identity.Client, kind string, a identity.Account, scope uuid.UUID, ip string) middleware.Principal {
	return middleware.Principal{Kind: kind, ClientID: c.ID, ClientName: c.Name, Adapter: c.Adapter, AllowedOrigins: c.AllowedOrigins,
		MonthlyQuota: c.MonthlyQuota, RateLimit: c.RateLimit, UserID: a.ID, Username: a.Username, SimrsUserID: a.SimrsUserID, Role: a.Role,
		SessionScope: scope, IP: ip}
}

// enterHospital menjadikan RS hid sebagai konteks request: hanya pengelola platform (hospital:manage). Data, adapter,
// kuota, dan audit request itu menjadi milik RS tersebut, dan ia memegang seluruh izin rumah sakit di sana; pelaku
// (UserID) tetap akun superadmin, jadi setiap tindakannya tercatat atas namanya di audit RS itu.
func (s *service) enterHospital(ctx context.Context, p *middleware.Principal, hid string) error {
	if !p.Can(middleware.PermHospitalManage) {
		return ErrHospitalContextForbidden
	}
	id, err := uuid.Parse(hid)
	if err != nil {
		return ErrHospitalContextNotFound
	}
	target, err := s.Clients.GetClient(ctx, id)
	if err != nil {
		if errors.Is(err, identity.ErrClientNotFound) {
			return ErrHospitalContextNotFound
		}
		return err
	}
	if target.IsPlatform {
		return ErrHospitalContextNotFound
	}
	p.ClientID, p.ClientName, p.Adapter, p.MonthlyQuota = target.ID, target.Name, target.Adapter, target.MonthlyQuota
	p.ActingInHospital = true
	perms := slices.Clone(p.Permissions)
	for _, perm := range middleware.HospitalPermissions {
		if !slices.Contains(perms, perm) {
			perms = append(perms, perm)
		}
	}
	p.Permissions = perms
	return nil
}

func intersect(have, allowed []string) []string {
	out := make([]string, 0, len(allowed))
	for _, x := range have {
		if slices.Contains(allowed, x) {
			out = append(out, x)
		}
	}
	return out
}

func (s *service) IssueWidgetToken(userID, clientID, sessionID uuid.UUID) (string, time.Duration, error) {
	signed, _, err := s.Tokens.Issue(token.Claims{UserID: userID, ClientID: clientID, SessionID: sessionID}, s.Config.WidgetTokenTTL)
	return signed, s.Config.WidgetTokenTTL, err
}
