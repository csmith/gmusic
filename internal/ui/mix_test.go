package ui

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gioui.org/op"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/mix"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// mixHarness is a live session with a known library. Its player state is set
// by the test, and handovers apply to that state the way the real player would.
type mixHarness struct {
	a *App

	mu      sync.Mutex
	ps      player.State
	extends []mixExtendCall
	played  [][]player.Track
	failure error
}

type mixExtendCall struct {
	from int
	ids  []string
}

func newMixHarness(t *testing.T, songs ...navidrome.Track) *mixHarness {
	t.Helper()
	a := newPlayNextApp(t)
	h := &mixHarness{a: a}
	a.mu.Lock()
	a.mixGen = mix.NewGenerator(func() float64 { return 0 }, time.Now)
	a.mixGen.SetLibrary(songs)
	a.st.librarySongs = len(songs)
	a.mu.Unlock()
	a.mixSnapshot = func(*player.Player) player.State {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.ps
	}
	a.mixExtend = func(_ *player.Player, from int, tracks []player.Track) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.failure != nil {
			return h.failure
		}
		h.extends = append(h.extends, mixExtendCall{from, playerTrackIDs(tracks)})
		h.ps.Queue = append(append([]player.Track(nil), h.ps.Queue[:from]...), tracks...)
		return nil
	}
	a.playQueue = func(_ *player.Player, queue []player.Track, index int) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.played = append(h.played, queue)
		h.ps = player.State{Queue: queue, Index: index, Playing: true, PlayNextPos: -1}
		return nil
	}
	return h
}

func (h *mixHarness) setState(f func(ps *player.State)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(&h.ps)
}

func (h *mixHarness) state() player.State {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ps
}

func (h *mixHarness) extendCalls() []mixExtendCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]mixExtendCall(nil), h.extends...)
}

// start selects the mix and presses play, waiting for the handover.
func (h *mixHarness) start(t *testing.T) {
	t.Helper()
	h.a.selectMix()
	h.a.playFrom(0)
	waitFor(
		t,
		"mix handover",
		func() bool {
			h.a.mu.Lock()
			defer h.a.mu.Unlock()
			return h.a.st.playMix && !h.a.st.resolving
		},
	)
}

func playerTrackIDs(tracks []player.Track) []string {
	ids := make([]string, len(tracks))
	for i, t := range tracks {
		ids[i] = t.ID
	}
	return ids
}

func numberedSongs(n int) []navidrome.Track {
	songs := make([]navidrome.Track, n)
	for i := range songs {
		songs[i] = navidrome.Track{ID: "s" + itoa(i), Title: "Song " + itoa(i)}
	}
	return songs
}

func TestMixPlayHandsOverTrackPlusLookahead(t *testing.T) {
	h := newMixHarness(t, numberedSongs(10)...)
	h.start(t)

	require.Len(t, h.played, 1)
	queue := h.played[0]
	assert.Len(t, queue, mixLookahead+1)
	assert.Equal(t, 0, h.state().Index)
	for _, tr := range queue {
		assert.NotEmpty(t, tr.URL, "stream URL resolved")
	}
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	assert.Equal(t, h.a.st.gen, h.a.st.playGen, "the session owns the queue")
	assert.Empty(t, h.a.st.playPlaylist)
	_, indexed := h.a.metaByID[queue[0].ID]
	assert.True(t, indexed, "picks join the session metadata index")
}

func TestMixPlayWithoutLibraryDoesNothing(t *testing.T) {
	h := newMixHarness(t)
	h.a.selectMix()
	h.a.playFrom(0)
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	assert.False(t, h.a.st.playMix)
	assert.False(t, h.a.st.resolving)
}

func TestMixPlayReportsWeightsExcludingEverything(t *testing.T) {
	h := newMixHarness(t, numberedSongs(3)...)
	h.a.mu.Lock()
	h.a.st.mixWeights.NeverPlayed = 0
	h.a.mu.Unlock()
	h.a.selectMix()
	h.a.playFrom(0)
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	assert.False(t, h.a.st.playMix)
	assert.Equal(t, "mix: no tracks match the weights", h.a.st.opErr)
}

