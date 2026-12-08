package ui

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// cueSink records the cued-restore handovers a test's cueQueue seam sees.
type cueSink struct {
	mu   sync.Mutex
	cues []cueRec
}

type cueRec struct {
	ids   []string
	index int
	pos   float64
}

func (c *cueSink) install(a *App) {
	a.cueQueue = func(p *player.Player, queue []player.Track, index int, pos float64) error {
		c.mu.Lock()
		ids := make([]string, len(queue))
		for i, t := range queue {
			ids[i] = t.ID
		}
		c.cues = append(c.cues, cueRec{ids: ids, index: index, pos: pos})
		c.mu.Unlock()
		return nil
	}
}

func (c *cueSink) recorded() []cueRec {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]cueRec(nil), c.cues...)
}

// resumeApp builds an app whose saved state holds a resume record for the
// given account.
func resumeApp(t *testing.T, serverURL, username, playlistID string, index int, trackID string, pos float64) *App {
	t.Helper()
	return newTestAppWithState(
		t,
		config.Config{},
		config.State{
			Volume: 50,
			Resume: &config.Resume{
				ServerURL:    serverURL,
				Username:     username,
				PlaylistID:   playlistID,
				TrackIndex:   index,
				TrackID:      trackID,
				PositionSecs: pos,
			},
		},
		testStore(t),
	)
}

func TestResumeCuesSavedTrackAtSavedPosition(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "b", Name: "Beta"},
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
				{ID: "t2", Title: "Two"},
				{ID: "t3", Title: "Three"},
			},
		},
	)

	var sink cueSink
	a := resumeApp(t, s.URL(), "alice", "a", 1, "t2", 42)
	sink.install(a)

	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"resume playlist selected and cued",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.selectedID == "a" &&
						s.playPlaylist == "a" &&
						equalStrings(trackIDs(s.tracks), []string{"t1", "t2", "t3"})
				},
			) && len(sink.recorded()) == 1
		},
	)
	assert.Equal(
		t,
		cueRec{
			ids:   []string{"t1", "t2", "t3"},
			index: 1,
			pos:   42,
		},
		sink.recorded()[0],
		"cue",
	)
	assert.True(
		t,
		stateOf(
			a,
			func(s *state) bool {
				return s.playGen == s.gen && a.resumePending == nil
			},
		),
		"cued queue must belong to the live session and consume the pending record",
	)
	// Nothing may have been asked to start playing: the cue path never
	// touches playQueue.
	assert.False(
		t,
		stateOf(a, func(s *state) bool { return s.resolving }),
		"cued restore must not show the play spinner",
	)
}

func TestResumeMismatchedTrackResetsToPlaylistStart(t *testing.T) {
	// A server-side reorder moved the saved song; resuming a different song at
	// the stale position would be wrong.
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			// t2 has moved; index 1 now holds t4.
			"a": {
				{ID: "t1", Title: "One"},
				{ID: "t4", Title: "Four"},
				{ID: "t2", Title: "Two"},
			},
		},
	)

	var sink cueSink
	a := resumeApp(t, s.URL(), "alice", "a", 1, "t2", 42)
	sink.install(a)

	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"resume playlist selected",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.selectedID == "a" && equalStrings(trackIDs(s.tracks), []string{"t1", "t4", "t2"})
				},
			) && len(sink.recorded()) == 1
		},
	)
	rec := sink.recorded()[0]
	assert.Zero(t, rec.index, "cue index must reset to the playlist start")
	assert.Zero(t, rec.pos, "cue position must reset to the playlist start")
}

func TestResumeVanishedPlaylistRestoresNothing(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
			},
		},
	)

	var sink cueSink
	a := resumeApp(t, s.URL(), "alice", "gone", 0, "t9", 42)
	sink.install(a)

	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"default selection",
		func() bool {
			return stateOf(a, func(s *state) bool { return s.selectedID == "a" && !s.tracksLoading })
		},
	)
	assert.Empty(t, sink.recorded(), "cue recorded for vanished playlist")
	assert.Nil(t, a.resumePending, "stale record for vanished playlist was not consumed")
}

