package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gioui.org/io/key"
	"gioui.org/op"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// newSearchApp fakes a live session with a client aimed at the fake server
// and a tiny debounce, without loading any library (search stands alone).
func newSearchApp(t *testing.T) (*App, *fakeServer) {
	t.Helper()
	s := startFakeServer(t)
	a := newTestApp(t, config.Config{})
	cl, err := navidrome.New(s.URL(), "alice", "")
	require.NoError(t, err)
	a.mu.Lock()
	a.st.client = cl
	a.st.gen = 1
	a.st.conn = connOnline // the overlay opens over the browser only
	a.searchDebounce = 5 * time.Millisecond
	a.mu.Unlock()
	return a, s
}

func searchResultsStored(a *App) []navidrome.Track {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st.searchResults
}

// handlerTransport answers requests in memory, as synctest needs: a goroutine
// waiting on a real socket never counts as blocked.
type handlerTransport http.HandlerFunc

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec.Result(), nil
}

func TestSearchDebounceSendsOneQuery(t *testing.T) {
	synctest.Test(
		t,
		func(t *testing.T) {
			s := &fakeServer{}
			cl, err := navidrome.New("https://music.example.com", "alice", "")
			require.NoError(t, err)
			cl.SetTransport(handlerTransport(s.handle))
			a := newTestApp(t, config.Config{})
			a.mu.Lock()
			a.st.client = cl
			a.mu.Unlock()

			// Each keystroke lands just before the previous one's debounce is up.
			for _, text := range []string{"ne", "neon", "neon lights"} {
				time.Sleep(a.searchDebounce - time.Nanosecond)
				synctest.Wait()
				require.Zero(t, s.searchRequests.Load(), "searched before typing settled")
				a.w.searchEd.SetText(text)
				a.scheduleSearch()
			}
			time.Sleep(a.searchDebounce - time.Nanosecond)
			synctest.Wait()
			require.Zero(t, s.searchRequests.Load(), "searched before the debounce was up")

			time.Sleep(time.Nanosecond)
			synctest.Wait()
			assert.Equal(t, []string{"neon lights"}, s.searchLogCopy(), "search log must hold only the settled query")
			a.mu.Lock()
			loading, searchErr := a.st.searchLoading, a.st.searchErr
			a.mu.Unlock()
			assert.False(t, loading, "search still marked loading after results landed")
			assert.Empty(t, searchErr)

			time.Sleep(time.Minute)
			synctest.Wait()
			assert.EqualValues(t, 1, s.searchRequests.Load(), "search requests (typing must coalesce)")
		},
	)
}

func TestSearchSubmitSkipsDebounce(t *testing.T) {
	a, s := newSearchApp(t)
	a.w.searchEd.SetText("immediate")
	a.searchSubmit()
	waitFor(
		t,
		"immediate search request",
		func() bool {
			return s.searchRequests.Load() == 1
		},
	)
	assert.Equal(t, []string{"immediate"}, s.searchLogCopy(), "search log")
}

func TestSearchEnterSubmitsThroughRouter(t *testing.T) {
	a, s := newSearchApp(t)
	et := newEventTest(t, a)
	et.frame()

	// Ctrl+K opens the overlay and focuses its field.
	et.r.Queue(
		key.Event{Name: "K", Modifiers: key.ModCtrl, State: key.Press},
		key.Event{Name: "K", Modifiers: key.ModCtrl, State: key.Release},
	)
	et.frame()
	require.True(t, a.searchOpen, "Ctrl+K did not open the search overlay")

	a.w.searchEd.SetText("immediate")
	et.r.Queue(key.Event{Name: key.NameReturn, State: key.Press}, key.Event{Name: key.NameReturn, State: key.Release})
	et.frame()

	// Enter must reach searchSubmit through the editor's submit filter —
	// never possible unless the editor is single-line with Submit enabled —
	// and dispatch without waiting out the debounce.
	waitFor(
		t,
		"enter-dispatched search request",
		func() bool {
			return s.searchRequests.Load() == 1
		},
	)
	assert.Equal(t, []string{"immediate"}, s.searchLogCopy(), "search log")
	assert.NotContains(t, a.w.searchEd.Text(), "\n", "editor text must have no inserted newline")
}

