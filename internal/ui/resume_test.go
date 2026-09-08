package ui

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// resumeConfig builds a config with a resume record for the given account.
func resumeConfig(serverURL, username, playlistID string, index int, trackID string, pos float64) config.Config {
	return config.Config{
		Volume: 50,
		Resume: &config.Resume{
			ServerURL:    serverURL,
			Username:     username,
			PlaylistID:   playlistID,
			TrackIndex:   index,
			TrackID:      trackID,
			PositionSecs: pos,
		},
	}
}

// The full restore path: a config saved on account alice with playlist "a"
// paused on its second track at 42s must, after the startup connect, select
// that playlist (wherever it now sits in the sidebar) and hand the queue to
// the player cued at the saved index and position — without playing.
func TestResumeCuesSavedTrackAtSavedPosition(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "b", Name: "Beta"}, {ID: "a", Name: "Alpha"}},
		map[string][]navidrome.Track{
			"a": {{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}, {ID: "t3", Title: "Three"}},
		},
	)

	var sink cueSink
	a := newTestApp(t, resumeConfig(s.URL(), "alice", "a", 1, "t2", 42))
	sink.install(a)

	a.connect(s.URL(), "alice", "")
	waitFor(t, "resume playlist selected and cued", func() bool {
		return stateOf(a, func(s *state) bool {
			return s.selectedID == "a" && s.playPlaylist == "a" &&
				equalStrings(trackIDs(s.tracks), []string{"t1", "t2", "t3"})
		}) && len(sink.recorded()) == 1
	})
	rec := sink.recorded()[0]
	if !equalStrings(rec.ids, []string{"t1", "t2", "t3"}) || rec.index != 1 || rec.pos != 42 {
		t.Errorf("cue = %+v, want index 1 pos 42 of [t1 t2 t3]", rec)
	}
	if !stateOf(a, func(s *state) bool {
		return s.playGen == s.gen && a.resumePending == nil
	}) {
		t.Error("cued queue must belong to the live session and consume the pending record")
	}
	// Nothing may have been asked to start playing: the cue path never
	// touches playQueue.
	if stateOf(a, func(s *state) bool { return s.resolving }) {
		t.Error("cued restore must not show the play spinner")
	}
}

// A server-side reorder that moved the saved song away from its saved index
// must reset the restore to the playlist start — never resume a different
// song at the stale position.
func TestResumeMismatchedTrackResetsToPlaylistStart(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "a", Name: "Alpha"}},
		map[string][]navidrome.Track{
			// t2 has moved; index 1 now holds t4.
			"a": {{ID: "t1", Title: "One"}, {ID: "t4", Title: "Four"}, {ID: "t2", Title: "Two"}},
		},
	)

	var sink cueSink
	a := newTestApp(t, resumeConfig(s.URL(), "alice", "a", 1, "t2", 42))
	sink.install(a)

	a.connect(s.URL(), "alice", "")
	waitFor(t, "resume playlist selected", func() bool {
		return stateOf(a, func(s *state) bool {
			return s.selectedID == "a" && equalStrings(trackIDs(s.tracks), []string{"t1", "t4", "t2"})
		}) && len(sink.recorded()) == 1
	})
	rec := sink.recorded()[0]
	if rec.index != 0 || rec.pos != 0 {
		t.Errorf("cue = index %d pos %v, want reset to index 0 pos 0", rec.index, rec.pos)
	}
}

// A record whose playlist no longer exists restores nothing: the session
// starts on the first playlist and the stale record is dropped.
func TestResumeVanishedPlaylistRestoresNothing(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "a", Name: "Alpha"}},
		map[string][]navidrome.Track{"a": {{ID: "t1", Title: "One"}}},
	)

	var sink cueSink
	a := newTestApp(t, resumeConfig(s.URL(), "alice", "gone", 0, "t9", 42))
	sink.install(a)

	a.connect(s.URL(), "alice", "")
	waitFor(t, "default selection", func() bool {
		return stateOf(a, func(s *state) bool { return s.selectedID == "a" && !s.tracksLoading })
	})
	if cues := sink.recorded(); len(cues) != 0 {
		t.Errorf("cue recorded for vanished playlist: %+v", cues)
	}
	if a.resumePending != nil {
		t.Error("stale record for vanished playlist was not consumed")
	}
}

