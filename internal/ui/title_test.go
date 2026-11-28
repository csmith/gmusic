package ui

import (
	"errors"
	"testing"

	"gioui.org/app"
	"gioui.org/op"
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
	parked := player.State{
		Queue: []player.Track{
			{ID: "t1", Title: "One"},
		},
	}
	assert.Equal(t, "gmusic", windowTitle(parked), "stopped, parked queue")

	// Playing shows the marker and the "Title — Artist" line.
	playing := player.State{
		Queue: []player.Track{
			{ID: "t1", Title: "One", Artist: "Duo"},
			{ID: "t2", Title: "Two"},
		},
		Index:   1,
		Playing: true,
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
	loading.Paused = true
	assert.Equal(t, "⏸ One — Duo", windowTitle(loading), "paused while loading")

	// While a temporary play-next track is current, it is the one named.
	assert.Equal(t, "▶ Temp One — Guest", windowTitle(tempRunState(true)), "temp current")
	// A stopped mid-run state has no current track: plain name.
	assert.Equal(t, "gmusic", windowTitle(tempRunState(false)), "stopped mid-run")

	// A current track without a title falls back to the plain name.
	blank := player.State{
		Queue: []player.Track{
			{ID: "t1"},
		},
		Index:   0,
		Playing: true,
	}
	assert.Equal(t, "gmusic", windowTitle(blank), "blank title")
}

// wakeEvent stands in for the unspecified event Gio delivers when Invalidate
// finds the window inactive.
type wakeEvent struct{}

func (wakeEvent) ImplementsEvent() {}

// windowCalls replaces a's calls into Gio with recorders.
func windowCalls(a *App) (titles *[]string, raises *int) {
	titles, raises = new([]string), new(int)
	a.setWindowTitle = func(title string) { *titles = append(*titles, title) }
	a.raiseWindow = func() { *raises++ }
	return titles, raises
}

func wake(t *testing.T, a *App) {
	t.Helper()
	done, err := a.handleWindowEvent(wakeEvent{}, new(op.Ops))
	require.NoError(t, err)
	require.False(t, done)
}

func TestTitleChangeLandsOnWindowLoopWithoutAFrame(t *testing.T) {
	a := newTestApp(t, config.Config{})
	titles, _ := windowCalls(a)

	a.recordTitle(tempRunState(true))
	assert.Empty(t, *titles, "only the window loop may touch the window")

	wake(t, a)
	assert.Equal(t, []string{"▶ Temp One — Guest"}, *titles)

	// Unchanged: nothing more reaches the window.
	a.recordTitle(tempRunState(true))
	wake(t, a)
	assert.Len(t, *titles, 1)

	a.recordTitle(player.State{})
	wake(t, a)
	assert.Equal(t, []string{"▶ Temp One — Guest", "gmusic"}, *titles)
}

func TestIdleStartupLeavesInitialTitleAlone(t *testing.T) {
	a := newTestApp(t, config.Config{})
	titles, _ := windowCalls(a)

	a.recordTitle(player.State{})
	wake(t, a)
	assert.Empty(t, *titles, "Run already gave the window this title")
}

func TestLatestTitleWinsBetweenEvents(t *testing.T) {
	a := newTestApp(t, config.Config{})
	titles, _ := windowCalls(a)

	a.recordTitle(tempRunState(true))
	a.recordTitle(player.State{
		Queue: []player.Track{
			{ID: "t1", Title: "One"},
		},
		Playing: true,
	})
	wake(t, a)
	assert.Equal(t, []string{"▶ One"}, *titles)
}

func TestDestroyEndsLoopWithoutTouchingWindow(t *testing.T) {
	a := newTestApp(t, config.Config{})
	titles, raises := windowCalls(a)
	a.recordTitle(tempRunState(true))
	a.Raise()

	wantErr := errors.New("gpu lost")
	done, err := a.handleWindowEvent(app.DestroyEvent{Err: wantErr}, new(op.Ops))
	assert.True(t, done)
	require.ErrorIs(t, err, wantErr)
	assert.Empty(t, *titles)
	assert.Zero(t, *raises)
}