func TestSearchWordDeletionResearches(t *testing.T) {
	a, s := newSearchApp(t)
	et := newEventTest(t, a)
	et.frame()
	et.r.Queue(
		key.Event{Name: "K", Modifiers: key.ModCtrl, State: key.Press},
		key.Event{Name: "K", Modifiers: key.ModCtrl, State: key.Release},
	)
	et.frame()
	require.True(t, a.searchOpen, "Ctrl+K did not open the search overlay")

	a.w.searchEd.SetText("neon lights")
	a.w.searchEd.SetCaret(len("neon lights"), len("neon lights"))
	a.mu.Lock()
	seqBefore := a.searchSeq
	a.mu.Unlock()
	et.r.Queue(
		key.Event{Name: key.NameDeleteBackward, Modifiers: key.ModCtrl, State: key.Press},
		key.Event{Name: key.NameDeleteBackward, Modifiers: key.ModCtrl, State: key.Release},
	)
	et.frame()

	assert.Equal(t, "neon ", a.w.searchEd.Text())
	a.mu.Lock()
	assert.Equal(t, seqBefore+1, a.searchSeq, "one word deletion must schedule one search")
	a.mu.Unlock()
	waitFor(
		t,
		"search after word deletion",
		func() bool {
			return s.searchRequests.Load() == 1
		},
	)
	assert.Equal(t, []string{"neon"}, s.searchLogCopy(), "search log")
}

func TestSearchStaleResultsDropped(t *testing.T) {
	a, s := newSearchApp(t)
	gate := s.queueSearchResponse()

	a.runSearch("first") // parks on the gate
	waitFor(
		t,
		"first query reached the server",
		func() bool {
			return s.searchRequests.Load() == 1
		},
	)

	// A newer query lands while the first is still in flight; the server
	// has no gate slot left, so it answers live with an empty result set.
	a.runSearch("second")
	waitFor(
		t,
		"second query answered and stored",
		func() bool {
			return s.searchRequests.Load() == 2 && searchResultsStored(a) != nil
		},
	)

	// Releasing the stale answer now must not overwrite the newer state.
	gate <- []navidrome.Track{
		{ID: "old", Title: "Stale"},
	}
	time.Sleep(40 * time.Millisecond)
	res := searchResultsStored(a)
	for _, tr := range res {
		assert.NotEqual(t, "old", tr.ID, "stale query's results overwrote the newer state")
	}
	a.mu.Lock()
	loading := a.st.searchLoading
	a.mu.Unlock()
	assert.False(t, loading, "search stuck in loading after the stale answer landed")
}

func TestSearchReconnectDropsResults(t *testing.T) {
	a, s := newSearchApp(t)
	gate := s.queueSearchResponse()

	a.runSearch("query")
	waitFor(
		t,
		"query reached the server",
		func() bool {
			return s.searchRequests.Load() == 1
		},
	)

	// The session is replaced while the request is in flight — exactly what
	// a successful connect commits: a generation bump plus the session
	// reset (which itself clears the search state).
	a.mu.Lock()
	a.st.gen++
	a.resetSessionLocked()
	a.mu.Unlock()
	gate <- []navidrome.Track{
		{ID: "s9", Title: "Old session"},
	}

	waitFor(
		t,
		"loading cleared after reconnect",
		func() bool {
			return stateOf(a, func(st *state) bool { return !st.searchLoading })
		},
	)
	// The stale answer itself is dropped; resetSessionLocked would have
	// cleared any results, so none may appear either way.
	assert.Empty(t, searchResultsStored(a), "old session's answer must be dropped")
}

func TestSearchEmptyQueryClearsResultsWithoutRequest(t *testing.T) {
	a, s := newSearchApp(t)
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "s1"},
	}
	a.mu.Unlock()

	a.runSearch("   ")
	assert.Nil(t, searchResultsStored(a), "results must be cleared by a whitespace-only query")
	time.Sleep(20 * time.Millisecond)
	assert.Zero(t, s.searchRequests.Load(), "search requests (empty query never sent)")
}