func TestMixRefillTopsUpChainingFromQueueEnd(t *testing.T) {
	h := newMixHarness(t, numberedSongs(10)...)
	h.start(t)

	h.a.refillMix()
	assert.Empty(t, h.extendCalls(), "lookahead already full")

	for i := range 3 {
		h.setState(func(ps *player.State) { ps.Index = i })
		h.a.mixTick(h.state())
	}
	waitFor(t, "top-up", func() bool { return len(h.extendCalls()) == 1 })
	calls := h.extendCalls()
	assert.Equal(t, mixLookahead+1, calls[0].from, "appends at the end")
	assert.Len(t, calls[0].ids, 2, "only what is missing")

	queue := h.state().Queue
	seen := map[string]bool{}
	for _, tr := range queue {
		assert.False(t, seen[tr.ID], "%s repeats within the mix", tr.ID)
		seen[tr.ID] = true
	}
}

func TestMixRefillRunningDryAppendsFullLookahead(t *testing.T) {
	h := newMixHarness(t, numberedSongs(10)...)
	h.start(t)
	h.setState(func(ps *player.State) { ps.Index = len(ps.Queue) - 1; ps.Playing = false })

	h.a.refillMix()
	calls := h.extendCalls()
	require.Len(t, calls, 1)
	assert.Len(t, calls[0].ids, mixLookahead)
}

func TestMixFollowsPlayNextTrackOnce(t *testing.T) {
	// The tail was generated to follow the previous track. Once a play-next
	// track starts, what comes next should follow that instead.
	songs := []navidrome.Track{
		{ID: "a", ArtistID: "x"}, {ID: "b", ArtistID: "x"}, {ID: "c", ArtistID: "x"}, {ID: "d", ArtistID: "x"},
		{ID: "e", ArtistID: "x"}, {ID: "f", ArtistID: "x"}, {ID: "g", ArtistID: "x"},
		{ID: "temp", ArtistID: "y"}, {ID: "match", ArtistID: "y"},
	}
	h := newMixHarness(t, songs...)
	h.start(t)

	h.setState(
		func(ps *player.State) {
			ps.Index = 1 // the resume cursor, not yet played
			ps.PlayNext = []player.Track{{ID: "temp"}}
			ps.PlayNextPos = 0
			ps.PlayNextActive = true
		},
	)
	h.a.mu.Lock()
	h.a.mixGen = mix.NewGenerator(func() float64 { return 0.5 }, time.Now)
	h.a.mixGen.SetLibrary(songs)
	h.a.mixGen.MarkPlayed("temp")
	h.a.st.mixWeights = mix.Weights{
		Rated:            h.a.st.mixWeights.Rated,
		NeverPlayed:      1,
		SameArtist:       10000,
		SameAlbum:        1,
		SameGenre:        1,
		Starred:          1,
		RarelyPlayed:     1,
		FrequentlyPlayed: 1,
	}
	h.a.mu.Unlock()

	h.a.refillMix()
	calls := h.extendCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, 1, calls[0].from, "replaces from the unplayed resume cursor")
	require.Len(t, calls[0].ids, mixLookahead)
	assert.Equal(t, "match", calls[0].ids[0], "the next track follows the play-next track")

	h.a.refillMix()
	assert.Len(t, h.extendCalls(), 1, "regenerated only once per play-next track")
}

func TestMixWeightChangeRegeneratesTail(t *testing.T) {
	h := newMixHarness(t, numberedSongs(20)...)
	h.start(t)

	h.a.mixWeightsSettled()
	waitFor(t, "regeneration", func() bool { return len(h.extendCalls()) == 1 })
	assert.Equal(t, 1, h.extendCalls()[0].from)
	assert.Len(t, h.extendCalls()[0].ids, mixLookahead)
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	assert.False(t, h.a.mixRegen)
}

