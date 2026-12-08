package ui

import (
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/pointer"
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
	a.mixGen = mix.NewGenerator(func() uint64 { return 0 }, time.Now)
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

func TestMixRefillExcludesPlayingTrack(t *testing.T) {
	a := newTestApp(t, config.Config{})
	ps := player.State{
		Queue: []player.Track{
			{ID: "playing"},
			{ID: "next"},
			{ID: "last"},
		},
		Playing:     true,
		PlayNextPos: -1,
	}
	a.mu.Lock()
	plan := a.planRefillLocked(ps)
	a.mu.Unlock()

	assert.Equal(t, "last", plan.seedID, "chains from the end of the tail")
	assert.ElementsMatch(t, []string{"playing", "next", "last"}, plan.exclude)
}

func TestMixFollowsPlayNextTrackOnce(t *testing.T) {
	// The tail was generated to follow the previous track. Once a play-next
	// track starts, what comes next should follow that instead.
	songs := []navidrome.Track{
		{ID: "a", ArtistID: "x"},
		{ID: "b", ArtistID: "x"},
		{ID: "c", ArtistID: "x"},
		{ID: "d", ArtistID: "x"},
		{ID: "e", ArtistID: "x"},
		{ID: "f", ArtistID: "x"},
		{ID: "g", ArtistID: "x"},
		{ID: "temp", ArtistID: "y"},
		{ID: "match", ArtistID: "y"},
	}
	h := newMixHarness(t, songs...)
	h.start(t)

	h.setState(
		func(ps *player.State) {
			ps.Index = 1 // the resume cursor, not yet played
			ps.PlayNext = []player.Track{
				{ID: "temp"},
			}
			ps.PlayNextPos = 0
			ps.PlayNextActive = true
		},
	)
	h.a.mu.Lock()
	h.a.mixGen = mix.NewGenerator(func() uint64 { return 0 }, time.Now)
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

// playTwoRuns plays a mix through two drained play-next runs, leaving the
// player on the source track after the second, with the tail refilled. States
// follow what the player publishes.
func playTwoRuns(h *mixHarness) {
	h.setState(
		func(ps *player.State) {
			ps.Index, ps.PlayNext, ps.PlayNextPos, ps.PlayNextActive = 1, []player.Track{
				{ID: "old"},
			}, 0, true
		},
	)
	h.a.refillMix()
	h.setState(
		func(ps *player.State) {
			ps.PlayNext, ps.PlayNextPos, ps.PlayNextActive = nil, -1, false
			ps.PlayNextPlayed = map[int][]player.Track{
				1: {
					{ID: "old"},
				},
			}
		},
	)
	h.a.refillMix()
	h.setState(
		func(ps *player.State) {
			ps.Index, ps.PlayNext, ps.PlayNextPos, ps.PlayNextActive = 2, []player.Track{
				{ID: "new"},
			}, 0, true
		},
	)
	h.a.refillMix()
	h.setState(
		func(ps *player.State) {
			ps.PlayNext, ps.PlayNextPos, ps.PlayNextActive = nil, -1, false
			ps.PlayNextPlayed = map[int][]player.Track{
				1: {
					{ID: "old"},
				},
				2: {
					{ID: "new"},
				},
			}
		},
	)
	h.a.refillMix()
}

// walkBackToOldRun steps Previous from the source track after the second run
// to the start of the first, which merges the two runs.
func walkBackToOldRun(h *mixHarness) {
	h.setState(
		func(ps *player.State) {
			ps.PlayNext, ps.PlayNextPos, ps.PlayNextActive = []player.Track{
				{ID: "new"},
			}, 0, true
			ps.PlayNextPlayed = map[int][]player.Track{
				1: {
					{ID: "old"},
				},
			}
		},
	)
	h.a.refillMix()
	h.setState(func(ps *player.State) { ps.Index, ps.PlayNextActive = 1, false })
	h.a.refillMix()
	h.setState(
		func(ps *player.State) {
			ps.PlayNext = []player.Track{
				{ID: "old"},
				{ID: "new"},
			}
			ps.PlayNextActive = true
			ps.PlayNextPlayed = nil
		},
	)
	h.a.refillMix()
}

func TestMixPreviousIntoOlderRunKeepsTail(t *testing.T) {
	h := newMixHarness(t, numberedSongs(50)...)
	h.start(t)
	playTwoRuns(h)
	source := h.state().Queue[1].ID
	h.a.mu.Lock()
	// As it would be in a real session, so a regeneration can't pick it again.
	h.a.mixGen.MarkPlayed(source)
	h.a.mu.Unlock()
	queue := playerTrackIDs(h.state().Queue)
	extends := len(h.extendCalls())

	walkBackToOldRun(h)
	assert.Len(t, h.extendCalls(), extends, "walking back generates nothing")

	h.setState(func(ps *player.State) { ps.PlayNextPos = 1 })
	h.a.refillMix()
	assert.Len(t, h.extendCalls(), extends, "nor does walking forward through what was heard")

	h.setState(
		func(ps *player.State) {
			ps.PlayNext, ps.PlayNextPos, ps.PlayNextActive = nil, -1, false
			ps.PlayNextPlayed = map[int][]player.Track{
				1: {
					{ID: "old"},
					{ID: "new"},
				},
			}
		},
	)
	h.a.refillMix()
	assert.Equal(t, source, h.state().Queue[1].ID, "the source track comes back")
	assert.Equal(t, queue, playerTrackIDs(h.state().Queue))
}

func TestMixFollowsTrackQueuedAfterWalkingBack(t *testing.T) {
	h := newMixHarness(t, numberedSongs(50)...)
	h.start(t)
	playTwoRuns(h)
	walkBackToOldRun(h)
	extends := len(h.extendCalls())

	// A track queued now joins the run behind the ones already heard.
	h.setState(
		func(ps *player.State) {
			ps.PlayNext = []player.Track{
				{ID: "old"},
				{ID: "new"},
				{ID: "newest"},
			}
			ps.PlayNextPos = 2
		},
	)
	h.a.refillMix()
	calls := h.extendCalls()
	require.Len(t, calls, extends+1)
	assert.Equal(t, 1, calls[extends].from)
	assert.Len(t, calls[extends].ids, mixLookahead)

	h.a.refillMix()
	assert.Len(t, h.extendCalls(), extends+1, "regenerated only once")
}

func TestMixRestartForgetsHeardRuns(t *testing.T) {
	h := newMixHarness(t, numberedSongs(50)...)
	h.start(t)
	playTwoRuns(h)

	h.start(t)
	extends := len(h.extendCalls())
	h.setState(
		func(ps *player.State) {
			ps.Index, ps.PlayNext, ps.PlayNextPos, ps.PlayNextActive = 1, []player.Track{
				{ID: "temp"},
			}, 0, true
		},
	)
	h.a.refillMix()
	assert.Len(t, h.extendCalls(), extends+1, "the new mix follows its first play-next track")
}

func TestMixKeepsTailAcrossRestartOfPlayNextTrack(t *testing.T) {
	h := newMixHarness(t, numberedSongs(20)...)
	h.start(t)
	h.setState(
		func(ps *player.State) {
			ps.Index = 1
			ps.PlayNext = []player.Track{
				{ID: "temp"},
			}
			ps.PlayNextPos = 0
			ps.PlayNextActive = true
		},
	)
	h.a.refillMix()
	require.Len(t, h.extendCalls(), 1, "the tail follows the play-next track")

	h.setState(func(ps *player.State) { ps.Playing = false })
	h.a.refillMix()
	h.setState(func(ps *player.State) { ps.Playing = true })
	h.a.refillMix()

	assert.Len(t, h.extendCalls(), 1, "stopping and restarting the track is not a new listener choice")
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

func TestMixRegenerationKeepsTailWeightsDoNotAffect(t *testing.T) {
	h := newMixHarness(t, numberedSongs(200)...)
	h.start(t)
	h.setState(func(ps *player.State) { ps.Index = 2 })
	h.a.refillMix() // tops the tail back up, as playback does
	queue := playerTrackIDs(h.state().Queue)

	h.a.mixWeightsSettled()
	waitFor(t, "regeneration", func() bool { return len(h.extendCalls()) == 2 })

	last := h.extendCalls()[1]
	assert.Equal(t, 3, last.from)
	assert.Equal(t, queue[3:], last.ids)
}

func TestMixPlayDrawsAFreshMix(t *testing.T) {
	h := newMixHarness(t, numberedSongs(200)...)
	seed := uint64(0)
	h.a.mu.Lock()
	h.a.mixGen = mix.NewGenerator(
		func() uint64 {
			seed++
			return seed
		},
		time.Now,
	)
	h.a.mixGen.SetLibrary(numberedSongs(200))
	h.a.mu.Unlock()

	h.start(t)
	first := playerTrackIDs(h.state().Queue)
	h.start(t)
	assert.NotEqual(t, first, playerTrackIDs(h.state().Queue))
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

	h.a.playTracks(
		[]navidrome.Track{
			{ID: "p1"},
		},
		"pl1",
		0,
		0,
		1,
	)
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
	h.a.mixTick(player.State{
		Queue: []player.Track{
			{ID: "a"},
		},
		Playing:     true,
		PlayNextPos: -1,
	})

	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	picks := h.a.mixGen.Generate(h.a.st.mixWeights, "", nil, 0, 1)
	require.Len(t, picks, 1)
	assert.Equal(t, "b", picks[0].ID)
}

func TestEditReachesGeneratorSnapshot(t *testing.T) {
	h := newMixHarness(t, navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"})
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	h.a.st.mixWeights.Rated[0] = 0
	h.a.applyTrackEditLocked("a", navidrome.Track{ID: "a", Rating: 1})
	picks := h.a.mixGen.Generate(h.a.st.mixWeights, "", nil, 0, 1)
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

func TestSliderSteps(t *testing.T) {
	assert.Zero(
		t,
		sliderToWeight(stepSlider(mixSliderOffZone, -1, mixSliderStep)),
		"one step down from the lowest weight is off",
	)
	assert.Zero(t, stepSlider(0, -1, mixSliderStep), "the bottom holds")
	assert.InDelta(
		t,
		0.1,
		sliderToWeight(stepSlider(0, 1, mixSliderStep)),
		1e-9,
		"one step up from off is the lowest weight",
	)
	assert.InDelta(
		t,
		1,
		sliderToWeight(stepSlider(weightToSlider(0.1), 12, mixSliderStep)),
		1e-9,
		"neutral is on the grid",
	)
	assert.InDelta(t, 10, sliderToWeight(stepSlider(weightToSlider(1), 12, mixSliderStep)), 1e-9)
	assert.InDelta(t, 1, stepSlider(1, 1, mixSliderStep), 0, "the top holds")

	// A drag can leave the slider between grid points; a step still moves it
	// the way it was pushed, onto the grid.
	for _, pos := range []float32{0.3, 0.319, 0.321, 0.339} {
		up, down := stepSlider(pos, 1, mixSliderStep), stepSlider(pos, -1, mixSliderStep)
		assert.Greater(t, up, pos)
		assert.Less(t, down, pos)
		assert.InDelta(t, 2*mixSliderStep, up-down, 1e-6, "from %v", pos)
		assert.InDelta(t, math.Round(float64(up/mixSliderStep)), up/mixSliderStep, 1e-4, "from %v", pos)
	}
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
	store := testStore(t)
	a := newTestAppAt(t, config.Config{}, store)
	a.applyMixWeight(0, 2.5)
	a.mixWeightsSettled()

	cfg, err := store.Load()
	require.NoError(t, err)
	require.NotNil(t, cfg.Mix)
	assert.InDelta(t, 2.5, cfg.Mix.Starred, 1e-9)

	b := newTestAppAt(t, cfg, store)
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
	require.NotNil(t, h.a.st.state.Resume)
	assert.True(t, h.a.st.state.Resume.Mix)
	assert.Empty(t, h.a.st.state.Resume.PlaylistID)

	changed, _ = h.a.resumeRecordLocked(h.state())
	assert.False(t, changed, "position changes are not worth a save")
}

func mixTestServer(t *testing.T) *fakeServer {
	t.Helper()
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "pl1", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"pl1": {
				{ID: "t1", Title: "One"},
			},
		},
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
	picks := a.mixGen.Generate(mix.DefaultWeights(), "", nil, 0, 1)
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

// scanHarness is a connected session whose first scan has finished, with both
// of the playlist's tracks in the index and on show in the table.
type scanHarness struct {
	a      *App
	s      *fakeServer
	client *navidrome.Client
	gen    int
}

func newScanHarness(t *testing.T) *scanHarness {
	t.Helper()
	tracks := []navidrome.Track{
		{ID: "t1", Title: "One", TrackNum: 4, CoverArt: "cv-1", AlbumID: "al-1", Rating: 2},
		{ID: "t2", Title: "Two", Rating: 3, Starred: "2020-01-01T00:00:00Z", PlayCount: 1},
	}
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "pl1", Name: "Alpha"},
		},
		map[string][]navidrome.Track{"pl1": tracks},
	)
	s.mu.Lock()
	s.librarySongs = tracks
	s.mu.Unlock()
	a := newTestApp(t, config.Config{})
	a.connect(s.URL(), "alice", "")
	waitFor(t, "library", func() bool { return librarySize(a) == 2 })
	waitFor(t, "tracks", func() bool { return stateOf(a, func(st *state) bool { return len(st.tracks) == 2 }) })
	a.mu.Lock()
	defer a.mu.Unlock()
	return &scanHarness{a: a, s: s, client: a.st.client, gen: a.st.gen}
}

func (h *scanHarness) serve(songs ...navidrome.Track) {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	h.s.librarySongs = songs
}

func (h *scanHarness) scan() {
	h.a.refreshLibrary(h.a.ctx, h.client, h.gen)
}

// startScan runs a scan up to its blocked server response.
func (h *scanHarness) startScan(t *testing.T) (release chan<- []navidrome.Track, done <-chan struct{}) {
	t.Helper()
	gate := h.s.queueLibraryResponse()
	before := h.s.libraryRequests.Load()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		h.scan()
	}()
	waitFor(t, "scan request", func() bool { return h.s.libraryRequests.Load() == before+1 })
	return gate, finished
}

func (h *scanHarness) meta() navidrome.Track {
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	return h.a.metaByID["t1"]
}

func (h *scanHarness) editRating(value int) {
	h.a.editTableRow(h.meta(), h.gen, editRating, value)
}

// generatorHasFourStars reports whether the generator has t1 at four stars, by
// excluding that rating and seeing whether t1 is still picked.
func (h *scanHarness) generatorHasFourStars() bool {
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	w := mix.DefaultWeights()
	w.Rated[3] = 0
	for _, pick := range h.a.mixGen.Generate(w, "", nil, 0, 2) {
		if pick.ID == "t1" {
			return false
		}
	}
	return true
}

func TestLibraryScanRefreshesKnownTracks(t *testing.T) {
	h := newScanHarness(t)
	h.serve(
		navidrome.Track{ID: "t1", Title: "One", TrackNum: 4, Rating: 5, Starred: "2024-01-01T00:00:00Z", PlayCount: 9},
		navidrome.Track{ID: "t2", Title: "Two"},
	)
	h.scan()

	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	mixRow := h.a.mixTrackLocked(player.Track{ID: "t1"})
	assert.Equal(t, 5, mixRow.Rating)
	assert.True(t, mixRow.IsStarred())
	assert.EqualValues(t, 9, mixRow.PlayCount)

	unset := h.a.metaByID["t2"]
	assert.Zero(t, unset.Rating, "a rating cleared elsewhere")
	assert.False(t, unset.IsStarred(), "a love cleared elsewhere")
	assert.Zero(t, unset.PlayCount)

	assert.Equal(t, 5, h.a.st.tracks[0].Rating, "the playlist's table follows")
	assert.Zero(t, h.a.st.tracks[1].Rating)
}

func TestLibraryScanKeepsFieldsItDoesNotReturn(t *testing.T) {
	h := newScanHarness(t)
	h.serve(navidrome.Track{ID: "t1", Rating: 1})
	h.scan()

	got := h.meta()
	assert.Equal(t, 1, got.Rating)
	assert.Equal(t, "One", got.Title)
	assert.Equal(t, 4, got.TrackNum)
	assert.Equal(t, "cv-1", got.CoverArt)
	assert.Equal(t, "al-1", got.AlbumID)
}

func TestLibraryScanReplacesDescriptiveFieldsItReturns(t *testing.T) {
	h := newScanHarness(t)
	h.serve(navidrome.Track{ID: "t1", Title: "Renamed", CoverArt: "cv-2"})
	h.scan()

	got := h.meta()
	assert.Equal(t, "Renamed", got.Title)
	assert.Equal(t, "cv-2", got.CoverArt)
}

func TestLibraryScanLeavesUnknownTracksOutOfTheIndex(t *testing.T) {
	h := newScanHarness(t)
	h.serve(navidrome.Track{ID: "t1"}, navidrome.Track{ID: "t2"}, navidrome.Track{ID: "t3"})
	h.scan()

	assert.Equal(t, 3, librarySize(h.a))
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	assert.NotContains(t, h.a.metaByID, "t3", "the index only grows with what the session uses")
}

func TestLibraryScanKeepsEditInFlight(t *testing.T) {
	tests := []struct {
		name     string
		accepted bool
		want     int
	}{
		{"accepted", true, 4},
		{"rejected", false, 2},
	}
	for _, tt := range tests {
		t.Run(
			tt.name,
			func(t *testing.T) {
				h := newScanHarness(t)
				gate := h.s.queueEditResponse()
				h.editRating(4)
				waitFor(t, "edit parked", func() bool { return h.s.ratingRequests.Load() == 1 })

				h.serve(navidrome.Track{ID: "t1", Rating: 1, PlayCount: 7})
				h.scan()
				assert.Equal(t, 4, h.meta().Rating, "the optimistic value survives")
				assert.EqualValues(t, 7, h.meta().PlayCount, "other fields still refresh")

				gate <- tt.accepted
				waitFor(t, "edit settled", func() bool { return h.meta().Rating == tt.want })
				waitFor(
					t,
					"edit finished",
					func() bool {
						h.a.mu.Lock()
						defer h.a.mu.Unlock()
						return len(h.a.editInFlight) == 0
					},
				)
				assert.EqualValues(t, 7, h.meta().PlayCount)
			},
		)
	}
}

func TestLibraryScanKeepsLoveInFlight(t *testing.T) {
	h := newScanHarness(t)
	gate := h.s.queueEditResponse()
	h.a.editTableRow(h.meta(), h.gen, editStarred, 1)
	waitFor(t, "edit parked", func() bool { return h.s.starRequests.Load() == 1 })

	h.serve(navidrome.Track{ID: "t1", Rating: 1})
	h.scan()
	assert.True(t, h.meta().IsStarred(), "the optimistic value survives")
	assert.Equal(t, 1, h.meta().Rating, "the other field still refreshes")
	gate <- true
}

func TestLibraryScanDoesNotRevertEditMadeDuringIt(t *testing.T) {
	h := newScanHarness(t)
	release, done := h.startScan(t)

	h.editRating(4)
	waitFor(t, "edit accepted", func() bool { return len(h.s.editLogCopy()) == 1 })
	waitFor(
		t,
		"edit finished",
		func() bool {
			h.a.mu.Lock()
			defer h.a.mu.Unlock()
			return len(h.a.editInFlight) == 0
		},
	)

	release <- []navidrome.Track{
		{ID: "t1", Rating: 2},
		{ID: "t2", Rating: 3},
	}
	<-done
	assert.Equal(t, 4, h.meta().Rating)
	assert.True(t, h.generatorHasFourStars(), "nor in the generator's snapshot")

	// The next scan started after the edit, so it's the newer word.
	h.serve(navidrome.Track{ID: "t1", Rating: 1})
	h.scan()
	assert.Equal(t, 1, h.meta().Rating)
}

func TestLibraryScanDoesNotRevertEditFinishingDuringIt(t *testing.T) {
	h := newScanHarness(t)
	gate := h.s.queueEditResponse()
	h.editRating(4)
	waitFor(t, "edit parked", func() bool { return h.s.ratingRequests.Load() == 1 })
	release, done := h.startScan(t)

	gate <- true
	waitFor(
		t,
		"edit finished",
		func() bool {
			h.a.mu.Lock()
			defer h.a.mu.Unlock()
			return len(h.a.editInFlight) == 0
		},
	)

	release <- []navidrome.Track{
		{ID: "t1", Rating: 2},
		{ID: "t2", Rating: 3},
	}
	<-done
	assert.Equal(t, 4, h.meta().Rating)
}

func TestLibraryScanDroppedAcrossReconnect(t *testing.T) {
	h := newScanHarness(t)
	release, done := h.startScan(t)

	h.a.connect(h.s.URL(), "bob", "")
	waitFor(
		t,
		"new session",
		func() bool {
			return stateOf(h.a, func(st *state) bool { return st.gen == h.gen+1 && len(st.tracks) == 2 }) &&
				librarySize(h.a) == 2
		},
	)

	release <- []navidrome.Track{
		{ID: "t1", Rating: 5},
	}
	<-done
	assert.Equal(t, 2, h.meta().Rating)
	assert.Equal(t, 2, librarySize(h.a))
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
	a := newTestAppWithState(
		t,
		config.Config{},
		config.State{
			Resume: &config.Resume{ServerURL: s.URL(), Username: "alice", Mix: true},
		},
		testStore(t),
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
	queue := []player.Track{
		{ID: "a"},
		{ID: "b"},
		{ID: "c"},
		{ID: "d"},
		{ID: "e"},
		{ID: "f"},
	}
	run := []player.Track{
		{ID: "x"},
		{ID: "y"},
		{ID: "z"},
	}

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
			name: "a drained run stays where it played",
			ps: player.State{
				Queue:          queue,
				Index:          3,
				Playing:        true,
				PlayNextPos:    -1,
				PlayNextPlayed: map[int][]player.Track{2: run[:2]},
			},
			previous: []string{"x", "y", "c"},
			current:  "d",
			upcoming: []string{"e", "f"},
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
	queue := []player.Track{
		{ID: "a"},
		{ID: "b"},
		{ID: "c"},
		{ID: "d"},
	}
	newMixQueue(
		player.State{
			Queue:   queue,
			Index:   1,
			Playing: true,
			PlayNext: []player.Track{
				{ID: "x"},
				{ID: "y"},
			},
			PlayNextPos:    1,
			PlayNextActive: true,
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
							Queue: []player.Track{
								{ID: "a", Title: "A"},
								{ID: "b", Title: "B"},
								{ID: "c", Title: "C"},
							},
							Index:       1,
							Playing:     true,
							PlayNextPos: -1,
						}
						tc.mutate(s)
					},
				)
				a.snapshotState()
				a.ensureRowWidgets()
				a.ensureRowEditWidgets()
				a.layoutMix(headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp))
				if tc.wantShown {
					assert.Positive(t, a.w.mixList.Position.Count)
				} else {
					assert.Zero(t, a.w.mixList.Position.Count)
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

// liveMixApp puts a on the mix view with ps as the live mix's player state.
func liveMixApp(a *App, ps player.State) {
	a.selectMix()
	a.update(
		func(s *state) {
			s.conn = connOnline
			s.playMix = true
			s.playGen = s.gen
			s.ps = ps
		},
	)
	a.snapshotState()
	a.ensureRowWidgets()
	a.ensureRowEditWidgets()
}

func abcdeQueue(index int) player.State {
	return player.State{
		Queue: []player.Track{
			{
				ID:    "a",
				Title: "A",
			},
			{
				ID:    "b",
				Title: "B",
			},
			{
				ID:    "c",
				Title: "C",
			},
			{
				ID:    "d",
				Title: "D",
			},
			{
				ID:    "e",
				Title: "E",
			},
		},
		Index:       index,
		Playing:     true,
		PlayNextPos: -1,
	}
}

func TestMixRowsCarrySessionMetadata(t *testing.T) {
	a := newPlayNextApp(t)
	a.mu.Lock()
	a.indexSessionTracksLocked(
		[]navidrome.Track{
			{ID: "a", Title: "A", Album: "One", TrackNum: 2, PlayCount: 7, Rating: 3, Starred: "2026-01-01T00:00:00Z"},
			{ID: "b", Title: "B", Album: "Two", TrackNum: 4, PlayCount: 1, Rating: 5},
		},
	)
	a.mu.Unlock()
	liveMixApp(a, abcdeQueue(1))

	assert.Equal(t, []string{"a", "b", "c", "d", "e"}, trackIDs(a.snap.tracks))
	assert.Equal(t, 1, a.snap.mixPlayed)
	assert.Equal(t, 1, a.snap.mixCurrent)
	assert.Equal(t, 7, int(a.snap.tracks[0].PlayCount))
	assert.Equal(t, 3, a.snap.tracks[0].Rating)
	assert.True(t, a.snap.tracks[0].IsStarred())
	assert.Equal(t, 2, a.snap.tracks[0].TrackNum)
	assert.Equal(t, 5, a.snap.tracks[1].Rating)
	assert.Equal(t, "C", a.snap.tracks[2].Title, "a track the index misses still shows what the player knows")
}

func TestMixHighlightsOnlyTheCurrentRow(t *testing.T) {
	a := newPlayNextApp(t)
	ps := abcdeQueue(1)
	ps.Queue[0].ID = "b" // the same track played earlier
	ps.Queue[3].ID = "b" // and is generated again
	liveMixApp(a, ps)

	var current []int
	for i := range a.snap.tracks {
		if a.rowIsCurrent(i) {
			current = append(current, i)
		}
	}
	assert.Equal(t, []int{1}, current)
}

func TestMixTableMatchesPlaylistTable(t *testing.T) {
	a := newPlayNextApp(t)
	goOnline(a)
	rowHeight := func() int {
		var ops op.Ops
		return a.layoutTrackRow(rigidSlotContext(&ops, windowWidthDp-sidebarWidthDp, windowHeightDp), 0).Size.Y
	}
	playlistRow := rowHeight()

	liveMixApp(a, abcdeQueue(2))
	assert.Equal(t, playlistRow, rowHeight())

	var ops op.Ops
	gtx := rigidSlotContext(&ops, windowWidthDp-sidebarWidthDp, windowHeightDp)
	gtx.Constraints.Max.Y = 1 << 20
	d := a.layoutMix(gtx)
	assert.Equal(t, 5, a.w.mixList.Position.Count, "every row is laid out")
	assert.Equal(t, windowWidthDp-sidebarWidthDp, d.Size.X, "as wide as the table it mirrors")
}

func TestMixRowClickPlaysTrackAndKeepsHistory(t *testing.T) {
	cases := []struct {
		name  string
		ps    func() player.State
		row   int
		queue []string
	}{
		{
			name:  "upcoming row skips what's between",
			ps:    func() player.State { return abcdeQueue(1) },
			row:   3,
			queue: []string{"a", "b", "d"},
		},
		{
			name:  "history row replays as the newest track",
			ps:    func() player.State { return abcdeQueue(2) },
			row:   0,
			queue: []string{"a", "b", "c", "a"},
		},
		{
			name:  "current row restarts without repeating it",
			ps:    func() player.State { return abcdeQueue(2) },
			row:   2,
			queue: []string{"a", "b", "c"},
		},
		{
			name: "play-next tracks that played stay in the history",
			ps: func() player.State {
				ps := abcdeQueue(1)
				ps.PlayNext = []player.Track{
					{ID: "x"},
					{ID: "y"},
				}
				ps.PlayNextPos = 1
				ps.PlayNextActive = true
				return ps
			},
			row:   2, // a, x, then the current y
			queue: []string{"a", "x", "y"},
		},
	}
	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				h := newMixHarness(t, numberedSongs(10)...)
				liveMixApp(h.a, tc.ps())

				h.a.playMixRow(&h.a.snap, tc.row)
				waitFor(t, "handover", func() bool { return h.state().Queue != nil })

				ps := h.state()
				assert.Equal(t, tc.queue, playerTrackIDs(ps.Queue))
				assert.Equal(t, len(tc.queue)-1, ps.Index, "plays the clicked track")
				h.a.mu.Lock()
				defer h.a.mu.Unlock()
				assert.True(t, h.a.st.playMix, "still a mix")
				assert.Empty(t, h.a.st.playPlaylist)
			},
		)
	}
}