func TestSearchEditInvalidatesOldResultsImmediately(t *testing.T) {
	a, s := newSearchApp(t)
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "old"},
	}
	a.st.searchErr = "boom"
	a.mu.Unlock()

	// The edit itself — not the debounce — retires the old results and
	// arms the loading state for the new query.
	a.w.searchEd.SetText("neon")
	a.scheduleSearch()

	assert.Nil(t, searchResultsStored(a), "editing the query left the previous results on display")
	a.mu.Lock()
	err, loading := a.st.searchErr, a.st.searchLoading
	a.mu.Unlock()
	assert.Empty(t, err, "editing the query left the previous error behind")
	assert.True(t, loading, "pending query not marked loading while debouncing")

	// The settled query then goes out, exactly once.
	waitFor(
		t,
		"debounced query issued",
		func() bool {
			return s.searchRequests.Load() == 1
		},
	)
	time.Sleep(30 * time.Millisecond)
	assert.EqualValues(t, 1, s.searchRequests.Load(), "search requests")
	assert.Equal(t, []string{"neon"}, s.searchLogCopy(), "search log")
}

func TestSearchStaleResultKeepsNewerLoading(t *testing.T) {
	a, s := newSearchApp(t)
	gate1 := s.queueSearchResponse()
	a.runSearch("first") // parks on the gate
	waitFor(
		t,
		"first query parked",
		func() bool {
			return s.searchRequests.Load() == 1
		},
	)
	gate2 := s.queueSearchResponse() // arms the gate for the newer query

	// A newer query is scheduled; assigning its token cancels the stale
	// request, whose callback must drop without touching the newer one's
	// loading flag.
	a.w.searchEd.SetText("second")
	a.scheduleSearch()
	time.Sleep(20 * time.Millisecond)
	a.mu.Lock()
	loading, res := a.st.searchLoading, a.st.searchResults
	a.mu.Unlock()
	require.True(t, loading, "newer query lost its loading flag before dispatching")
	assert.Nil(t, res, "stale query's results survived the edit")

	// The stale handler's release must not resurrect anything either.
	gate1 <- []navidrome.Track{
		{ID: "old"},
	}
	time.Sleep(20 * time.Millisecond)
	a.mu.Lock()
	loading, res = a.st.searchLoading, a.st.searchResults
	a.mu.Unlock()
	assert.True(t, loading, "stale response cleared the newer request's loading flag")
	assert.Empty(t, res, "stale response's results were stored")

	// The debounced query dispatches, parks, and its own release lands.
	waitFor(
		t,
		"second query parked",
		func() bool {
			return s.searchRequests.Load() == 2
		},
	)
	gate2 <- []navidrome.Track{
		{ID: "new"},
	}
	waitFor(
		t,
		"second query answered",
		func() bool {
			return stateOf(a, func(st *state) bool { return !st.searchLoading })
		},
	)
	res = searchResultsStored(a)
	if assert.Len(t, res, 1, "results must be the newer query's") {
		assert.Equal(t, "new", res[0].ID, "results must be the newer query's")
	}
}

func TestSearchCloseCancelsPendingTimerAndInFlight(t *testing.T) {
	a, s := newSearchApp(t)
	a.searchOpen = true
	gate := s.queueSearchResponse()
	a.runSearch("query")
	waitFor(
		t,
		"query parked",
		func() bool {
			return s.searchRequests.Load() == 1
		},
	)

	// Close with both an in-flight request and a fresh debounce armed:
	// neither the pending callback nor the stale response may reach the
	// server or the state afterwards.
	a.w.searchEd.SetText("typed")
	a.scheduleSearch()
	a.closeSearch()

	time.Sleep(60 * time.Millisecond) // well past the debounce
	assert.EqualValues(t, 1, s.searchRequests.Load(), "search requests (close cancelled both)")
	gate <- []navidrome.Track{
		{ID: "late"},
	}
	time.Sleep(20 * time.Millisecond)
	assert.Nil(t, searchResultsStored(a), "results must be gone after close")
	assert.False(t, stateOf(a, func(st *state) bool { return st.searchLoading }), "search stuck loading after close")
}

