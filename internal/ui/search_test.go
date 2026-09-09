// Search overlay tests: the debounced dispatch to the server, the
// sequencing that rejects stale results (a newer query or a newer
// session), the explicit Play and Queue actions on results, the queue
// action's ordering and generation guards, and the overlay's open/close
// bookkeeping. Key routing for Ctrl+K and Escape is exercised through a
// real input router, exactly as in the running app.
package ui

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gioui.org/io/key"
	"gioui.org/op"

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
	if err != nil {
		t.Fatal(err)
	}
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

func TestSearchDebounceSendsOneQuery(t *testing.T) {
	a, s := newSearchApp(t)

	a.w.searchEd.SetText("ne")
	a.scheduleSearch()
	a.w.searchEd.SetText("neon")
	a.scheduleSearch()
	a.w.searchEd.SetText("neon lights")
	a.scheduleSearch()

	waitFor(t, "one debounced search request", func() bool {
		return s.searchRequests.Load() == 1
	})
	time.Sleep(40 * time.Millisecond)
	if got := s.searchRequests.Load(); got != 1 {
		t.Errorf("search requests = %d, want 1 (typing must coalesce)", got)
	}
	log := s.searchLogCopy()
	if len(log) != 1 || log[0] != "neon lights" {
		t.Errorf("search log = %q, want only the settled query", log)
	}
	a.mu.Lock()
	loading := a.st.searchLoading
	a.mu.Unlock()
	if loading {
		t.Error("search still marked loading after results landed")
	}
}

func TestSearchSubmitSkipsDebounce(t *testing.T) {
	a, s := newSearchApp(t)
	a.w.searchEd.SetText("immediate")
	a.searchSubmit()
	waitFor(t, "immediate search request", func() bool {
		return s.searchRequests.Load() == 1
	})
	log := s.searchLogCopy()
	if len(log) != 1 || log[0] != "immediate" {
		t.Errorf("search log = %q, want [immediate]", log)
	}
}

func TestSearchStaleResultsDropped(t *testing.T) {
	a, s := newSearchApp(t)
	gate := s.queueSearchResponse()

	a.runSearch("first") // parks on the gate
	waitFor(t, "first query reached the server", func() bool {
		return s.searchRequests.Load() == 1
	})

	// A newer query lands while the first is still in flight; the server
	// has no gate slot left, so it answers live with an empty result set.
	a.runSearch("second")
	waitFor(t, "second query answered and stored", func() bool {
		return s.searchRequests.Load() == 2 && searchResultsStored(a) != nil
	})

	// Releasing the stale answer now must not overwrite the newer state.
	gate <- []navidrome.Track{{ID: "old", Title: "Stale"}}
	time.Sleep(40 * time.Millisecond)
	res := searchResultsStored(a)
	for _, tr := range res {
		if tr.ID == "old" {
			t.Error("stale query's results overwrote the newer state")
		}
	}
	a.mu.Lock()
	loading := a.st.searchLoading
	a.mu.Unlock()
	if loading {
		t.Error("search stuck in loading after the stale answer landed")
	}
}

func TestSearchReconnectDropsResults(t *testing.T) {
	a, s := newSearchApp(t)
	gate := s.queueSearchResponse()

	a.runSearch("query")
	waitFor(t, "query reached the server", func() bool {
		return s.searchRequests.Load() == 1
	})

	// The session is replaced while the request is in flight — exactly what
	// a successful connect commits: a generation bump plus the session
	// reset (which itself clears the search state).
	a.mu.Lock()
	a.st.gen++
	a.resetSessionLocked()
	a.mu.Unlock()
	gate <- []navidrome.Track{{ID: "s9", Title: "Old session"}}

	waitFor(t, "loading cleared after reconnect", func() bool {
		return stateOf(a, func(st *state) bool { return !st.searchLoading })
	})
	// The stale answer itself is dropped; resetSessionLocked would have
	// cleared any results, so none may appear either way.
	if res := searchResultsStored(a); len(res) > 0 {
		t.Errorf("results = %v, want none (old session's answer dropped)", res)
	}
}

func TestSearchEmptyQueryClearsResultsWithoutRequest(t *testing.T) {
	a, s := newSearchApp(t)
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{{ID: "s1"}}
	a.mu.Unlock()

	a.runSearch("   ")
	if res := searchResultsStored(a); res != nil {
		t.Errorf("results = %v, want cleared by a whitespace-only query", res)
	}
	time.Sleep(20 * time.Millisecond)
	if got := s.searchRequests.Load(); got != 0 {
		t.Errorf("search requests = %d, want 0 (empty query never sent)", got)
	}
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

	a.playSearchResult(0)

	var h hand
	waitFor(t, "search play handed a queue to the player", func() bool {
		select {
		case h = <-handovers:
			return true
		default:
			return false
		}
	})
	if len(h.queue) != 1 || h.queue[0].ID != "s1" {
		t.Fatalf("played queue = %+v, want the single result track", h.queue)
	}
	if h.queue[0].URL == "" {
		t.Error("played track has no resolved stream URL")
	}
	if h.index != 0 {
		t.Errorf("play index = %d, want 0 (the result itself)", h.index)
	}

	a.mu.Lock()
	playGen, playPlaylist, pending := a.st.playGen, a.st.playPlaylist, a.resumePending
	_, metaKnown := a.metaByID["s1"]
	a.mu.Unlock()
	if playGen != a.st.gen {
		t.Error("search play did not commit the session generation")
	}
	if playPlaylist != "" {
		t.Errorf("playPlaylist = %q, want none (a direct play has no playlist origin)", playPlaylist)
	}
	if pending != nil {
		t.Error("an explicit search play must consume a pending startup restore")
	}
	if !metaKnown {
		t.Error("played result's metadata was not indexed")
	}
	if a.searchOpen {
		t.Error("search overlay still open after a play")
	}
	if res := searchResultsStored(a); res != nil {
		t.Error("search results survived closeSearch")
	}
}

