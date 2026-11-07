package ui

import (
	"chameth.com/gmusic/internal/player"
)

// windowTitleDefault is the idle title: just the app.
const windowTitleDefault = "gmusic"

const (
	titleMarkPlay  = "\u25B6 " // ▶
	titleMarkPause = "\u23F8 " // ⏸
)

// windowTitle renders the window title for a player snapshot: the play or
// pause marker and the current track while one is current (buffering
// counts as playing, like the MPRIS state mapping), the plain app name
// otherwise.
func windowTitle(ps player.State) string {
	t, _, ok := ps.Current()
	if !ok || t.Title == "" {
		return windowTitleDefault
	}
	var mark string
	switch {
	case toggleWouldPause(ps):
		mark = titleMarkPlay
	case ps.Paused && (ps.Playing || ps.Loading):
		mark = titleMarkPause
	default:
		// Stopped: the queue is parked, nothing is playing.
		return windowTitleDefault
	}
	return mark + trackLine(t.Title, t.Artist)
}

// recordTitle notes the title for a player snapshot, for syncWindow to apply.
// The caller wakes the window.
func (a *App) recordTitle(ps player.State) {
	title := windowTitle(ps)
	a.mu.Lock()
	a.windowTitle = title
	a.mu.Unlock()
}