func TestSearchReconnectCancelsPendingCallback(t *testing.T) {
	a, s := newSearchApp(t)

	// A generation bump that lands while the debounce is pending must stop
	// the timer's callback from reaching the server, even though the timer
	// itself still fires.
	a.w.searchEd.SetText("old session")
	a.scheduleSearch()
	a.mu.Lock()
	a.st.gen++
	a.mu.Unlock()
	time.Sleep(60 * time.Millisecond)
	assert.Zero(t, s.searchRequests.Load(), "search requests (stale generation callback dropped)")

	// The full reconnect path (resetSessionLocked) also stops the timer
	// and clears the shown state.
	a.w.searchEd.SetText("reset")
	a.scheduleSearch()
	a.mu.Lock()
	a.st.gen++
	resetLoading := a.st.searchLoading
	a.resetSessionLocked()
	resetResults := a.st.searchResults
	a.mu.Unlock()
	assert.True(t, resetLoading, "pending query was not loading when the session reset landed")
	assert.Nil(t, resetResults, "session reset left results behind")
	time.Sleep(60 * time.Millisecond)
	assert.Zero(t, s.searchRequests.Load(), "search requests (session reset stopped the timer)")
	assert.False(
		t,
		stateOf(a, func(st *state) bool { return st.searchLoading }),
		"search stuck loading after session reset",
	)
}

func TestSearchReopenSearchesRetainedQuery(t *testing.T) {
	a, s := newSearchApp(t)

	// The editor keeps its text when the overlay closes; reopening must
	// search the retained query rather than showing text with no results.
	a.w.searchEd.SetText("neon")
	a.openSearch(headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp))

	waitFor(
		t,
		"retained query searched on reopen",
		func() bool {
			return s.searchRequests.Load() == 1
		},
	)
	assert.Equal(t, []string{"neon"}, s.searchLogCopy(), "search log")
	waitFor(
		t,
		"reopen results stored",
		func() bool {
			return !stateOf(a, func(st *state) bool { return st.searchLoading })
		},
	)
}

func TestSearchPlayRejectsPreviousSessionSnapshot(t *testing.T) {
	a, _ := newSearchApp(t)
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "old-session", Title: "Old"},
	}
	a.mu.Unlock()
	a.snapshotState()
	a.mu.Lock()
	a.st.gen++
	seq := a.playSeq
	a.mu.Unlock()
	var calls atomic.Int32
	a.playQueue = func(_ *player.Player, _ []player.Track, _ int) error {
		calls.Add(1)
		return nil
	}
	a.playSearchResult(0)
	a.mu.Lock()
	_, indexed := a.metaByID["old-session"]
	changed := a.playSeq != seq
	a.mu.Unlock()
	require.False(t, indexed, "stale search action indexed metadata")
	require.False(t, changed, "stale search action changed the play sequence")
	require.Zero(t, calls.Load(), "stale search action ran a handover")
}