func TestMixRegenerationRetriedAfterQueueMoved(t *testing.T) {
	h := newMixHarness(t, numberedSongs(20)...)
	h.start(t)
	h.a.mu.Lock()
	h.a.mixRegen = true
	h.a.mu.Unlock()
	h.failure = player.ErrQueueMoved

	h.a.refillMix()
	h.a.mu.Lock()
	assert.True(t, h.a.mixRegen, "still owed")
	assert.Empty(t, h.a.st.opErr, "a moved queue is routine")
	h.a.mu.Unlock()

	h.failure = nil
	h.a.refillMix()
	assert.Len(t, h.extendCalls(), 1)
}

func TestMixRefillStopsOncePlaylistPlays(t *testing.T) {
	h := newMixHarness(t, numberedSongs(10)...)
	h.start(t)

	h.a.playTracks([]navidrome.Track{{ID: "p1"}}, "pl1", 0, 0, 1)
	waitFor(
		t,
		"playlist handover",
		func() bool {
			h.a.mu.Lock()
			defer h.a.mu.Unlock()
			return h.a.st.playPlaylist == "pl1" && !h.a.st.resolving
		},
	)
	h.a.refillMix()
	assert.Empty(t, h.extendCalls(), "a playlist is never extended")
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	assert.False(t, h.a.st.playMix)
}

func TestMixDryParksUntilWeightsChange(t *testing.T) {
	h := newMixHarness(t, numberedSongs(10)...)
	h.start(t)
	h.setState(func(ps *player.State) { ps.Index = len(ps.Queue) - 1 })
	h.a.mu.Lock()
	h.a.st.mixWeights.NeverPlayed = 0
	h.a.mu.Unlock()

	h.a.refillMix()
	h.a.mu.Lock()
	assert.True(t, h.a.mixDry)
	assert.Equal(t, "mix: no tracks match the weights", h.a.st.opErr)
	h.a.st.mixWeights.NeverPlayed = 1
	h.a.mu.Unlock()

	h.a.refillMix()
	assert.Empty(t, h.extendCalls(), "parked")

	h.a.mixWeightsSettled()
	waitFor(t, "unparked", func() bool { return len(h.extendCalls()) == 1 })
}