func TestResumeScopedToAccount(t *testing.T) {
	// alice's session keeps bob's record for a later bob reconnect.
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
				{ID: "t2", Title: "Two"},
			},
		},
	)

	var sink cueSink
	a := resumeApp(t, s.URL(), "bob", "a", 1, "t2", 33)
	sink.install(a)

	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"alice's session loaded",
		func() bool {
			return stateOf(a, func(s *state) bool { return s.selectedID == "a" && !s.tracksLoading })
		},
	)
	require.Empty(t, sink.recorded(), "bob's record restored inside alice's session")
	require.NotNil(t, a.resumePending, "mismatched record was dropped instead of kept for bob")

	// Reconnect as bob: a fresh session whose record matches — but the
	// player still has no queue, so the restore proceeds.
	a.mu.Lock()
	a.settingsOpen = true
	a.mu.Unlock()
	a.connect(s.URL(), "bob", "")
	waitFor(
		t,
		"bob's session cued",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.gen == 2 && s.selectedID == "a" && s.playPlaylist == "a"
				},
			) && len(sink.recorded()) == 1
		},
	)
	rec := sink.recorded()[0]
	assert.Equal(t, 1, rec.index, "cue index after reconnect")
	assert.InDelta(t, 33, rec.pos, 1e-9, "cue position after reconnect")
}

func TestResumeSkippedWhenPlayerAlreadyHasQueue(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
				{ID: "t2", Title: "Two"},
			},
		},
	)

	var sink cueSink
	a := resumeApp(t, s.URL(), "alice", "a", 1, "t2", 42)
	sink.install(a)

	// The player already holds a queue from earlier this run.
	a.mu.Lock()
	a.st.ps.Queue = []player.Track{
		{ID: "t1"},
		{ID: "t2"},
	}
	a.st.ps.Index = 0
	a.mu.Unlock()

	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"session loaded without restore",
		func() bool {
			return stateOf(a, func(s *state) bool { return s.selectedID == "a" && !s.tracksLoading })
		},
	)
	assert.Empty(t, sink.recorded(), "re-cue over an existing queue")
}

func TestExplicitPlayConsumesPendingResume(t *testing.T) {
	// With the player still missing at startup, a stale cue must not pause over
	// the user's play once the player appears. ensuring=true keeps ensurePlayer a
	// no-op, so no real player is constructed.
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
				{ID: "t2", Title: "Two"},
			},
		},
	)

	var sink cueSink
	a := resumeApp(t, s.URL(), "alice", "a", 1, "t2", 42)
	sink.install(a)
	a.mu.Lock()
	a.st.playerReady = false
	a.st.player = nil
	a.ensuring = true // a player.New attempt is in flight
	a.mu.Unlock()

	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"resume playlist selected without a player",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.selectedID == "a" && !s.tracksLoading && !s.resolving
				},
			)
		},
	)
	require.Empty(t, sink.recorded(), "cued without a ready player")

	// The user acts while the player is still missing; then it appears and
	// ensurePlayer's success path re-checks the restore.
	a.playFrom(0)
	waitFor(
		t,
		"pending resume consumed by the explicit play",
		func() bool {
			return a.resumePending == nil
		},
	)
	a.cueResumeTry()
	time.Sleep(30 * time.Millisecond)
	assert.Empty(t, sink.recorded(), "stale cue fired after the user's play")
}