func TestMixRowClickKeepsDrainedRunInTheHistory(t *testing.T) {
	h := newMixHarness(t, numberedSongs(10)...)
	ps := abcdeQueue(2)
	ps.PlayNextPlayed = map[int][]player.Track{
		1: {
			{ID: "x"},
		},
	}
	liveMixApp(h.a, ps)

	h.a.playMixRow(&h.a.snap, len(h.a.snap.tracks)-1)
	waitFor(t, "handover", func() bool { return h.state().Queue != nil })

	assert.Equal(t, []string{"a", "x", "b", "c", "e"}, playerTrackIDs(h.state().Queue))
}

func TestMixRefillsAfterRowClick(t *testing.T) {
	h := newMixHarness(t, numberedSongs(10)...)
	liveMixApp(h.a, abcdeQueue(1))
	h.a.playMixRow(&h.a.snap, 4)
	waitFor(t, "handover", func() bool { return h.state().Queue != nil })
	waitFor(
		t,
		"handover committed",
		func() bool { return stateOf(h.a, func(s *state) bool { return !s.resolving }) },
	)

	h.a.refillMix()

	ps := h.state()
	assert.Equal(t, []string{"a", "b", "e"}, playerTrackIDs(ps.Queue[:3]))
	assert.Len(t, ps.Queue, 3+mixLookahead)
}