// The record is scoped to its account: a record saved for bob must do
// nothing in alice's session (which keeps it for a later bob reconnect),
// and bob's reconnect must then restore it.
func TestResumeScopedToAccount(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "a", Name: "Alpha"}},
		map[string][]navidrome.Track{"a": {{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}}},
	)

	var sink cueSink
	a := newTestApp(t, resumeConfig(s.URL(), "bob", "a", 1, "t2", 33))
	sink.install(a)

	a.connect(s.URL(), "alice", "")
	waitFor(t, "alice's session loaded", func() bool {
		return stateOf(a, func(s *state) bool { return s.selectedID == "a" && !s.tracksLoading })
	})
	if cues := sink.recorded(); len(cues) != 0 {
		t.Fatalf("bob's record restored inside alice's session: %+v", cues)
	}
	if a.resumePending == nil {
		t.Fatal("mismatched record was dropped instead of kept for bob")
	}

	// Reconnect as bob: a fresh session whose record matches — but the
	// player still has no queue, so the restore proceeds.
	a.mu.Lock()
	a.settingsOpen = true
	a.mu.Unlock()
	a.connect(s.URL(), "bob", "")
	waitFor(t, "bob's session cued", func() bool {
		return stateOf(a, func(s *state) bool {
			return s.gen == 2 && s.selectedID == "a" && s.playPlaylist == "a"
		}) && len(sink.recorded()) == 1
	})
	rec := sink.recorded()[0]
	if rec.index != 1 || rec.pos != 33 {
		t.Errorf("cue after reconnect = index %d pos %v, want 1/33", rec.index, rec.pos)
	}
}

// A reconnect (or any later selection) must never re-cue over a queue the
// player already holds this run: running playback is left alone.
func TestResumeSkippedWhenPlayerAlreadyHasQueue(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "a", Name: "Alpha"}},
		map[string][]navidrome.Track{"a": {{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}}},
	)

	var sink cueSink
	a := newTestApp(t, resumeConfig(s.URL(), "alice", "a", 1, "t2", 42))
	sink.install(a)

	// The player already holds a queue from earlier this run.
	a.mu.Lock()
	a.st.ps.Queue = []player.Track{{ID: "t1"}, {ID: "t2"}}
	a.st.ps.Index = 0
	a.mu.Unlock()

	a.connect(s.URL(), "alice", "")
	waitFor(t, "session loaded without restore", func() bool {
		return stateOf(a, func(s *state) bool { return s.selectedID == "a" && !s.tracksLoading })
	})
	if cues := sink.recorded(); len(cues) != 0 {
		t.Errorf("re-cue over an existing queue: %+v", cues)
	}
}

// An explicit play must consume the pending restore: when the player is
// still missing at startup (slow mpv, installed-while-running), the stale
// cue must not fire once the player appears and pause over the user's
// intent. ensuring=true keeps ensurePlayer a no-op, so this test never
// constructs a real player.
func TestExplicitPlayConsumesPendingResume(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "a", Name: "Alpha"}},
		map[string][]navidrome.Track{"a": {{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}}},
	)

	var sink cueSink
	a := newTestApp(t, resumeConfig(s.URL(), "alice", "a", 1, "t2", 42))
	sink.install(a)
	a.mu.Lock()
	a.st.playerReady = false
	a.st.player = nil
	a.ensuring = true // a player.New attempt is in flight
	a.mu.Unlock()

	a.connect(s.URL(), "alice", "")
	waitFor(t, "resume playlist selected without a player", func() bool {
		return stateOf(a, func(s *state) bool {
			return s.selectedID == "a" && !s.tracksLoading && !s.resolving
		})
	})
	if cues := sink.recorded(); len(cues) != 0 {
		t.Fatalf("cued without a ready player: %+v", cues)
	}

	// The user acts while the player is still missing; then it appears and
	// ensurePlayer's success path re-checks the restore.
	a.playFrom(0)
	waitFor(t, "pending resume consumed by the explicit play", func() bool {
		return a.resumePending == nil
	})
	a.cueResumeTry()
	time.Sleep(30 * time.Millisecond)
	if cues := sink.recorded(); len(cues) != 0 {
		t.Errorf("stale cue fired after the user's play: %+v", cues)
	}
}

func TestResumeTickRecordsAndPersists(t *testing.T) {
	dir := t.TempDir()
	a := newTestAppAt(t, config.Config{Volume: 50}, dir+"/config.json")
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
		Queue:    []player.Track{{ID: "t1"}, {ID: "t2"}, {ID: "t3"}},
		Index:    1,
		Playing:  true,
		Position: 30,
	}
	a.resumeTick(ps)

	// A moved restore point flushes immediately.
	a.mu.Lock()
	r := a.st.creds.Resume
	a.mu.Unlock()
	if r == nil || r.PlaylistID != "a" || r.TrackIndex != 1 || r.TrackID != "t2" || r.PositionSecs != 30 ||
		r.ServerURL != "https://music.example.com" || r.Username != "alice" {
		t.Fatalf("resume record = %+v, want playlist a / track 1 t2 / 30s for alice", r)
	}
	cfg, err := config.Load(dir + "/config.json")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Resume == nil || cfg.Resume.TrackID != "t2" {
		t.Errorf("persisted resume = %+v, want track t2", cfg.Resume)
	}

	// A moving position is throttled, not immediate — but lands.
	ps.Position = 45
	a.resumeTick(ps)
	if a.st.creds.Resume.PositionSecs != 45 {
		t.Errorf("in-memory record position = %v, want 45", a.st.creds.Resume.PositionSecs)
	}
	waitFor(t, "throttled position save", func() bool {
		cfg, err := config.Load(dir + "/config.json")
		return err == nil && cfg.Resume != nil && cfg.Resume.PositionSecs == 45
	})

	// An unchanged snapshot neither reschedules nor rewrites.
	a.resumeTick(ps)
	a.mu.Lock()
	pending := a.resumeSavePending
	a.mu.Unlock()
	if pending {
		t.Error("unchanged snapshot rescheduled the save timer")
	}

	// Reaching the queue's end (idle at the last track, position 0) is a
	// legitimate restore point too.
	a.resumeTick(player.State{Queue: ps.Queue, Index: 2, Position: 0})
	waitFor(t, "end-of-queue record saved", func() bool {
		cfg, err := config.Load(dir + "/config.json")
		return err == nil && cfg.Resume != nil &&
			cfg.Resume.TrackIndex == 2 && cfg.Resume.TrackID == "t3" && cfg.Resume.PositionSecs == 0
	})
}

