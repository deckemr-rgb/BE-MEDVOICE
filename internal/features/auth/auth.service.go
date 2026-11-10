package auth

import (
	"context"
	"errors"
	"fmt"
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
	ok, err := password.Verify(req.Password, acc.PasswordHash)
	if err != nil {
		return TokenResponse{}, fmt.Errorf("auth: verifikasi password: %w", err)
	}
	if !ok {
		// Akun dikenal tapi kata sandi salah -> tercatat di RS-nya (admin RS bisa melihat percobaan masuk yang gagal).
		return TokenResponse{}, s.loginFailed(ctx, acc.ClientID, ident, ip)
	}
	client, err := s.Clients.GetClient(ctx, acc.ClientID)
	if err != nil {
		return TokenResponse{}, err
	}
	now := s.now()
	if err := s.Users.RecordLoginSuccess(ctx, acc.ID, now); err != nil {
		return TokenResponse{}, err
	}
	ttl := s.Config.AccessTokenTTL
	if client.SessionMinutes != nil { // masa sesi per RS (Pengaturan > Keamanan) atau bawaan server
		ttl = time.Duration(*client.SessionMinutes) * time.Minute
	}
	signed, exp, err := s.Tokens.Issue(token.Claims{UserID: acc.ID, ClientID: acc.ClientID}, ttl)
	if err != nil {
		return TokenResponse{}, err
	}
	e := auditlog.Entry{ClientID: acc.ClientID, ActorType: auditlog.ActorUser, ActorID: acc.ID.String(), Action: "auth.login", IP: ip}
	if err := s.Audit.Record(ctx, nil, e); err != nil {
		return TokenResponse{}, err
	}
	return TokenResponse{AccessToken: signed, TokenType: "Bearer", ExpiresIn: int(exp.Sub(now).Seconds())}, nil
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
		return principalFor(client, middleware.KindAPIKey, identity.Account{}, uuid.Nil, cred.IP), nil
	}
	claims, err := s.Tokens.Parse(cred.BearerToken)
	if err != nil {
		return middleware.Principal{}, ErrUnauthenticated
	}
	acc, err := s.Users.GetAccount(ctx, claims.UserID)
	if err != nil {
		if errors.Is(err, identity.ErrUserNotFound) {
			return middleware.Principal{}, ErrUnauthenticated
		}
		return middleware.Principal{}, err
	}
	if !acc.Active || acc.ClientID != claims.ClientID {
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
	return principalFor(client, middleware.KindUser, acc, claims.SessionID, cred.IP), nil
}

func principalFor(c identity.Client, kind string, a identity.Account, scope uuid.UUID, ip string) middleware.Principal {
	return middleware.Principal{Kind: kind, ClientID: c.ID, ClientName: c.Name, Adapter: c.Adapter, AllowedOrigins: c.AllowedOrigins,
		MonthlyQuota: c.MonthlyQuota, RateLimit: c.RateLimit, UserID: a.ID, Username: a.Username, SimrsUserID: a.SimrsUserID, Role: a.Role,
		SessionScope: scope, IP: ip}
}

func (s *service) IssueWidgetToken(userID, clientID, sessionID uuid.UUID) (string, time.Duration, error) {
	signed, _, err := s.Tokens.Issue(token.Claims{UserID: userID, ClientID: clientID, SessionID: sessionID}, s.Config.WidgetTokenTTL)
	return signed, s.Config.WidgetTokenTTL, err
}