// mixTableTarget hovers down column x until a row reports hover, and returns
// where.
func mixTableTarget(t *testing.T, et *eventTest, hovered func() bool, x float32) f32.Point {
	t.Helper()
	for y := float32(0); y < windowHeightDp; y += 4 {
		p := f32.Pt(x, y)
		et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p})
		et.frame()
		if hovered() {
			return p
		}
	}
	require.FailNow(t, "row is not on screen")
	return f32.Point{}
}

// mixRowControl hovers along the row found by mixTableTarget until a control
// reports hover, and returns where.
func mixRowControl(t *testing.T, et *eventTest, row f32.Point, hovered func() bool) f32.Point {
	t.Helper()
	const rowTopToMiddle = 16 // mixTableTarget stops at the row's top edge
	for x := float32(windowWidthDp - 1); x > sidebarWidthDp; x -= 2 {
		p := f32.Pt(x, row.Y+rowTopToMiddle)
		et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p})
		et.frame()
		if hovered() {
			return p
		}
	}
	require.FailNow(t, "control is not on screen")
	return f32.Point{}
}

func clickAt(et *eventTest, p f32.Point) {
	et.r.Queue(
		pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p},
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p},
	)
	et.frame()
}

func TestMixRowClickActsOnTheRowItLandedOn(t *testing.T) {
	h := newMixHarness(t, numberedSongs(10)...)
	liveMixApp(h.a, abcdeQueue(1))
	et := newEventTest(t, h.a)
	et.frame()
	p := mixTableTarget(t, et, func() bool { return h.a.w.trackRows[3].Hovered() }, sidebarWidthDp+80)

	// The track ends between the frame the user saw and the one delivering the
	// click, moving every row up by one.
	h.a.update(func(s *state) { s.ps.Index = 2 })
	clickAt(et, p)

	waitFor(t, "handover", func() bool { return h.state().Queue != nil })
	assert.Equal(t, []string{"a", "b", "d"}, playerTrackIDs(h.state().Queue), "the row under the pointer was d")
}