func TestSearchActionsUseDisplayedSnapshot(t *testing.T) {
	a, _ := newSearchApp(t)

	// The frame rendered row 0 as "shown"; a newer query has since stored
	// different results into the live state. The action must act on what
	// was displayed, not on the async-mutated index.
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "shown", Title: "Shown"},
	}
	a.mu.Unlock()
	a.snapshotState()
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "newer", Title: "Newer"},
	}
	a.mu.Unlock()

	type hand struct {
		queue []player.Track
		index int
	}
	handovers := make(chan hand, 1)
	a.playQueue = func(_ *player.Player, queue []player.Track, index int) error {
		handovers <- hand{queue: queue, index: index}
		return nil
	}
	a.playSearchResult(0)
	var h hand
	waitFor(
		t,
		"snapshot play reached the player",
		func() bool {
			select {
			case h = <-handovers:
				return true
			default:
				return false
			}
		},
	)
	require.Len(t, h.queue, 1, "played queue must be the displayed result")
	require.Equal(t, "shown", h.queue[0].ID, "played queue must be the displayed result")
	a.mu.Lock()
	_, shownIndexed := a.metaByID["shown"]
	a.mu.Unlock()
	assert.True(t, shownIndexed, "displayed result's metadata was not indexed")

	// The queue action follows the same snapshot discipline.
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "shown2"},
	}
	a.mu.Unlock()
	a.snapshotState()
	pnHands := make(chan []player.Track, 1)
	a.playNextHandover = func(_ *player.Player, tracks []player.Track) error {
		pnHands <- tracks
		return nil
	}
	a.queueSearchResult(0)
	var queued []player.Track
	waitFor(
		t,
		"snapshot queue reached the pump",
		func() bool {
			select {
			case queued = <-pnHands:
				return true
			default:
				return false
			}
		},
	)
	require.Len(t, queued, 1, "queued handover must be the displayed result")
	require.Equal(t, "shown2", queued[0].ID, "queued handover must be the displayed result")

	// A snapshot from before a reconnect carries a stale generation: the
	// append is dropped rather than resolved against the new session.
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "stale"},
	}
	a.mu.Unlock()
	a.snapshotState()
	a.mu.Lock()
	a.st.gen++
	a.mu.Unlock()
	var calls atomic.Int32
	a.playNextHandover = func(_ *player.Player, _ []player.Track) error {
		calls.Add(1)
		return nil
	}
	a.queueSearchResult(0)
	time.Sleep(30 * time.Millisecond)
	assert.Zero(t, calls.Load(), "stale snapshot's append crossed the reconnect")
}

func TestSearchPlayReplacesQueueWithoutPlaylistIdentity(t *testing.T) {
	a, _ := newSearchApp(t)
	a.searchOpen = true // the play happens from the open overlay
	// The session owns a playlist queue, and a startup restore is pending.
	a.mu.Lock()
	a.st.playGen = a.st.gen
	a.st.playPlaylist = "pl1"
	a.resumePending = &config.Resume{PlaylistID: "pl1", TrackID: "t1"}
	a.mu.Unlock()

	type hand struct {
		queue []player.Track
		index int
	}
	handovers := make(chan hand, 1)
	a.playQueue = func(_ *player.Player, queue []player.Track, index int) error {
		handovers <- hand{queue: queue, index: index}
		return nil
	}

	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "s1", Title: "Hit", Artist: "Stars", Album: "Alb", Duration: 200, CoverArt: "cv-9"},
		{ID: "s2", Title: "Other"},
	}
	a.mu.Unlock()
	a.snapshotState() // the buttons act on the frame's rendered snapshot

	a.playSearchResult(0)

	var h hand
	waitFor(
		t,
		"search play handed a queue to the player",
		func() bool {
			select {
			case h = <-handovers:
				return true
			default:
				return false
			}
		},
	)
	require.Len(t, h.queue, 1, "played queue must be the single result track")
	require.Equal(t, "s1", h.queue[0].ID, "played queue must be the single result track")
	assert.NotEmpty(t, h.queue[0].URL, "played track has no resolved stream URL")
	assert.Zero(t, h.index, "play index (the result itself)")

	a.mu.Lock()
	playGen, playPlaylist, pending := a.st.playGen, a.st.playPlaylist, a.resumePending
	_, metaKnown := a.metaByID["s1"]
	a.mu.Unlock()
	assert.Equal(t, a.st.gen, playGen, "search play did not commit the session generation")
	assert.Empty(t, playPlaylist, "a direct play has no playlist origin")
	assert.Nil(t, pending, "an explicit search play must consume a pending startup restore")
	assert.True(t, metaKnown, "played result's metadata was not indexed")
	assert.False(t, a.searchOpen, "search overlay still open after a play")
	assert.Nil(t, searchResultsStored(a), "search results survived closeSearch")
}

