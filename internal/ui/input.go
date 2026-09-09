// Frame-goroutine input handling that extends the core event pump in
// ui.go: the Space play/pause shortcut, the track table's accelerated
// wheel scrolling, and the table rows' click routing (play everywhere,
// loved/rating edits on the heart and star controls).
package ui

import (
	"math"

	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/widget"

	"chameth.com/gmusic/internal/navidrome"
)

// wheelNotchUnits is gio's scroll-unit distance for one mouse wheel notch:
// the X11 backend emits ±10 per notch and the Wayland backend scales its
// discrete notches onto the same base. Scroll events carry whole multiples
// of it for notched wheels and fractions for smooth trackpads.
const wheelNotchUnits = 10

// tableScrollState is the track table's wheel-scroll interceptor tag. It
// carries no state: ScrollBy keeps the list position normalized.
type tableScrollState struct{}

// handleSpaceKey toggles transport play/pause on Space — the keyboard
// equivalent of the transport bar's pause button.
//
// The filter is global, so the guards are what keep the shortcut from
// firing while text is being entered, while the search overlay is up, or
// while the connection form covers the app: typed characters reach gio
// editors through the separate edit-event path (never through this key
// event), so consuming the raw Space keystroke loses no text — the guards
// only stop the transport action. Modifiers are not matched
// (Ctrl/Alt/Shift+Space are left alone).
func (a *App) handleSpaceKey(gtx layout.Context) {
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameSpace})
		if !ok {
			return
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		if a.showForm() || a.searchOpen || a.textEntryFocused(gtx) || !a.spaceMayToggle() {
			continue
		}
		a.transportPause()
	}
}

// spaceMayToggle reports whether there is something loaded to toggle.
func (a *App) spaceMayToggle() bool {
	return a.snap.playerReady && hasProgramme(a.snap.ps)
}

// textEntryFocused reports whether one of the app's editors — the
// connection form's or the search overlay's — holds the keyboard focus.
func (a *App) textEntryFocused(gtx layout.Context) bool {
	return gtx.Focused(&a.w.urlEd) || gtx.Focused(&a.w.userEd) ||
		gtx.Focused(&a.w.passEd) || gtx.Focused(&a.w.searchEd)
}

// handleTableWheel scrolls the track table roughly one row per wheel
// notch. Gio's built-in list scrolling advances a fixed 10 dp per notch —
// around two and a half notches per table row. The table therefore lays a
// scroll-only input handler in front of the list (later areas win gio's
// hit-testing) whose filter claims the whole scroll range: wheel events are
// consumed here before the list's own gesture ever sees them, and the
// scaled delta below is the only one applied. Scrollbar dragging and
// content drag-scrolling go through press/drag handlers and are unaffected.
func (a *App) handleTableWheel(gtx layout.Context) {
	n := len(a.snap.tracks)
	if n == 0 {
		return
	}
	for {
		ev, ok := gtx.Event(pointer.Filter{
			Target: &a.w.tableWheel,
			Kinds:  pointer.Scroll,
			// Unbounded range: every wheel unit is claimed here, leaving
			// none for the list's built-in fixed-step handling.
			ScrollX: pointer.ScrollRange{Min: -math.MaxInt, Max: math.MaxInt},
			ScrollY: pointer.ScrollRange{Min: -math.MaxInt, Max: math.MaxInt},
		})
		if !ok {
			return
		}
		e, ok := ev.(pointer.Event)
		if !ok || e.Scroll.Y == 0 {
			continue
		}
		// Pass-through affects hit testing for presses, while this bounded
		// scroll filter still claims wheel events ahead of the list's own
		// gesture. ScrollBy therefore remains the sole scroll operation.
		a.w.trackList.ScrollBy(e.Scroll.Y / wheelNotchUnits)
	}
}

// handleTableRowEvents drains the track table's row interactions: a click
// on a row's loved heart or rating stars edits that row's track through
// the same optimistic, sequenced edits as the transport bar, a click on
// the queue control appends the track to the temporary play-next run, and
// a click anywhere else on the row plays from it.
//
// The controls are nested inside the row's clickable area, and gio
// delivers pointer events to nested areas' parents as well, so a heart,
// star or queue click also completes the row's own click. Rows whose
// controls fired this frame therefore have their play click drained and
// dropped: loving or queueing a track must never start playing it.
func (a *App) handleTableRowEvents(gtx layout.Context) {
	a.ensureRowEditWidgets()
	consumed := make(map[int]bool)
	for i := range a.w.rowLoveBtns {
		for a.w.rowLoveBtns[i].Clicked(gtx) {
			consumed[i] = true
			if i >= len(a.snap.tracks) {
				continue
			}
			a.editTableRow(a.snap.tracks[i], a.snap.gen, editStarred, starredToggleValue(a.snap.tracks[i].IsStarred()))
		}
	}
	for i := range a.w.rowStarsBtns {
		for k := range a.w.rowStarsBtns[i] {
			if !a.w.rowStarsBtns[i][k].Clicked(gtx) {
				continue
			}
			consumed[i] = true
			if i >= len(a.snap.tracks) {
				continue
			}
			a.editTableRow(a.snap.tracks[i], a.snap.gen, editRating, ratingToggleValue(k+1, a.snap.tracks[i].Rating))
		}
	}
	for i := range a.w.rowQueueBtns {
		for a.w.rowQueueBtns[i].Clicked(gtx) {
			consumed[i] = true
			if i >= len(a.snap.tracks) {
				continue
			}
			a.queueTracksNext([]navidrome.Track{a.snap.tracks[i]}, a.snap.gen)
		}
	}
	for i := range a.w.trackRows {
		for a.w.trackRows[i].Clicked(gtx) {
			if consumed[i] {
				continue // a control's bubbled click: not a play request
			}
			a.playFrom(i)
		}
	}
}

// ensureRowEditWidgets keeps the per-row edit clickables in sync with the
// track list, mirroring ensureRowWidgets for the row clickables.
func (a *App) ensureRowEditWidgets() {
	if n := len(a.snap.tracks); len(a.w.rowLoveBtns) != n {
		a.w.rowLoveBtns = make([]widget.Clickable, n)
		a.w.rowStarsBtns = make([][5]widget.Clickable, n)
	}
	if n := len(a.snap.tracks); len(a.w.rowQueueBtns) != n {
		a.w.rowQueueBtns = make([]widget.Clickable, n)
	}
}

// starredToggleValue maps the current loved state to the value that
// flips it.
func starredToggleValue(starred bool) int {
	if starred {
		return 0
	}
	return 1
}

// ratingToggleValue maps a clicked star to the rating it sets; clicking
// the star matching the current rating clears the rating.
func ratingToggleValue(star, current int) int {
	if star == current {
		return 0
	}
	return star
}