func TestMixTickStartsCooldownForAnyProgramme(t *testing.T) {
	h := newMixHarness(t, navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"})
	h.a.mixTick(player.State{Queue: []player.Track{{ID: "a"}}, Playing: true, PlayNextPos: -1})

	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	picks := h.a.mixGen.Generate(h.a.st.mixWeights, "", nil, 1)
	require.Len(t, picks, 1)
	assert.Equal(t, "b", picks[0].ID)
}

func TestEditReachesGeneratorSnapshot(t *testing.T) {
	h := newMixHarness(t, navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"})
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	h.a.st.mixWeights.Rated[0] = 0
	h.a.applyTrackEditLocked("a", navidrome.Track{ID: "a", Rating: 1})
	picks := h.a.mixGen.Generate(h.a.st.mixWeights, "", nil, 1)
	require.Len(t, picks, 1)
	assert.Equal(t, "b", picks[0].ID, "a one-star track is excluded straight away")
}

func TestSliderScale(t *testing.T) {
	assert.Zero(t, sliderToWeight(0), "bottom of the slider excludes")
	assert.Zero(t, weightToSlider(0))
	assert.InDelta(t, 0.1, sliderToWeight(mixSliderOffZone), 1e-9)
	assert.InDelta(t, 1, sliderToWeight((1+mixSliderOffZone)/2), 1e-9, "neutral sits mid-scale")
	assert.InDelta(t, 10, sliderToWeight(1), 1e-9)

	for _, v := range []float64{0, 0.1, 0.75, 0.8, 1, 3, 5, 7.5, 10} {
		assert.InDelta(t, v, sliderToWeight(weightToSlider(v)), 1e-9, "round trip of %v", v)
	}
	assert.Equal(t, "Off", weightLabel(0))
	assert.Equal(t, "0.75", weightLabel(0.75))
	assert.Equal(t, "10", weightLabel(10))
}

func TestMixDefaultsFitTheSliders(t *testing.T) {
	w := mix.DefaultWeights()
	for _, s := range mixSliders {
		v := *s.field(&w)
		assert.GreaterOrEqual(t, v, 0.0, s.label)
		assert.LessOrEqual(t, v, 10.0, s.label)
	}
}

func TestMixWeightsPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	a := newTestAppAt(t, config.Config{}, path)
	a.applyMixWeight(0, 2.5)
	a.mixWeightsSettled()

	cfg, err := config.Load(path)
	require.NoError(t, err)
	require.NotNil(t, cfg.Mix)
	assert.InDelta(t, 2.5, cfg.Mix.Starred, 1e-9)

	b := newTestAppAt(t, cfg, path)
	assert.InDelta(t, 2.5, b.st.mixWeights.Starred, 1e-9)
	assert.InDelta(t, weightToSlider(2.5), b.w.mixSliders[0].Value, 1e-6)
}

func TestResumeRecordsThatMixWasPlaying(t *testing.T) {
	h := newMixHarness(t, numberedSongs(10)...)
	h.a.mu.Lock()
	h.a.st.creds.ServerURL, h.a.st.creds.Username = "https://music.example.com", "alice"
	h.a.mu.Unlock()
	h.start(t)

	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	changed, moved := h.a.resumeRecordLocked(h.state())
	assert.True(t, changed && moved)
	require.NotNil(t, h.a.st.creds.Resume)
	assert.True(t, h.a.st.creds.Resume.Mix)
	assert.Empty(t, h.a.st.creds.Resume.PlaylistID)

	changed, _ = h.a.resumeRecordLocked(h.state())
	assert.False(t, changed, "position changes are not worth a save")
}

func mixTestServer(t *testing.T) *fakeServer {
	t.Helper()
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "pl1", Name: "Alpha"}},
		map[string][]navidrome.Track{"pl1": {{ID: "t1", Title: "One"}}},
	)
	s.mu.Lock()
	s.librarySongs = numberedSongs(5)
	s.mu.Unlock()
	return s
}

func librarySize(a *App) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st.librarySongs
}

func TestConnectLoadsAndPeriodicallyRefreshesLibrary(t *testing.T) {
	s := mixTestServer(t)
	a := newTestApp(t, config.Config{})
	a.libraryInterval = time.Millisecond
	a.connect(s.URL(), "alice", "")
	waitFor(t, "library", func() bool { return librarySize(a) == 5 })

	s.mu.Lock()
	s.librarySongs = numberedSongs(7)
	s.mu.Unlock()
	waitFor(t, "refreshed library", func() bool { return librarySize(a) == 7 })
}

func TestServerPlaysCoolDownAfterConnect(t *testing.T) {
	s := mixTestServer(t)
	songs := numberedSongs(5)
	for i := range songs[:4] {
		songs[i].Played = navidrome.Timestamp{Time: time.Now().Add(-time.Hour)}
	}
	s.librarySongs = songs
	a := newTestApp(t, config.Config{})
	a.connect(s.URL(), "alice", "")
	waitFor(t, "library", func() bool { return librarySize(a) == 5 })

	a.mu.Lock()
	defer a.mu.Unlock()
	picks := a.mixGen.Generate(mix.DefaultWeights(), "", nil, 1)
	require.Len(t, picks, 1)
	assert.Equal(t, "s4", picks[0].ID)
}

func TestLibraryFailureIsReportedThenRetried(t *testing.T) {
	s := mixTestServer(t)
	s.failLibrary.Store(true)
	a := newTestApp(t, config.Config{})
	a.libraryRetry = time.Millisecond
	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"library error",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.st.libraryErr != "" && !a.st.libraryLoading
		},
	)

	s.failLibrary.Store(false)
	waitFor(t, "library", func() bool { return librarySize(a) == 5 })
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.Empty(t, a.st.libraryErr)
}