func TestSearchQueueAppendsTempTrackAndIndexesMetadata(t *testing.T) {
	a, _ := newSearchApp(t)
	a.searchOpen = true // the overlay is up while queueing results
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "s1", Title: "Hit", Artist: "Stars", Duration: 200, CoverArt: "cv-9"},
	}
	a.mu.Unlock()
	a.snapshotState() // the frame goroutine's snapshot carries the generation

	type hand struct {
		tracks []player.Track
	}
	handovers := make(chan hand, 1)
	a.playNextHandover = func(_ *player.Player, tracks []player.Track) error {
		handovers <- hand{tracks: tracks}
		return nil
	}

	a.queueSearchResult(0)

	var h hand
	waitFor(
		t,
		"queue action reached the player",
		func() bool {
			select {
			case h = <-handovers:
				return true
			default:
				return false
			}
		},
	)
	require.Len(t, h.tracks, 1, "queued handover must be the single result")
	require.Equal(t, "s1", h.tracks[0].ID, "queued handover must be the single result")
	require.NotEmpty(t, h.tracks[0].URL, "queued handover must carry a URL")

	a.mu.Lock()
	_, metaKnown := a.metaByID["s1"]
	playGen, gen := a.st.playGen, a.st.gen
	playPlaylist := a.st.playPlaylist
	a.mu.Unlock()
	assert.True(t, metaKnown, "queued result's metadata was not indexed (art/transport would break)")
	// A queued-only programme is still owned by the live session — but it
	// is a queue append, not a play: the playlist origin stays unset.
	assert.Equal(t, gen, playGen, "playGen (queued-only run owned by the session)")
	assert.Empty(t, playPlaylist, "queued-only run has no playlist origin")
	assert.True(t, a.searchOpen, "queue action must keep the overlay open for further queueing")
}

func TestQueueTracksNextSerializesAndIndexes(t *testing.T) {
	a := newTestApp(t, config.Config{})
	cl, err := navidrome.New("https://music.example.com", "alice", "")
	require.NoError(t, err)
	a.mu.Lock()
	a.st.client = cl
	a.st.gen = 1
	a.mu.Unlock()

	var mu sync.Mutex
	var order []string
	a.playNextHandover = func(_ *player.Player, tracks []player.Track) error {
		mu.Lock()
		order = append(order, tracks[0].ID)
		mu.Unlock()
		return nil
	}

	// Three rapid queue clicks from the table: all three append, in click
	// order, through the pump.
	for i := range 3 {
		a.queueTracksNext(
			[]navidrome.Track{
				{ID: fmt.Sprintf("t%d", i), Title: fmt.Sprintf("T%d", i)},
			},
			1,
		)
	}
	waitFor(
		t,
		"all three appends applied",
		func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(order) == 3
		},
	)
	mu.Lock()
	got := append([]string(nil), order...)
	mu.Unlock()
	assert.Equal(t, []string{"t0", "t1", "t2"}, got, "append order must follow click order")

	for i := range 3 {
		a.mu.Lock()
		_, ok := a.metaByID[fmt.Sprintf("t%d", i)]
		a.mu.Unlock()
		assert.True(t, ok, "track t%d metadata not indexed", i)
	}
}

