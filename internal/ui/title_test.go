package ui

import (
	"testing"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/player"
)

// tempRunState builds a snapshot-shaped state: a two-track source queue
// parked at index 1 with a two-track play-next run whose first track is
// current.
func tempRunState(playing, paused bool) player.State {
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
		Paused:         paused,
	}
}

func TestWindowTitle(t *testing.T) {
	// Idle and stopped show the plain app name, whatever the queue holds.
	if got := windowTitle(player.State{}); got != "gmusic" {
		t.Errorf("windowTitle(idle) = %q, want %q", got, "gmusic")
	}
	parked := player.State{Queue: []player.Track{{ID: "t1", Title: "One"}}}
	if got := windowTitle(parked); got != "gmusic" {
		t.Errorf("windowTitle(stopped, parked queue) = %q, want %q", got, "gmusic")
	}

	// Playing shows the marker and the "Title — Artist" line.
	playing := player.State{
		Queue: []player.Track{
			{ID: "t1", Title: "One", Artist: "Duo"},
			{ID: "t2", Title: "Two"},
		},
		Index: 1, Playing: true,
	}
	if got := windowTitle(playing); got != "▶ Two" {
		t.Errorf("windowTitle(playing, no artist) = %q, want %q", got, "▶ Two")
	}
	playing.Index = 0
	if got := windowTitle(playing); got != "▶ One — Duo" {
		t.Errorf("windowTitle(playing) = %q, want %q", got, "▶ One — Duo")
	}

	// Buffering counts as playing; paused shows the pause marker.
	loading := playing
	loading.Playing = false
	loading.Loading = true
	if got := windowTitle(loading); got != "▶ One — Duo" {
		t.Errorf("windowTitle(loading) = %q, want %q", got, "▶ One — Duo")
	}
	paused := playing
	paused.Playing, paused.Paused = true, true
	if got := windowTitle(paused); got != "⏸ One — Duo" {
		t.Errorf("windowTitle(paused) = %q, want %q", got, "⏸ One — Duo")
	}

	// While a temporary play-next track is current, it is the one named.
	if got := windowTitle(tempRunState(true, false)); got != "▶ Temp One — Guest" {
		t.Errorf("windowTitle(temp current) = %q, want %q", got, "▶ Temp One — Guest")
	}
	// A stopped mid-run state has no current track: plain name.
	if got := windowTitle(tempRunState(false, false)); got != "gmusic" {
		t.Errorf("windowTitle(stopped mid-run) = %q, want %q", got, "gmusic")
	}

	// A current track without a title falls back to the plain name.
	blank := player.State{Queue: []player.Track{{ID: "t1"}}, Index: 0, Playing: true}
	if got := windowTitle(blank); got != "gmusic" {
		t.Errorf("windowTitle(blank title) = %q, want %q", got, "gmusic")
	}
}

func TestApplyTitleRecordsAndSkipsUnchanged(t *testing.T) {
	a := newTestApp(t, config.Config{})
	if a.window != nil {
		t.Fatal("test apps must not own a window")
	}

	a.applyTitle(tempRunState(true, false))
	if got := a.windowTitle; got != "▶ Temp One — Guest" {
		t.Fatalf("windowTitle after apply = %q, want the temp track title", got)
	}

	// The same state again: the title is unchanged, and (with no window)
	// applying it stays a harmless no-op.
	a.applyTitle(tempRunState(true, false))
	if got := a.windowTitle; got != "▶ Temp One — Guest" {
		t.Errorf("windowTitle after repeat = %q, want unchanged", got)
	}

	a.applyTitle(player.State{})
	if got := a.windowTitle; got != "gmusic" {
		t.Errorf("windowTitle after idle = %q, want %q", got, "gmusic")
	}
}