func TestMixRowEditsStayConsistent(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	var plays atomic.Int32
	a.playQueue = func(*player.Player, []player.Track, int) error { plays.Add(1); return nil }
	liveMixApp(
		a,
		player.State{
			Queue: []player.Track{
				{ID: "t1", Title: "One"},
				{ID: "t2", Title: "Two"},
			},
			Index:       1,
			Playing:     true,
			PlayNextPos: -1,
		},
	)
	et := newEventTest(t, a)
	et.frame()
	et.frame()

	// A rating from the history row reaches the index, the row and the server.
	clickAt(
		et,
		mixRowControl(
			t,
			et,
			mixTableTarget(t, et, func() bool { return a.w.trackRows[0].Hovered() }, sidebarWidthDp+80),
			func() bool { return a.w.rowStarsBtns[0][3].Hovered() },
		),
	)
	waitFor(t, "rating sent", func() bool { return s.ratingRequests.Load() == 1 })
	a.snapshotState()
	assert.Equal(t, 4, a.snap.tracks[0].Rating, "row shows the edit")
	meta, _ := editRatingOf(a)
	assert.Equal(t, 4, meta, "index holds the edit")
	assert.Zero(t, plays.Load(), "an edit never plays the row")

	// The transport bar's edit of the current track shows on its row too.
	a.editCurrentTrack(editRating, 2)
	a.snapshotState()
	assert.Equal(t, 2, a.snap.tracks[1].Rating)
	assert.Equal(t, 2, a.snap.curMeta.Rating)

	// A rejected row edit rolls back on the row as well.
	waitFor(t, "second rating sent", func() bool { return s.ratingRequests.Load() == 2 })
	s.setFailRating(true)
	a.editTableRow(a.snap.tracks[0], a.snap.gen, editRating, 1)
	a.snapshotState()
	require.Equal(t, 1, a.snap.tracks[0].Rating, "optimistic")
	waitFor(
		t,
		"rollback",
		func() bool {
			a.snapshotState()
			return a.snap.tracks[0].Rating == 4
		},
	)
}

func TestMixRowQueueButtonQueuesWithoutPlaying(t *testing.T) {
	h := newMixHarness(t, numberedSongs(10)...)
	var queued atomic.Value
	h.a.playNextHandover = func(_ *player.Player, tracks []player.Track) error {
		queued.Store(playerTrackIDs(tracks))
		return nil
	}
	liveMixApp(h.a, abcdeQueue(1))
	et := newEventTest(t, h.a)
	et.frame()
	clickAt(
		et,
		mixRowControl(
			t,
			et,
			mixTableTarget(t, et, func() bool { return h.a.w.trackRows[3].Hovered() }, sidebarWidthDp+80),
			func() bool { return h.a.w.rowQueueBtns[3].Hovered() },
		),
	)
	waitFor(t, "queued", func() bool { return queued.Load() != nil })
	assert.Equal(t, []string{"d"}, queued.Load())
	assert.Nil(t, h.state().Queue, "the row didn't play")
}
