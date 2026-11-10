// Package token menerbitkan dan memverifikasi token akses JWT (HS256).
package token

import (
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const MinSecretLen = 32

var ErrInvalid = errors.New("token: tidak valid atau kedaluwarsa")

// Claims adalah identitas yang dibawa token: pengguna dan RS-nya. SessionID terisi hanya pada token widget,
// yang hanya berlaku untuk satu sesi konsultasi.
type Claims struct {
	UserID    uuid.UUID
	ClientID  uuid.UUID
	SessionID uuid.UUID
}

type jwtClaims struct {
	ClientID  string `json:"cid"`
	SessionID string `json:"sid,omitempty"`
	jwt.RegisteredClaims
}

type Manager struct {
	secret []byte
	issuer string
	now    func() time.Time
}

func NewManager(secret, issuer string) (*Manager, error) {
	if len(secret) < MinSecretLen {
		return nil, fmt.Errorf("token: JWT_SECRET minimal %d karakter", MinSecretLen)
	}
	return &Manager{secret: []byte(secret), issuer: issuer, now: time.Now}, nil
}

// Issue menerbitkan token dengan masa berlaku ttl dan mengembalikan waktu kedaluwarsanya.
func (m *Manager) Issue(c Claims, ttl time.Duration) (string, time.Time, error) {
	if ttl <= 0 {
		return "", time.Time{}, errors.New("token: ttl harus positif")
	}
	now := m.now()
	exp := now.Add(ttl)
	jc := jwtClaims{
		ClientID: c.ClientID.String(),
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    m.issuer,
			Subject:   c.UserID.String(),
			ID:        uuid.NewString(),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	if c.SessionID != uuid.Nil {
		jc.SessionID = c.SessionID.String()
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jc).SignedString(m.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("token: sign: %w", err)
	}
	return signed, exp, nil
}

// Parse memverifikasi tanda tangan, algoritma, issuer, dan masa berlaku.
func (m *Manager) Parse(raw string) (Claims, error) {
	var jc jwtClaims
	_, err := jwt.ParseWithClaims(raw, &jc, func(*jwt.Token) (any, error) { return m.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(m.issuer),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(m.now),
	)
	if err != nil {
		return Claims{}, ErrInvalid
	}
	uid, err := uuid.Parse(jc.Subject)
	if err != nil {
		return Claims{}, ErrInvalid
	}
	cid, err := uuid.Parse(jc.ClientID)
	if err != nil {
		return Claims{}, ErrInvalid
	}
	out := Claims{UserID: uid, ClientID: cid}
	if jc.SessionID != "" {
		if out.SessionID, err = uuid.Parse(jc.SessionID); err != nil {
			return Claims{}, ErrInvalid
		}
	}
	return out, nil
}