func TestResumeTickRecordsAndPersists(t *testing.T) {
	store := testStore(t)
	a := newTestAppAt(t, config.Config{}, store)
	a.resumeSaveInterval = 10 * time.Millisecond

	// A live session owning a queue from playlist "a".
	a.mu.Lock()
	a.st.gen = 1
	a.st.playGen = 1
	a.st.playPlaylist = "a"
	a.st.client = &navidrome.Client{}
	a.st.creds.ServerURL = "https://music.example.com"
	a.st.creds.Username = "alice"
	a.mu.Unlock()

	ps := player.State{
		Queue: []player.Track{
			{ID: "t1"},
			{ID: "t2"},
			{ID: "t3"},
		},
		Index:    1,
		Playing:  true,
		Position: 30,
	}
	a.resumeTick(ps)

	// A moved restore point flushes immediately.
	a.mu.Lock()
	r := a.st.state.Resume
	a.mu.Unlock()
	require.Equal(
		t,
		&config.Resume{
			ServerURL:    "https://music.example.com",
			Username:     "alice",
			PlaylistID:   "a",
			TrackIndex:   1,
			TrackID:      "t2",
			PositionSecs: 30,
		},
		r,
		"resume record",
	)
	cfg, err := store.LoadState()
	require.NoError(t, err)
	if assert.NotNil(t, cfg.Resume, "persisted resume") {
		assert.Equal(t, "t2", cfg.Resume.TrackID, "persisted resume track")
	}

	// A moving position is throttled, not immediate — but lands.
	ps.Position = 45
	a.resumeTick(ps)
	assert.InDelta(t, 45, a.st.state.Resume.PositionSecs, 1e-9, "in-memory record position")
	waitFor(
		t,
		"throttled position save",
		func() bool {
			cfg, err := store.LoadState()
			return err == nil && cfg.Resume != nil && cfg.Resume.PositionSecs == 45
		},
	)

	// An unchanged snapshot neither reschedules nor rewrites.
	a.resumeTick(ps)
	a.mu.Lock()
	pending := a.resumeSavePending
	a.mu.Unlock()
	assert.False(t, pending, "unchanged snapshot rescheduled the save timer")

	// Reaching the queue's end (idle at the last track, position 0) is a
	// legitimate restore point too.
	a.resumeTick(player.State{Queue: ps.Queue, Index: 2, Position: 0})
	waitFor(
		t,
		"end-of-queue record saved",
		func() bool {
			cfg, err := store.LoadState()
			return err == nil &&
				cfg.Resume != nil &&
				cfg.Resume.TrackIndex == 2 &&
				cfg.Resume.TrackID == "t3" &&
				cfg.Resume.PositionSecs == 0
		},
	)
}

func TestResumeTickRequiresOwnedQueueWithPlaylist(t *testing.T) {
	a := newTestApp(t, config.Config{})
	a.mu.Lock()
	a.st.gen = 1
	a.st.creds.ServerURL = "https://music.example.com"
	a.st.creds.Username = "alice"
	a.mu.Unlock()

	ps := player.State{
		Queue: []player.Track{
			{ID: "t1"},
		},
		Index:    0,
		Position: 10,
	}

	// No playlist identity.
	a.resumeTick(ps)
	assert.Nil(t, a.st.state.Resume, "recorded without a known playlist")

	// Stale session generation (queue resolved by an older client).
	a.mu.Lock()
	a.st.playPlaylist = "a"
	a.mu.Unlock()
	a.resumeTick(ps)
	assert.Nil(t, a.st.state.Resume, "recorded for a queue the live session did not resolve")

	// Live session: now it records.
	a.mu.Lock()
	a.st.playGen = 1
	a.st.client = &navidrome.Client{}
	a.mu.Unlock()
	a.resumeTick(ps)
	require.NotNil(t, a.st.state.Resume, "live-session queue was not recorded")
	assert.Equal(t, "t1", a.st.state.Resume.TrackID, "live-session queue was not recorded")

	// Out-of-range index (no track under the cursor) changes nothing.
	a.resumeTick(player.State{Queue: ps.Queue, Index: 5})
	assert.Zero(t, a.st.state.Resume.TrackIndex, "recorded an out-of-range index")
}

func TestFoldFinalResumeGuarded(t *testing.T) {
	// The player is a zero Player whose Snapshot is safe, so the fold must be a
	// guarded no-op on the empty queue.
	a := newTestApp(t, config.Config{})
	a.mu.Lock()
	a.st.playerReady = true
	a.mu.Unlock()

	a.mu.Lock()
	a.foldFinalResumeLocked(nil) // no player at all
	a.foldFinalResumeLocked(&player.Player{})
	a.mu.Unlock()

	assert.Nil(t, a.st.state.Resume, "fold recorded from an empty snapshot")
}

func TestPlayFromCommitsPlaylistIdentity(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
			{ID: "b", Name: "Beta"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
				{ID: "t2", Title: "Two"},
			},
			"b": {
				{ID: "t9", Title: "Nine"},
			},
		},
	)

	var played atomic.Bool
	a := newTestApp(t, config.Config{})
	a.playQueue = func(p *player.Player, queue []player.Track, index int) error {
		played.Store(true)
		return nil
	}

	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"alpha loaded",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.selectedID == "a" && equalStrings(trackIDs(s.tracks), []string{"t1", "t2"})
				},
			)
		},
	)

	a.playFrom(1)
	waitFor(t, "play committed", played.Load)
	waitFor(
		t,
		"playlist identity committed",
		func() bool {
			return stateOf(a, func(s *state) bool { return s.playPlaylist == "a" && s.playGen == s.gen })
		},
	)

	// Select another playlist: the queue (and the record) stay with "a".
	a.selectPlaylist(1)
	waitFor(
		t,
		"beta loaded",
		func() bool {
			return stateOf(a, func(s *state) bool { return s.selectedID == "b" && !s.tracksLoading })
		},
	)
	a.mu.Lock()
	a.st.gen = 1 // keep the session "live"; only the selection moved
	a.mu.Unlock()
	a.resumeTick(
		player.State{
			Queue: []player.Track{
				{ID: "t1"},
				{ID: "t2"},
			},
			Index:    1,
			Playing:  true,
			Position: 5,
		},
	)
	a.mu.Lock()
	r := a.st.state.Resume
	a.mu.Unlock()
	if assert.NotNil(t, r, "resume record") {
		assert.Equal(t, "a", r.PlaylistID, "resume record must keep the queue's origin")
	}
}

