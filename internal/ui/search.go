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
// debounce timer, in-flight request cancellation and results live behind
// a.mu because debounce timer and request goroutines touch them. Every
// query is assigned its sequence + connection-generation token when it is
// scheduled (not when the debounce fires), so closing the overlay,
// reconnecting or typing on can invalidate a pending or in-flight query
// before it ever reaches the server.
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

// openSearch shows the overlay and focuses its text field. A reopen keeps
// the editor's previous query (closeSearch cleared the results), so the
// retained text is scheduled for a fresh search — the overlay must never
// sit there showing a full query with nothing beneath it. Frame goroutine.
func (a *App) openSearch(gtx layout.Context) {
	if a.searchOpen {
		return
	}
	a.searchOpen = true
	// Focus resolves after this frame's ops are collected, so the editor —
	// laid out later in the same frame — receives the keyboard.
	gtx.Execute(key.FocusCmd{Tag: &a.w.searchEd})
	a.scheduleSearch()
	a.invalidate()
}

// closeSearch hides the overlay, invalidates every pending or in-flight
// query's claim on the results (sequence bump), stops the debounce timer
// and cancels the in-flight request, and clears the shown state. Frame
// goroutine.
func (a *App) closeSearch() {
	if !a.searchOpen {
		return
	}
	a.searchOpen = false
	a.mu.Lock()
	a.searchSeq++
	a.stopSearchLocked()
	a.st.searchResults = nil
	a.st.searchErr = ""
	a.st.searchLoading = false
	a.mu.Unlock()
	a.invalidate()
}

// stopSearchLocked drops the pending debounce timer and cancels any
// in-flight search request. Call with a.mu held.
func (a *App) stopSearchLocked() {
	if a.searchTimer != nil {
		a.searchTimer.Stop()
		a.searchTimer = nil
	}
	if a.searchCancel != nil {
		a.searchCancel.cancel()
		a.searchCancel = nil
	}
}

// searchRequest is a comparable handle on one in-flight search request, so
// a finishing goroutine can retire exactly its own cancellation.
type searchRequest struct {
	cancel context.CancelFunc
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
// reaches the server. The query, its sequence and the connection
// generation are captured now — the timer never reads the editor, and a
// close or reconnect that lands before the debounce fires cancels the
// callback outright. Editing also invalidates the previous query's results
// immediately: they no longer match what is in the field. Frame goroutine.
func (a *App) scheduleSearch() {
	a.searchKick(strings.TrimSpace(a.w.searchEd.Text()), true)
}

// searchSubmit dispatches the editor's current text immediately (Enter),
// dropping the pending debounce.
func (a *App) searchSubmit() {
	a.searchKick(strings.TrimSpace(a.w.searchEd.Text()), false)
}

// runSearch assigns a fresh sequence/generation token to query and
// dispatches it without debouncing. Test seam and submit path.
func (a *App) runSearch(query string) {
	a.searchKick(query, false)
}

// searchKick invalidates every older query — superseded in-flight requests
// are cancelled outright — and either arms the debounced dispatch or
// dispatches now. The query's sequence + generation token is assigned
// here, before any timer: whatever happens between scheduling and
// dispatch (another keystroke, Escape, a reconnect) makes the token stale
// and the dispatch drops itself. A whitespace-only query clears the
// results without a server round trip.
func (a *App) searchKick(query string, debounce bool) {
	a.mu.Lock()
	// The older query loses its claim: cancel its in-flight request, stop
	// its pending timer, retire its results and mark the new one loading.
	a.stopSearchLocked()
	a.searchSeq++
	seq, gen := a.searchSeq, a.st.gen
	a.st.searchResults = nil
	a.st.searchErr = ""
	if strings.TrimSpace(query) == "" {
		a.st.searchLoading = false
		a.mu.Unlock()
		a.invalidate()
		return
	}
	a.st.searchLoading = true
	if debounce {
		a.searchTimer = time.AfterFunc(a.searchDebounce, func() {
			a.dispatchSearch(query, seq, gen)
		})
		a.mu.Unlock()
		a.invalidate()
		return
	}
	a.mu.Unlock()
	a.invalidate()
	a.dispatchSearch(query, seq, gen)
}

// dispatchSearch issues one SearchTracks request for query under the
// sequence/generation token captured when the query was scheduled. The
// token is re-checked before the request is issued — a close or a
// reconnect that landed while the debounce was pending cancels the
// callback before it reaches the server — and again when the response
// lands, so only the newest query of the live session stores results. A
// stale response never clears a newer request's loading flag.
func (a *App) dispatchSearch(query string, seq, gen int) {
	a.mu.Lock()
	client := a.st.client
	if client == nil {
		// No session to ask: nothing is loading.
		a.st.searchLoading = false
		a.mu.Unlock()
		return
	}
	if seq != a.searchSeq || gen != a.st.gen || a.ctx.Err() != nil {
		a.mu.Unlock()
		return // a newer query, a close or a newer session owns the results
	}
	ctx, cancel := context.WithTimeout(a.ctx, requestTimeout)
	self := &searchRequest{cancel: cancel}
	a.searchCancel = self
	a.st.searchLoading = true
	a.st.searchErr = ""
	a.mu.Unlock()
	a.invalidate()

	go func() {
		defer cancel()
		res, err := client.SearchTracks(ctx, query, searchResultCount)

		a.mu.Lock()
		if a.searchCancel == self {
			a.searchCancel = nil
		}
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
		a.log.Debug("track search finished", "query", query, "results", len(res))
		a.invalidate()
	}()
}

// playSearchResult plays the result at row i directly: the single track
// becomes the player's whole queue, replacing the source programme. The
// row is resolved against the frame's rendered snapshot — the buttons
// belong to what the user saw, not to whatever a newer query may since
// have stored into the live state. The queue has no playlist origin, so
// the resume record — still keyed to its own playlist — is left untouched.
// The overlay closes: the play is the point. Frame goroutine.
func (a *App) playSearchResult(i int) {
	if i < 0 || i >= len(a.snap.searchResults) {
		return
	}
	res := a.snap.searchResults[i]
	a.playTracks([]navidrome.Track{res}, "", 0, 0, a.snap.gen)
	a.closeSearch()
}

// queueSearchResult appends the result at row i to the temporary play-next
// run, keeping the source queue intact and the overlay open, so several
// results can be queued in a row. Like playSearchResult it acts on the
// frame's rendered snapshot, and the generation captured with it drops the
// append if the session has since been replaced. Frame goroutine.
func (a *App) queueSearchResult(i int) {
	if i < 0 || i >= len(a.snap.searchResults) {
		return
	}
	res := a.snap.searchResults[i]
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