func TestFailedRefreshKeepsLibrary(t *testing.T) {
	s := mixTestServer(t)
	a := newTestApp(t, config.Config{})
	a.libraryInterval = time.Millisecond
	a.connect(s.URL(), "alice", "")
	waitFor(t, "library", func() bool { return librarySize(a) == 5 })

	s.failLibrary.Store(true)
	before := s.libraryRequests.Load()
	waitFor(t, "failed refresh", func() bool { return s.libraryRequests.Load() > before+1 })
	assert.Equal(t, 5, librarySize(a))
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.Empty(t, a.st.libraryErr)
}

func TestReconnectResetsMix(t *testing.T) {
	s := mixTestServer(t)
	a := newTestApp(t, config.Config{})
	a.connect(s.URL(), "alice", "")
	waitFor(t, "library", func() bool { return librarySize(a) == 5 })
	a.mu.Lock()
	a.st.mixSelected = true
	a.st.playMix = true
	gen := a.st.gen
	a.mu.Unlock()

	s.mu.Lock()
	s.librarySongs = numberedSongs(2)
	s.mu.Unlock()
	a.connect(s.URL(), "bob", "")
	waitFor(
		t,
		"new session",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.st.gen == gen+1 && a.st.librarySongs == 2
		},
	)
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.False(t, a.st.playMix)
	assert.False(t, a.st.mixSelected)
}

func TestPlaylistRefreshKeepsMixSelected(t *testing.T) {
	s := mixTestServer(t)
	a := newTestApp(t, config.Config{})
	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"first playlist selected",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.st.selected == 0 && !a.st.tracksLoading
		},
	)

	a.selectMix()
	before := s.plRequests.Load()
	a.fetchPlaylists()
	waitFor(
		t,
		"refresh",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return s.plRequests.Load() > before && !a.st.playlistsLoading
		},
	)
	a.mu.Lock()
	assert.True(t, a.st.mixSelected)
	assert.Equal(t, -1, a.st.selected)
	a.mu.Unlock()

	a.selectPlaylist(0)
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.False(t, a.st.mixSelected)
}

func TestStartupRestoresMixSelectionWithoutPlaying(t *testing.T) {
	s := mixTestServer(t)
	a := newTestApp(
		t,
		config.Config{
			Resume: &config.Resume{ServerURL: s.URL(), Username: "alice", Mix: true},
		},
	)
	played := make(chan struct{}, 1)
	a.playQueue = func(*player.Player, []player.Track, int) error {
		played <- struct{}{}
		return nil
	}
	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"mix selected",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.st.mixSelected && a.resumePending == nil
		},
	)
	a.mu.Lock()
	assert.Equal(t, -1, a.st.selected)
	a.mu.Unlock()
	assert.Empty(t, played, "nothing auto-plays")
}

func TestMixViewRenders(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)
	a.selectMix()
	rec, _ := laySidebarContent(a, windowHeightDp)
	assert.Positive(t, rec.dims["mix"].Size.Y)
	assert.NotPanics(t, func() { frameApp(a, windowWidthDp, windowHeightDp) })
}