// resumeOwnedState installs a live session owning a playlist queue.
func resumeOwnedState(a *App) {
	a.mu.Lock()
	a.st.gen = 1
	a.st.playGen = 1
	a.st.playPlaylist = "a"
	a.st.client = &navidrome.Client{}
	a.st.creds.ServerURL = "https://music.example.com"
	a.st.creds.Username = "alice"
	a.mu.Unlock()
}

func TestResumeTickSkipsWhilePlayNextActive(t *testing.T) {
	// While a temporary track plays, Queue[Index] is not loaded and the source
	// cursor has not played.
	a := newTestAppAt(t, config.Config{}, testStore(t))
	resumeOwnedState(a)

	ps := player.State{
		Queue: []player.Track{
			{ID: "t1"},
			{ID: "t2"},
		},
		Index:    1, // the source cursor: never played during the run
		Position: 87,
		PlayNext: []player.Track{
			{ID: "x1", Title: "Temp"},
		},
		PlayNextPos: 0,
		Playing:     true,
	}
	ps.PlayNextActive = true
	a.resumeTick(ps)
	require.Nil(
		t,
		a.st.state.Resume,
		"recorded while a temporary track was current; the source cursor was never played",
	)

	// The run drains; the source resumes at its cursor and now records.
	ps.PlayNextActive = false
	ps.Position = 3
	a.resumeTick(ps)
	r := a.st.state.Resume
	require.NotNil(t, r, "record after drain")
	require.Equal(t, "t2", r.TrackID, "record after drain must be the source track")
	require.Equal(t, 1, r.TrackIndex, "record after drain must be at the source cursor")
}

func TestResumeTickSkipsStoppedMidRun(t *testing.T) {
	// Current()'s temp flag is gone after the stop, but the run is still armed
	// and the source cursor has still not played. PlayNextActive survives the
	// stop.
	a := newTestAppAt(t, config.Config{}, testStore(t))
	resumeOwnedState(a)

	ps := player.State{
		Queue: []player.Track{
			{ID: "t1"},
			{ID: "t2"},
		},
		Index:    1,
		Position: 5,
		PlayNext: []player.Track{
			{ID: "x1"},
		},
		// stopped: no Playing/Paused/Loading
	}
	ps.PlayNextActive = true
	a.resumeTick(ps)
	require.Nil(t, a.st.state.Resume, "recorded for a stop mid-run; the parked source track was never played")
}

func TestResumeRestoreSkipsPlayNextRun(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
				{ID: "t2", Title: "Two"},
			},
		},
	)

	var sink cueSink
	a := resumeApp(t, s.URL(), "alice", "a", 0, "t1", 0)
	sink.install(a)

	a.mu.Lock()
	a.st.creds.ServerURL = s.URL()
	a.st.creds.Username = "alice"
	a.st.ps = player.State{
		PlayNext: []player.Track{
			{ID: "x1"},
		},
		PlayNextPos:    0,
		PlayNextActive: true, // a run the user armed (stopped mid-play)
	}
	a.resumePending = &config.Resume{
		ServerURL: s.URL(), Username: "alice", PlaylistID: "a",
		TrackIndex: 0, TrackID: "t1",
	}
	a.mu.Unlock()

	a.mu.Lock()
	_, ok := a.resumeSelectionLocked(a.st.playlists)
	a.mu.Unlock()
	assert.False(t, ok, "resume selection offered a restore over an armed play-next run")

	a.cueResumeTry()
	time.Sleep(20 * time.Millisecond)
	assert.Empty(t, sink.recorded(), "a pending restore must never clobber a play-next run")
	a.mu.Lock()
	consumed := a.resumePending == nil
	a.mu.Unlock()
	assert.True(t, consumed, "the overruled pending record was not dropped")
}

