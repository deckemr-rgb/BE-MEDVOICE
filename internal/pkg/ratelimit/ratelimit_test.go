package ratelimit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestFixedWindow(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := New(time.Minute)
	l.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		assert.True(t, l.Allow("a", 3), "percobaan %d", i+1)
	}
	assert.False(t, l.Allow("a", 3), "melewati batas")
	assert.True(t, l.Allow("b", 3), "kunci lain tidak terpengaruh")
	assert.Equal(t, time.Minute, l.RetryAfter("a"))

	now = now.Add(61 * time.Second)
	assert.True(t, l.Allow("a", 3), "jendela baru")
	assert.Zero(t, l.RetryAfter("tidak-ada"))
}

func TestPerKeyMax(t *testing.T) {
	l := New(time.Minute)
	assert.True(t, l.Allow("x", 1))
	assert.False(t, l.Allow("x", 1))
	assert.True(t, l.Allow("y", 2))
	assert.True(t, l.Allow("y", 2))
	assert.False(t, l.Allow("y", 2))
}
