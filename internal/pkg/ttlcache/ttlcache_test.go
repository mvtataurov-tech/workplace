package ttlcache

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetSetDelete(t *testing.T) {
	c := New[string](time.Minute)
	_, ok := c.Get("k")
	require.False(t, ok)

	c.Set("k", "v")
	v, ok := c.Get("k")
	require.True(t, ok)
	assert.Equal(t, "v", v)

	c.Delete("k")
	_, ok = c.Get("k")
	assert.False(t, ok)
	assert.Equal(t, 0, c.Len())
}

func TestExpiry(t *testing.T) {
	c := New[int](time.Second)
	base := time.Now()
	c.SetClock(func() time.Time { return base })
	c.Set("k", 42)

	v, ok := c.Get("k")
	require.True(t, ok)
	assert.Equal(t, 42, v)

	// Через TTL — промах и вытеснение записи.
	c.SetClock(func() time.Time { return base.Add(2 * time.Second) })
	_, ok = c.Get("k")
	assert.False(t, ok)
	assert.Equal(t, 0, c.Len())
}

func TestZeroTTLNeverExpires(t *testing.T) {
	c := New[string](0)
	base := time.Now()
	c.SetClock(func() time.Time { return base })
	c.Set("k", "v")
	c.SetClock(func() time.Time { return base.Add(time.Hour) })
	v, ok := c.Get("k")
	require.True(t, ok)
	assert.Equal(t, "v", v)
}