// resumeReadyApp stages a pending restore whose preconditions all hold: the
// saved playlist is selected, its tracks are loaded and the player is idle.
func resumeReadyApp(t *testing.T) (*App, *cueSink) {
	t.Helper()
	a := newPlayNextApp(t)
	sink := &cueSink{}
	sink.install(a)
	a.mu.Lock()
	a.st.creds.ServerURL = "https://music.example.com"
	a.st.creds.Username = "alice"
	a.st.selectedID = "a"
	a.st.tracks = []navidrome.Track{
		{ID: "t1"},
		{ID: "t2"},
	}
	a.resumePending = &config.Resume{
		ServerURL: "https://music.example.com", Username: "alice", PlaylistID: "a",
		TrackIndex: 0, TrackID: "t1",
	}
	a.mu.Unlock()
	return a, sink
}

func TestResumeRestoreSkipsArmedPlayNextRun(t *testing.T) {
	a, sink := resumeReadyApp(t)
	a.playNextHandover = func(_ *player.Player, _ []player.Track) error { return nil }

	// Queued into the idle player: the run is armed, not yet active, and the
	// watcher has not reported it yet.
	a.applyPlayNext(pnAppend{
		tracks: []player.Track{
			{ID: "x1"},
		},
		gen:     1,
		playSeq: a.playSeq,
	})

	a.mu.Lock()
	_, ok := a.resumeSelectionLocked([]navidrome.Playlist{
		{ID: "a"},
	})
	a.mu.Unlock()
	assert.False(t, ok, "resume selection offered a restore over an armed play-next run")

	a.cueResumeTry()
	time.Sleep(20 * time.Millisecond)
	assert.Empty(t, sink.recorded(), "a pending restore cued over an armed play-next run")
}

func TestResumeCueInFlightYieldsToPlayNextRun(t *testing.T) {
	a, sink := resumeReadyApp(t)

	// The cue is dispatched, then an append consumes the pending record
	// before the cue reaches its handover.
	a.handoverMu.Lock()
	a.cueResumeTry()
	a.mu.Lock()
	a.resumePending = nil
	a.mu.Unlock()
	a.handoverMu.Unlock()

	time.Sleep(20 * time.Millisecond)
	assert.Empty(t, sink.recorded(), "an in-flight cue landed over a play-next run")
}

func TestSessionLeavesConfigFileUntouched(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1"},
				{ID: "t2"},
			},
		},
	)
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	configPath := filepath.Join(configHome, "gmusic", "config.yml")
	require.NoError(t, os.MkdirAll(filepath.Dir(configPath), 0o700))
	original := "# managed elsewhere\nserver_url: " + s.URL() + "\nusername: alice\npassword: pw-alice\n"
	require.NoError(t, os.WriteFile(configPath, []byte(original), 0o600))

	store, err := config.Open()
	require.NoError(t, err)
	cfg, err := store.Load()
	require.NoError(t, err)
	st, err := store.LoadState()
	require.NoError(t, err)
	a := newTestAppWithState(t, cfg, st, store)
	a.connect(cfg.ServerURL, cfg.Username, cfg.Password)
	waitFor(t, "online", func() bool { return stateOf(a, func(s *state) bool { return s.conn == connOnline }) })

	// Play from playlist "a", change the volume, then quit.
	a.mu.Lock()
	a.st.player, a.st.playerReady = nil, false
	a.st.playGen = a.st.gen
	a.st.playPlaylist = "a"
	a.mu.Unlock()
	a.resumeTick(player.State{
		Queue: []player.Track{
			{ID: "t1"},
			{ID: "t2"},
		},
		Index:    1,
		Playing:  true,
		Position: 30,
	})
	a.applyVolume(40)
	a.shutdown()

	b, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.Equal(t, original, string(b))

	next, err := config.Open()
	require.NoError(t, err)
	saved, err := next.LoadState()
	require.NoError(t, err)
	assert.InDelta(t, 40, saved.Volume, 0)
	require.NotNil(t, saved.Resume)
	assert.Equal(t, "t2", saved.Resume.TrackID)
	assert.InDelta(t, 30, saved.Resume.PositionSecs, 0)
}
