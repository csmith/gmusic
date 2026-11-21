package ui

import (
	xgio "chameth.com/x/ui/gio"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/widget"

	"chameth.com/gmusic/internal/navidrome"
)

// handleSpaceKey toggles play/pause on Space in the browser, even over a
// focused button (Enter activates those). The key is left alone while the form
// or an overlay is up, so Space activates their focused buttons; typed
// characters reach editors through the separate edit-event path.
func (a *App) handleSpaceKey(gtx layout.Context) {
	if a.showForm() || a.overlayOpen() {
		return
	}
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameSpace})
		if !ok {
			return
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		if a.textEntryFocused(gtx) || !a.spaceMayToggle() {
			continue
		}
		a.transportPlayPause()
	}
}

// spaceMayToggle reports whether there is a programme to play or pause.
func (a *App) spaceMayToggle() bool {
	return a.snap.playerReady && hasProgramme(a.snap.ps)
}

// textEntryFocused reports whether one of the app's editors — the
// connection form's or the search overlay's — holds the keyboard focus.
func (a *App) textEntryFocused(gtx layout.Context) bool {
	return gtx.Focused(&a.w.urlEd) || gtx.Focused(&a.w.userEd) ||
		gtx.Focused(&a.w.passEd) || gtx.Focused(&a.w.searchEd)
}

// wheelRowsPerNotch is how many rows one wheel notch scrolls a list by.
// Gio's own wheel scrolling moves a list a fixed 10 dp per notch, a fraction
// of a row.
const wheelRowsPerNotch = 1

// layoutWheelList lays out w, which lays out list, scrolling list by whole
// rows per wheel notch.
func layoutWheelList(gtx layout.Context, wheel *xgio.WheelList, list *widget.List, w layout.Widget) layout.Dimensions {
	return wheel.Layout(gtx, list, wheelRowsPerNotch, w)
}

// handleTableRowEvents drains the track table's row interactions: a click
// on a row's loved heart or rating stars edits that row's track through
// the same optimistic, sequenced edits as the transport bar, a click on
// the queue control appends the track to the temporary play-next run, and
// a click anywhere else on the row plays from it (in the mix, plays it).
//
// The controls are nested inside the row's clickable area, and gio
// delivers pointer events to nested areas' parents as well, so a heart,
// star or queue click also completes the row's own click. Rows whose
// controls fired this frame therefore have their play click drained and
// dropped: loving or queueing a track must never start playing it.
func (a *App) handleTableRowEvents(gtx layout.Context) {
	a.ensureRowEditWidgets()
	// A mix's rows can shift under the pointer, so clicks act on the rows they
	// landed on rather than on this frame's newer ones.
	s := &a.shown
	consumed := make(map[int]bool)
	for i := range a.w.rowLoveBtns {
		for a.w.rowLoveBtns[i].Clicked(gtx) {
			consumed[i] = true
			if i >= len(s.tracks) {
				continue
			}
			a.editTableRow(s.tracks[i], s.gen, editStarred, starredToggleValue(s.tracks[i].IsStarred()))
		}
	}
	for i := range a.w.rowStarsBtns {
		for k := range a.w.rowStarsBtns[i] {
			if !a.w.rowStarsBtns[i][k].Clicked(gtx) {
				continue
			}
			consumed[i] = true
			if i >= len(s.tracks) {
				continue
			}
			a.editTableRow(s.tracks[i], s.gen, editRating, ratingToggleValue(k+1, s.tracks[i].Rating))
		}
	}
	for i := range a.w.rowQueueBtns {
		for a.w.rowQueueBtns[i].Clicked(gtx) {
			consumed[i] = true
			if i >= len(s.tracks) {
				continue
			}
			a.queueTracksNext([]navidrome.Track{s.tracks[i]}, s.gen)
		}
	}
	for i := range a.w.trackRows {
		for a.w.trackRows[i].Clicked(gtx) {
			if consumed[i] {
				continue // a control's bubbled click: not a play request
			}
			a.playRow(s, i)
		}
	}
}

func (a *App) playRow(s *snapshot, i int) {
	if s.mixSelected {
		a.playMixRow(s, i)
		return
	}
	a.playFrom(i)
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