// Recording must stay silent for queues without a live-session identity,
// without a known playlist, or without a track under the cursor.
func TestResumeTickRequiresOwnedQueueWithPlaylist(t *testing.T) {
	a := newTestApp(t, config.Config{})
	a.mu.Lock()
	a.st.gen = 1
	a.st.creds.ServerURL = "https://music.example.com"
	a.st.creds.Username = "alice"
	a.mu.Unlock()

	ps := player.State{Queue: []player.Track{{ID: "t1"}}, Index: 0, Position: 10}

	// No playlist identity.
	a.resumeTick(ps)
	if a.st.creds.Resume != nil {
		t.Error("recorded without a known playlist")
	}

	// Stale session generation (queue resolved by an older client).
	a.mu.Lock()
	a.st.playPlaylist = "a"
	a.mu.Unlock()
	a.resumeTick(ps)
	if a.st.creds.Resume != nil {
		t.Error("recorded for a queue the live session did not resolve")
	}

	// Live session: now it records.
	a.mu.Lock()
	a.st.playGen = 1
	a.st.client = &navidrome.Client{}
	a.mu.Unlock()
	a.resumeTick(ps)
	if a.st.creds.Resume == nil || a.st.creds.Resume.TrackID != "t1" {
		t.Error("live-session queue was not recorded")
	}

	// Out-of-range index (no track under the cursor) changes nothing.
	a.resumeTick(player.State{Queue: ps.Queue, Index: 5})
	if a.st.creds.Resume.TrackIndex != 0 {
		t.Error("recorded an out-of-range index")
	}
}

// shutdown's final flush path: the freshest player snapshot is folded into
// the record. The player seam here is a zero Player (its zero Snapshot is
// safe), so the fold must be a guarded no-op on the empty queue — and must
// never panic.
func TestFoldFinalResumeGuarded(t *testing.T) {
	a := newTestApp(t, config.Config{})
	a.mu.Lock()
	a.st.playerReady = true
	a.mu.Unlock()

	a.mu.Lock()
	a.foldFinalResumeLocked(nil) // no player at all
	a.foldFinalResumeLocked(&player.Player{})
	a.mu.Unlock()

	if a.st.creds.Resume != nil {
		t.Error("fold recorded from an empty snapshot")
	}
}

// playFrom gives the resume record its playlist identity: after a committed
// transport play, recording keys off the playlist the queue came from — not
// off whatever the sidebar currently shows.
func TestPlayFromCommitsPlaylistIdentity(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "a", Name: "Alpha"}, {ID: "b", Name: "Beta"}},
		map[string][]navidrome.Track{
			"a": {{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}},
			"b": {{ID: "t9", Title: "Nine"}},
		},
	)

	var played atomic.Bool
	a := newTestApp(t, config.Config{Volume: 50})
	a.playQueue = func(p *player.Player, queue []player.Track, index int) error {
		played.Store(true)
		return nil
	}

	a.connect(s.URL(), "alice", "")
	waitFor(t, "alpha loaded", func() bool {
		return stateOf(a, func(s *state) bool {
			return s.selectedID == "a" && equalStrings(trackIDs(s.tracks), []string{"t1", "t2"})
		})
	})

	a.playFrom(1)
	waitFor(t, "play committed", played.Load)
	waitFor(t, "playlist identity committed", func() bool {
		return stateOf(a, func(s *state) bool { return s.playPlaylist == "a" && s.playGen == s.gen })
	})

	// Select another playlist: the queue (and the record) stay with "a".
	a.selectPlaylist(1)
	waitFor(t, "beta loaded", func() bool {
		return stateOf(a, func(s *state) bool { return s.selectedID == "b" && !s.tracksLoading })
	})
	a.mu.Lock()
	a.st.gen = 1 // keep the session "live"; only the selection moved
	a.mu.Unlock()
	a.resumeTick(player.State{
		Queue:    []player.Track{{ID: "t1"}, {ID: "t2"}},
		Index:    1,
		Playing:  true,
		Position: 5,
	})
	a.mu.Lock()
	r := a.st.creds.Resume
	a.mu.Unlock()
	if r == nil || r.PlaylistID != "a" {
		t.Errorf("resume record = %+v, want playlist a (the queue's origin)", r)
	}
}
