package ui

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/player"
)

// tempRunState builds a snapshot-shaped state: a two-track source queue
// parked at index 1 with a two-track play-next run whose first track is
// current.
func tempRunState(playing bool) player.State {
	return player.State{
		Queue: []player.Track{
			{ID: "t1", Title: "One", Artist: "Duo"},
			{ID: "t2", Title: "Two", Artist: ""},
		},
		Index: 1,
		PlayNext: []player.Track{
			{ID: "x1", Title: "Temp One", Artist: "Guest"},
			{ID: "x2", Title: "Temp Two", Artist: "Guest"},
		},
		PlayNextPos:    0,
		PlayNextActive: true,
		Playing:        playing,
	}
}

func TestWindowTitle(t *testing.T) {
	// Idle and stopped show the plain app name, whatever the queue holds.
	assert.Equal(t, "gmusic", windowTitle(player.State{}), "idle")
	parked := player.State{Queue: []player.Track{{ID: "t1", Title: "One"}}}
	assert.Equal(t, "gmusic", windowTitle(parked), "stopped, parked queue")

	// Playing shows the marker and the "Title — Artist" line.
	playing := player.State{
		Queue: []player.Track{
			{ID: "t1", Title: "One", Artist: "Duo"},
			{ID: "t2", Title: "Two"},
		},
		Index: 1, Playing: true,
	}
	assert.Equal(t, "▶ Two", windowTitle(playing), "playing, no artist")
	playing.Index = 0
	assert.Equal(t, "▶ One — Duo", windowTitle(playing), "playing")

	// Buffering counts as playing; paused shows the pause marker.
	loading := playing
	loading.Playing = false
	loading.Loading = true
	assert.Equal(t, "▶ One — Duo", windowTitle(loading), "loading")
	paused := playing
	paused.Playing, paused.Paused = true, true
	assert.Equal(t, "⏸ One — Duo", windowTitle(paused), "paused")

	// While a temporary play-next track is current, it is the one named.
	assert.Equal(t, "▶ Temp One — Guest", windowTitle(tempRunState(true)), "temp current")
	// A stopped mid-run state has no current track: plain name.
	assert.Equal(t, "gmusic", windowTitle(tempRunState(false)), "stopped mid-run")

	// A current track without a title falls back to the plain name.
	blank := player.State{Queue: []player.Track{{ID: "t1"}}, Index: 0, Playing: true}
	assert.Equal(t, "gmusic", windowTitle(blank), "blank title")
}

func TestApplyTitleRecordsAndSkipsUnchanged(t *testing.T) {
	a := newTestApp(t, config.Config{})
	require.Nil(t, a.window, "test apps must not own a window")

	a.applyTitle(tempRunState(true))
	require.Equal(t, "▶ Temp One — Guest", a.windowTitle, "windowTitle after apply")

	// The same state again: the title is unchanged, and (with no window)
	// applying it stays a harmless no-op.
	a.applyTitle(tempRunState(true))
	assert.Equal(t, "▶ Temp One — Guest", a.windowTitle, "windowTitle after repeat")

	a.applyTitle(player.State{})
	assert.Equal(t, "gmusic", a.windowTitle, "windowTitle after idle")
}
