// The search overlay: Ctrl+K opens it over the online browser and focuses
// its text field; typing is debounced before reaching the server's track
// search; only the newest query stores results and a reconnect drops
// whatever an older client was still returning; Escape closes. Each result
// row offers two explicit actions: Play replaces the player's source queue
// with the single track (a direct programme change, like pressing Play on
// a table row), Queue appends it to the temporary play-next run, keeping
// the source queue intact.
//
// The overlay is frame-goroutine bookkeeping (searchOpen); the sequence,
// debounce timer and results live behind a.mu because debounce timer and
// request goroutines touch them.
package ui

import (
	"context"
	"strings"
	"time"

	"gioui.org/io/key"
	"gioui.org/layout"

	"chameth.com/gmusic/internal/navidrome"
)

// searchResultCount bounds one query's result set: more than a screenful
// of rows is useless in the overlay, and a smaller request is kinder to
// the server than the client's default.
const searchResultCount = 30

// openSearch shows the overlay and focuses its text field. Frame goroutine.
func (a *App) openSearch(gtx layout.Context) {
	if a.searchOpen {
		return
	}
	a.searchOpen = true
	// Focus resolves after this frame's ops are collected, so the editor —
	// laid out later in the same frame — receives the keyboard.
	gtx.Execute(key.FocusCmd{Tag: &a.w.searchEd})
	a.invalidate()
}

// closeSearch hides the overlay and drops the pending debounce timer and
// any in-flight request's claim on the results. Frame goroutine.
func (a *App) closeSearch() {
	if !a.searchOpen {
		return
	}
	a.searchOpen = false
	a.mu.Lock()
	a.searchSeq++
	if a.searchTimer != nil {
		a.searchTimer.Stop()
		a.searchTimer = nil
	}
	a.st.searchResults = nil
	a.st.searchErr = ""
	a.st.searchLoading = false
	a.mu.Unlock()
	a.invalidate()
}

// handleSearchKeys opens the overlay on Ctrl+K — browser only: the
// connection form (first run or settings) covers the app, and search over
// a dead session has no client to ask.
func (a *App) handleSearchKeys(gtx layout.Context) {
	for {
		ev, ok := gtx.Event(key.Filter{Name: "K", Required: key.ModCtrl})
		if !ok {
			return
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press && !a.showForm() {
			a.openSearch(gtx)
		}
	}
}

// scheduleSearch (re)arms the debounced dispatch of the editor's current
// text; each keystroke pushes the query further out so only settled input
// reaches the server. The query is captured now: the timer never reads the
// editor off the frame goroutine. Frame goroutine.
func (a *App) scheduleSearch() {
	query := strings.TrimSpace(a.w.searchEd.Text())
	a.mu.Lock()
	if a.searchTimer != nil {
		a.searchTimer.Stop()
	}
	a.searchTimer = time.AfterFunc(a.searchDebounce, func() { a.runSearch(query) })
	a.mu.Unlock()
}

// searchSubmit dispatches the editor's current text immediately (Enter),
// dropping the pending debounce.
func (a *App) searchSubmit() {
	query := strings.TrimSpace(a.w.searchEd.Text())
	a.mu.Lock()
	if a.searchTimer != nil {
		a.searchTimer.Stop()
		a.searchTimer = nil
	}
	a.mu.Unlock()
	a.runSearch(query)
}

// runSearch issues one SearchTracks request, sequenced like the other
// async operations: only the newest query stores results, and a reconnect
// (generation bump) drops whatever an older client was still returning.
// A whitespace-only query clears the results without a server round trip.
func (a *App) runSearch(query string) {
	if a.ctx.Err() != nil {
		return
	}
	a.mu.Lock()
	client, gen := a.st.client, a.st.gen
	if client == nil {
		a.mu.Unlock()
		return
	}
	a.searchSeq++
	seq := a.searchSeq
	if strings.TrimSpace(query) == "" {
		a.st.searchResults = nil
		a.st.searchErr = ""
		a.st.searchLoading = false
		a.mu.Unlock()
		a.invalidate()
		return
	}
	a.st.searchLoading = true
	a.st.searchErr = ""
	a.mu.Unlock()
	a.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, requestTimeout)
		defer cancel()
		res, err := client.SearchTracks(ctx, query, searchResultCount)

		a.mu.Lock()
		if seq != a.searchSeq || gen != a.st.gen {
			a.mu.Unlock()
			return // a newer query or a newer session owns the results
		}
		a.st.searchLoading = false
		if err != nil {
			a.st.searchErr = sanitizeErr(err)
			a.st.searchResults = nil
			a.mu.Unlock()
			a.invalidate()
			return
		}
		a.st.searchResults = res
		a.st.searchErr = ""
		a.mu.Unlock()
		a.invalidate()
	}()
}

// playSearchResult plays result i directly: the single track becomes the
// player's whole queue, replacing the source programme. The queue has no
// playlist origin, so the resume record — still keyed to its own playlist
// — is left untouched. The overlay closes: the play is the point.
func (a *App) playSearchResult(i int) {
	a.mu.Lock()
	if i < 0 || i >= len(a.st.searchResults) {
		a.mu.Unlock()
		return
	}
	res := a.st.searchResults[i]
	a.indexSessionTracksLocked([]navidrome.Track{res})
	a.mu.Unlock()
	a.playTracks([]navidrome.Track{res}, "", 0, 0)
	a.closeSearch()
}

// queueSearchResult appends result i to the temporary play-next run,
// keeping the source queue intact and the overlay open, so several results
// can be queued in a row.
func (a *App) queueSearchResult(i int) {
	a.mu.Lock()
	if i < 0 || i >= len(a.st.searchResults) {
		a.mu.Unlock()
		return
	}
	res := a.st.searchResults[i]
	a.mu.Unlock()
	a.queueTracksNext([]navidrome.Track{res}, a.snap.gen)
}

// searchResultSub renders a result's secondary line: artist, album and
// duration, omitting whatever the server did not report.
func searchResultSub(tr navidrome.Track) string {
	parts := make([]string, 0, 3)
	if tr.Artist != "" {
		parts = append(parts, tr.Artist)
	}
	if tr.Album != "" {
		parts = append(parts, tr.Album)
	}
	if tr.Duration > 0 {
		parts = append(parts, formatDuration(tr.Duration))
	}
	return strings.Join(parts, " — ")
}
