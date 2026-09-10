package ui

import (
	"testing"

	"gioui.org/app"

	"chameth.com/gmusic/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A second launch's activation request arrives from a goroutine that may
// run before the window exists; it must queue, survive until the window is
// created and be consumed exactly once.

func TestRaiseQueuedBeforeWindow(t *testing.T) {
	a := newTestApp(t, config.Config{})
	require.Nil(t, a.window, "a test app has no window; the request must queue")

	a.Raise()
	assert.True(t, a.takePendingRaise(), "the queued request must be handed to Run")
	assert.False(t, a.takePendingRaise(), "a request is consumed once")
}

func TestRaiseOnLiveWindowDoesNotQueue(t *testing.T) {
	a := newTestApp(t, config.Config{})
	// A driver-less window: Perform queues the action inside Gio and
	// needs no display.
	w := new(app.Window)
	a.mu.Lock()
	a.window = w
	a.mu.Unlock()

	a.Raise()
	assert.False(t, a.takePendingRaise(), "a request for an existing window is performed, not queued")
}