func TestSearchQueueAppendsTempTrackAndIndexesMetadata(t *testing.T) {
	a, _ := newSearchApp(t)
	a.searchOpen = true // the overlay is up while queueing results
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
	waitFor(t, "queue action reached the player", func() bool {
		select {
		case h = <-handovers:
			return true
		default:
			return false
		}
	})
	if len(h.tracks) != 1 || h.tracks[0].ID != "s1" || h.tracks[0].URL == "" {
		t.Fatalf("queued handover = %+v, want the single result with a URL", h.tracks)
	}

	a.mu.Lock()
	_, metaKnown := a.metaByID["s1"]
	playGen := a.st.playGen
	a.mu.Unlock()
	if !metaKnown {
		t.Error("queued result's metadata was not indexed (art/transport would break)")
	}
	if playGen != 0 {
		t.Error("queue action committed a play generation (played instead of queued)")
	}
	if !a.searchOpen {
		t.Error("queue action must keep the overlay open for further queueing")
	}
}

func TestQueueTracksNextSerializesAndIndexes(t *testing.T) {
	a := newTestApp(t, config.Config{})
	cl, err := navidrome.New("https://music.example.com", "alice", "")
	if err != nil {
		t.Fatal(err)
	}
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
	for i := 0; i < 3; i++ {
		a.queueTracksNext([]navidrome.Track{{ID: fmt.Sprintf("t%d", i), Title: fmt.Sprintf("T%d", i)}}, 1)
	}
	waitFor(t, "all three appends applied", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(order) == 3
	})
	mu.Lock()
	got := append([]string(nil), order...)
	mu.Unlock()
	if got[0] != "t0" || got[1] != "t1" || got[2] != "t2" {
		t.Errorf("append order = %v, want click order [t0 t1 t2]", got)
	}

	for i := 0; i < 3; i++ {
		a.mu.Lock()
		_, ok := a.metaByID[fmt.Sprintf("t%d", i)]
		a.mu.Unlock()
		if !ok {
			t.Errorf("track t%d metadata not indexed", i)
		}
	}
}

func TestQueueTracksNextGuards(t *testing.T) {
	a := newTestApp(t, config.Config{})
	cl, err := navidrome.New("https://music.example.com", "alice", "")
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.st.client = cl
	a.st.gen = 3
	a.mu.Unlock()

	var calls atomic.Int32
	a.playNextHandover = func(_ *player.Player, tracks []player.Track) error {
		calls.Add(1)
		return nil
	}

	tracks := []navidrome.Track{{ID: "t1", Title: "One"}}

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
	time.Sleep(30 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatalf("handover ran %d time(s), want 0 for stale/session-less/empty appends", calls.Load())
	}

	// A session replacement between the click and the pump drops the
	// handover wholesale.
	a.queueTracksNext(tracks, 3)
	a.mu.Lock()
	a.st.gen++ // reconnect lands before the pump applies it
	a.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("handover applied for a session that no longer exists")
	}

	// Current session and generation: it goes through.
	a.mu.Lock()
	gen := a.st.gen
	a.mu.Unlock()
	a.queueTracksNext(tracks, gen)
	waitFor(t, "current-session append applied", func() bool { return calls.Load() == 1 })
}

func TestSearchOverlayOpenClose(t *testing.T) {
	a := newTestApp(t, config.Config{})
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{{ID: "s1"}}
	a.st.searchErr = "boom"
	a.mu.Unlock()

	// openSearch needs a frame context for the focus command; a headless
	// one executes it as a no-op, which is exactly what we want here.
	gtx := headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp)
	a.openSearch(gtx)
	if !a.searchOpen {
		t.Fatal("overlay did not open")
	}

	a.closeSearch()
	if a.searchOpen {
		t.Fatal("overlay did not close")
	}
	if res := searchResultsStored(a); res != nil {
		t.Error("closeSearch left results behind")
	}
	a.mu.Lock()
	err := a.st.searchErr
	seq := a.searchSeq
	a.mu.Unlock()
	if err != "" {
		t.Error("closeSearch left an error behind")
	}
	if seq == 0 {
		t.Error("closeSearch did not invalidate in-flight requests")
	}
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
	if !a.searchOpen {
		t.Fatal("Ctrl+K did not open the search overlay")
	}

	// Escape closes it.
	press(key.NameEscape, 0)
	if a.searchOpen {
		t.Fatal("Escape did not close the search overlay")
	}

	// Without the Ctrl modifier, K is left alone.
	press("K", 0)
	if a.searchOpen {
		t.Fatal("plain K opened the search overlay")
	}
}

func TestSearchResultSub(t *testing.T) {
	cases := []struct {
		tr   navidrome.Track
		want string
	}{
		{navidrome.Track{Artist: "A", Album: "B", Duration: 200}, "A — B — 3:20"},
		{navidrome.Track{Artist: "A"}, "A"},
		{navidrome.Track{Duration: 61}, "1:01"},
		{navidrome.Track{}, ""},
	}
	for i, c := range cases {
		if got := searchResultSub(c.tr); got != c.want {
			t.Errorf("case %d: searchResultSub = %q, want %q", i, got, c.want)
		}
	}
}
