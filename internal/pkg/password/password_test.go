package password

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func init() {
	Params.Memory, Params.Iterations, Params.Parallelism = 8*1024, 1, 1 // test cepat
}

func TestHashVerify(t *testing.T) {
	h, err := Hash("kata-sandi-rahasia")
	require.NoError(t, err)
	ok, err := Verify("kata-sandi-rahasia", h)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = Verify("salah", h)
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestEmptyHashNeverMatches(t *testing.T) {
	ok, err := Verify("apa pun", "")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestBadFormat(t *testing.T) {
	_, err := Verify("x", "$md5$abc")
	assert.ErrorIs(t, err, ErrInvalidHash)
}

func TestRandomIsUnique(t *testing.T) {
	a, _ := Random()
	b, _ := Random()
	assert.NotEqual(t, a, b)
	assert.GreaterOrEqual(t, len(a), MinLen)
}