func TestQueueTracksNextGuards(t *testing.T) {
	synctest.Test(
		t,
		func(t *testing.T) {
			a := newTestApp(t, config.Config{})
			cl, err := navidrome.New("https://music.example.com", "alice", "")
			require.NoError(t, err)
			a.mu.Lock()
			a.st.client = cl
			a.st.gen = 3
			a.mu.Unlock()

			var calls atomic.Int32
			a.playNextHandover = func(_ *player.Player, tracks []player.Track) error {
				calls.Add(1)
				return nil
			}

			tracks := []navidrome.Track{
				{ID: "t1", Title: "One"},
			}

			// Stale generation (the tracks were read under an older session).
			a.queueTracksNext(tracks, 2)
			// No session at all.
			a.mu.Lock()
			a.st.client = nil
			a.mu.Unlock()
			a.queueTracksNext(tracks, 3)
			a.mu.Lock()
			a.st.client = cl
			a.mu.Unlock()
			// Nothing to queue.
			a.queueTracksNext(nil, 3)
			synctest.Wait()
			require.Zero(t, calls.Load(), "handover ran for stale/session-less/empty appends")

			// A session replacement between the click and the pump drops the
			// handover wholesale.
			a.handoverMu.Lock() // holds the pump off until the reconnect has landed
			a.queueTracksNext(tracks, 3)
			a.mu.Lock()
			a.st.gen++
			a.mu.Unlock()
			a.handoverMu.Unlock()
			synctest.Wait()
			require.Zero(t, calls.Load(), "handover applied for a session that no longer exists")

			// Current session and generation: it goes through.
			a.mu.Lock()
			gen := a.st.gen
			a.mu.Unlock()
			a.queueTracksNext(tracks, gen)
			synctest.Wait()
			assert.EqualValues(t, 1, calls.Load(), "current-session append not applied")
		},
	)
}

func TestSearchOverlayOpenClose(t *testing.T) {
	a := newTestApp(t, config.Config{})
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "s1"},
	}
	a.st.searchErr = "boom"
	a.mu.Unlock()

	// openSearch needs a frame context for the focus command; a headless
	// one executes it as a no-op, which is exactly what we want here.
	a.openSearch(headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp))
	require.True(t, a.searchOpen, "overlay did not open")

	a.closeSearch()
	require.False(t, a.searchOpen, "overlay did not close")
	assert.Nil(t, searchResultsStored(a), "closeSearch left results behind")
	a.mu.Lock()
	err := a.st.searchErr
	seq := a.searchSeq
	a.mu.Unlock()
	assert.Empty(t, err, "closeSearch left an error behind")
	assert.NotZero(t, seq, "closeSearch did not invalidate in-flight requests")
}

func TestCtrlKOpensAndEscapeClosesSearch(t *testing.T) {
	a, _ := newSearchApp(t)
	et := newEventTest(t, a)
	et.frame()

	press := func(name key.Name, mod key.Modifiers) {
		et.r.Queue(key.Event{Name: name, Modifiers: mod, State: key.Press})
		et.r.Queue(key.Event{Name: name, Modifiers: mod, State: key.Release})
		et.frame()
	}

	// Ctrl+K opens the overlay.
	press("K", key.ModCtrl)
	require.True(t, a.searchOpen, "Ctrl+K did not open the search overlay")

	// Escape closes it.
	press(key.NameEscape, 0)
	require.False(t, a.searchOpen, "Escape did not close the search overlay")

	// Without the Ctrl modifier, K is left alone.
	press("K", 0)
	require.False(t, a.searchOpen, "plain K opened the search overlay")

	press("F", key.ModCtrl)
	require.True(t, a.searchOpen, "Ctrl+F did not open the search overlay")
	press(key.NameEscape, 0)

	// The slash opens the overlay without landing in the field: its text
	// event is routed before the focus moves to the editor.
	et.r.Queue(
		key.Event{Name: "/", State: key.Press},
		key.EditEvent{Text: "/"},
		key.Event{Name: "/", State: key.Release},
	)
	et.frame()
	require.True(t, a.searchOpen, "/ did not open the search overlay")
	assert.Empty(t, a.w.searchEd.Text(), "the opening slash was typed into the field")
	press(key.NameEscape, 0)

	press("/", key.ModShift)
	require.True(t, a.searchOpen, "Shift+/ did not open the search overlay")
}

func TestSearchResultSub(t *testing.T) {
	cases := []struct {
		tr   navidrome.Track
		want string
	}{
		{
			navidrome.Track{Artist: "A", Album: "B", Duration: 200},
			"A — B — 3:20",
		},
		{
			navidrome.Track{Artist: "A"},
			"A",
		},
		{
			navidrome.Track{Duration: 61},
			"1:01",
		},
		{
			navidrome.Track{},
			"",
		},
	}
	for i, c := range cases {
		assert.Equal(t, c.want, searchResultSub(c.tr), "case %d", i)
	}
}
