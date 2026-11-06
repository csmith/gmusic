package ui

import (
	"testing"

	"gioui.org/app"

	"chameth.com/gmusic/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRaiseBeforeWindowAppliesAtFirstEvent(t *testing.T) {
	a := newTestApp(t, config.Config{})
	_, raises := windowCalls(a)
	require.Nil(t, a.window, "a test app has no window")

	a.Raise()
	assert.Zero(t, *raises)

	wake(t, a)
	assert.Equal(t, 1, *raises)
}

func TestRaiseOnLiveWindowWaitsForWindowLoop(t *testing.T) {
	a := newTestApp(t, config.Config{})
	_, raises := windowCalls(a)
	// A driver-less window: Invalidate needs no display.
	a.mu.Lock()
	a.window = new(app.Window)
	a.mu.Unlock()

	a.Raise()
	assert.Zero(t, *raises, "only the window loop may touch the window")

	wake(t, a)
	assert.Equal(t, 1, *raises)

	wake(t, a)
	assert.Equal(t, 1, *raises, "a request is consumed once")
}