func TestNewMixQueue(t *testing.T) {
	queue := []player.Track{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}, {ID: "e"}, {ID: "f"}}
	run := []player.Track{{ID: "x"}, {ID: "y"}, {ID: "z"}}

	cases := []struct {
		name     string
		ps       player.State
		previous []string
		current  string
		upcoming []string
	}{
		{
			name:     "first track has no history",
			ps:       player.State{Queue: queue, Index: 0, Playing: true, PlayNextPos: -1},
			current:  "a",
			upcoming: []string{"b", "c", "d", "e", "f"},
		},
		{
			name:     "history is capped to the most recent tracks",
			ps:       player.State{Queue: queue, Index: 4, Playing: true, PlayNextPos: -1},
			previous: []string{"b", "c", "d"},
			current:  "e",
			upcoming: []string{"f"},
		},
		{
			name: "cursor is still to come during a play-next track",
			ps: player.State{
				Queue: queue, Index: 2, Playing: true,
				PlayNext: run, PlayNextPos: 0, PlayNextActive: true,
			},
			previous: []string{"a", "b"},
			current:  "x",
			upcoming: []string{"c", "d", "e", "f"},
		},
		{
			name: "earlier run tracks are the latest history",
			ps: player.State{
				Queue: queue, Index: 3, Playing: true,
				PlayNext: run, PlayNextPos: 2, PlayNextActive: true,
			},
			previous: []string{"c", "x", "y"},
			current:  "z",
			upcoming: []string{"d", "e", "f"},
		},
		{
			name: "an inactive run doesn't count as played",
			ps: player.State{
				Queue: queue, Index: 1, Playing: true,
				PlayNext: run, PlayNextPos: 1,
			},
			previous: []string{"a"},
			current:  "b",
			upcoming: []string{"c", "d", "e", "f"},
		},
		{
			name:     "stopped keeps the parked track",
			ps:       player.State{Queue: queue, Index: 1, PlayNextPos: -1},
			previous: []string{"a"},
			current:  "b",
			upcoming: []string{"c", "d", "e", "f"},
		},
		{
			name:     "cursor past the end has nothing current",
			ps:       player.State{Queue: queue[:2], Index: 2, PlayNextPos: -1},
			previous: []string{"a", "b"},
		},
		{
			name: "empty player",
			ps:   player.State{Index: -1, PlayNextPos: -1},
		},
	}
	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				q := newMixQueue(tc.ps)
				assert.Equal(t, tc.previous, nilIfEmpty(playerTrackIDs(q.previous)))
				assert.Equal(t, tc.upcoming, nilIfEmpty(playerTrackIDs(q.upcoming)))
				if tc.current == "" {
					assert.Nil(t, q.current)
					return
				}
				require.NotNil(t, q.current)
				assert.Equal(t, tc.current, q.current.ID)
			},
		)
	}
}

func TestNewMixQueueLeavesPlayerStateIntact(t *testing.T) {
	queue := []player.Track{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	newMixQueue(
		player.State{
			Queue: queue, Index: 1, Playing: true,
			PlayNext: []player.Track{{ID: "x"}, {ID: "y"}}, PlayNextPos: 1, PlayNextActive: true,
		},
	)
	assert.Equal(t, []string{"a", "b", "c", "d"}, playerTrackIDs(queue))
}

func TestMixQueueShownOnlyForALiveMix(t *testing.T) {
	cases := []struct {
		name      string
		mutate    func(s *state)
		wantShown bool
	}{
		{"mix playing", func(*state) {}, true},
		{"another programme", func(s *state) { s.playMix = false }, false},
		{"previous session's queue", func(s *state) { s.playGen = s.gen - 1 }, false},
		{"handover resolving", func(s *state) { s.resolving = true }, false},
	}
	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				a := newTestApp(t, config.Config{})
				goOnline(a)
				a.selectMix()
				a.update(
					func(s *state) {
						s.gen = 2
						s.playGen = 2
						s.playMix = true
						s.ps = player.State{
							Queue:       []player.Track{{ID: "a", Title: "A"}, {ID: "b", Title: "B"}, {ID: "c", Title: "C"}},
							Index:       1,
							Playing:     true,
							PlayNextPos: -1,
						}
						tc.mutate(s)
					},
				)
				a.snapshotState()
				d := a.layoutMixQueue(headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp))
				if tc.wantShown {
					assert.Positive(t, d.Size.Y)
				} else {
					assert.Zero(t, d.Size.Y)
				}
			},
		)
	}
}

func nilIfEmpty(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	return ids
}
