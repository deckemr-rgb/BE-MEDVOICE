package token

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const secret = "0123456789abcdef0123456789abcdef"

func TestIssueAndParse(t *testing.T) {
	m, err := NewManager(secret, "medvoice-test")
	require.NoError(t, err)
	c := Claims{UserID: uuid.New(), ClientID: uuid.New(), Version: 3}
	raw, exp, err := m.Issue(c, time.Hour)
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now().Add(time.Hour), exp, 5*time.Second)
	got, err := m.Parse(raw)
	require.NoError(t, err)
	assert.Equal(t, c.UserID, got.UserID)
	assert.Equal(t, c.ClientID, got.ClientID)
	assert.Equal(t, uuid.Nil, got.SessionID)
	assert.Equal(t, 3, got.Version, "versi token akun ikut di klaim")
	assert.NotEqual(t, uuid.Nil, got.ID, "jti diisi saat terbit")
	assert.WithinDuration(t, exp, got.ExpiresAt, time.Second)

	raw2, _, err := m.Issue(c, time.Hour)
	require.NoError(t, err)
	got2, err := m.Parse(raw2)
	require.NoError(t, err)
	assert.NotEqual(t, got.ID, got2.ID, "jti unik per token")
}

func TestWidgetTokenCarriesSession(t *testing.T) {
	m, _ := NewManager(secret, "x")
	c := Claims{UserID: uuid.New(), ClientID: uuid.New(), SessionID: uuid.New()}
	raw, _, err := m.Issue(c, time.Minute)
	require.NoError(t, err)
	got, err := m.Parse(raw)
	require.NoError(t, err)
	assert.Equal(t, c.SessionID, got.SessionID)
}

func TestRejects(t *testing.T) {
	m, _ := NewManager(secret, "x")
	other, _ := NewManager(strings.Repeat("z", 32), "x")
	c := Claims{UserID: uuid.New(), ClientID: uuid.New()}

	raw, _, _ := other.Issue(c, time.Minute)
	_, err := m.Parse(raw)
	assert.ErrorIs(t, err, ErrInvalid, "secret berbeda")

	m.now = func() time.Time { return time.Now().Add(-2 * time.Hour) }
	raw, _, _ = m.Issue(c, time.Minute)
	m.now = time.Now
	_, err = m.Parse(raw)
	assert.ErrorIs(t, err, ErrInvalid, "kedaluwarsa")

	_, err = m.Parse("bukan.token.jwt")
	assert.ErrorIs(t, err, ErrInvalid)

	_, _, err = m.Issue(c, 0)
	assert.Error(t, err, "ttl nol")
}

func TestSecretTooShort(t *testing.T) {
	_, err := NewManager("pendek", "x")
	assert.Error(t, err)
}

func TestAuthTimeSurvivesReissue(t *testing.T) {
	m, _ := NewManager(secret, "x")
	c := Claims{UserID: uuid.New(), ClientID: uuid.New()}
	raw, _, err := m.Issue(c, time.Hour)
	require.NoError(t, err)
	first, err := m.Parse(raw)
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), first.AuthAt, 5*time.Second, "tanpa AuthAt: waktu terbit dianggap waktu login")

	login := time.Now().Add(-3 * time.Hour)
	c.AuthAt = login
	raw, _, err = m.Issue(c, time.Hour)
	require.NoError(t, err)
	again, err := m.Parse(raw)
	require.NoError(t, err)
	assert.Equal(t, login.Unix(), again.AuthAt.Unix(), "token perpanjangan membawa waktu login semula")
}
