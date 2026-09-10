// Playback event logging tests: the play tracker must report each play
// occurrence exactly once — and only once it genuinely plays (a cued,
// paused restore stays silent until resumed) — with pause/resume/stop
// transitions and failures logged once per occurrence and no more. The
// queue/browsing events (connect, playlists, play-next appends, the cued
// restore) are checked end to end through the fake server.
package ui

import (
	"context"
	"log/slog"
	"net/url"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// logCapture is a slog handler that records every log record's message,
// level and attributes so tests can assert on what the app logged.
type logCapture struct {
	mu      sync.Mutex
	records []capturedLog
}

type capturedLog struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	rec := capturedLog{level: r.Level, msg: r.Message, attrs: make(map[string]any)}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value.Any()
		return true
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, rec)
	return nil
}

func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

func (c *logCapture) snapshot() []capturedLog {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]capturedLog(nil), c.records...)
}

func (c *logCapture) count(msg string) int {
	n := 0
	for _, r := range c.snapshot() {
		if r.msg == msg {
			n++
		}
	}
	return n
}

func (c *logCapture) messages() []string {
	var out []string
	for _, r := range c.snapshot() {
		out = append(out, r.msg)
	}
	return out
}

func (c *logCapture) find(msg string) (capturedLog, bool) {
	for _, r := range c.snapshot() {
		if r.msg == msg {
			return r, true
		}
	}
	return capturedLog{}, false
}

func (c *logCapture) last(msg string) capturedLog {
	out := capturedLog{}
	for _, r := range c.snapshot() {
		if r.msg == msg {
			out = r
		}
	}
	return out
}

// newPlaylogApp builds a bare app logging into a capture handler: no
// session, no player. The tracker tests feed synthetic player snapshots
// straight into playlogTick, standing in for watchPlayer.
func newPlaylogApp(t *testing.T) (*App, *logCapture) {
	t.Helper()
	lc := &logCapture{}
	a := New(config.Config{}, filepath.Join(t.TempDir(), "config.json"), slog.New(lc))
	t.Cleanup(a.cancel)
	return a, lc
}

// playlogQueue is the fake source queue: one 300 s track.
func playlogQueue() []player.Track {
	return []player.Track{{ID: "t1", Title: "One", Artist: "Alpha", Duration: 300}}
}

// playingAt is a genuinely playing snapshot of the source queue's track.
func playingAt(seq uint64, pos float64) player.State {
	return player.State{Queue: playlogQueue(), Index: 0, Playing: true,
		Position: pos, Duration: 300, PlaySeq: seq}
}

// pausedAt is the same track loaded but paused (a user pause, or a cued
// restore that has not been resumed).
func pausedAt(seq uint64, pos float64) player.State {
	ps := playingAt(seq, pos)
	ps.Playing, ps.Paused = false, true
	return ps
}

// idleAfterStop is the snapshot Stop produces: the queue and cursor stay,
// nothing is loaded, and PlaySeq is untouched.
func idleAfterStop(seq uint64) player.State {
	return player.State{Queue: playlogQueue(), Index: 0, PlaySeq: seq}
}

// playlogPair is a two-track source queue.
func playlogPair() []player.Track {
	return []player.Track{
		{ID: "t1", Title: "One", Artist: "Alpha", Duration: 300},
		{ID: "t2", Title: "Two", Artist: "Beta", Duration: 300},
	}
}

func TestPlaylogLogsPlayOncePerOccurrence(t *testing.T) {
	a, lc := newPlaylogApp(t)

	a.playlogTick(playingAt(1, 1))
	a.playlogTick(playingAt(1, 2))
	a.playlogTick(playingAt(1, 3)) // repeated snapshots log nothing more

	assert.Equal(t, 1, lc.count("track playing"))
	rec, ok := lc.find("track playing")
	require.True(t, ok, "play not logged")
	assert.Equal(t, "t1", rec.attrs["track"])
	assert.Equal(t, "One", rec.attrs["title"])
	assert.Equal(t, "Alpha", rec.attrs["artist"])
	assert.Equal(t, false, rec.attrs["temp"])
	assert.EqualValues(t, 300, rec.attrs["duration_s"])
	assert.EqualValues(t, 0, rec.attrs["index"])
	assert.EqualValues(t, 1, rec.attrs["queue_len"])
	assert.Equal(t, slog.LevelInfo, rec.level)
	assert.Zero(t, lc.count("playback paused"))
	assert.Zero(t, lc.count("playback resumed"))
	assert.Zero(t, lc.count("playback stopped"))
}

func TestPlaylogLogsReplayAndNextAsNewOccurrences(t *testing.T) {
	a, lc := newPlaylogApp(t)

	// Replay of the same track, then the queue's second track: each load
	// that starts is its own play.
	first := playingAt(1, 1)
	first.Queue = playlogPair()
	a.playlogTick(first)
	a.playlogTick(player.State{Queue: playlogPair(), Index: 0, Playing: true,
		Position: 1, Duration: 300, PlaySeq: 2})
	a.playlogTick(player.State{Queue: playlogPair(), Index: 1, Playing: true,
		Position: 1, Duration: 300, PlaySeq: 3})

	assert.Equal(t, 3, lc.count("track playing"))
	rec := lc.last("track playing")
	assert.EqualValues(t, 1, rec.attrs["index"])
	assert.Equal(t, "t2", rec.attrs["track"])
}

func TestPlaylogCuedRestoreNotPlayedUntilResumed(t *testing.T) {
	a, lc := newPlaylogApp(t)

	// The startup restore cues the queue paused at the saved position.
	a.playlogTick(pausedAt(1, 42))
	a.playlogTick(pausedAt(1, 42))
	assert.Empty(t, lc.messages(), "a paused cue must not be reported played")

	// The user resumes: the log records the play (not a resume), once.
	a.playlogTick(playingAt(1, 43))
	assert.Equal(t, []string{"track playing"}, lc.messages())
	assert.Zero(t, lc.count("playback resumed"))
}

func TestPlaylogPauseResumeTransitions(t *testing.T) {
	a, lc := newPlaylogApp(t)

	a.playlogTick(playingAt(1, 1))
	a.playlogTick(pausedAt(1, 2))
	a.playlogTick(pausedAt(1, 2))  // repeated paused snapshots: no dup
	a.playlogTick(playingAt(1, 3)) // resume
	a.playlogTick(playingAt(1, 4)) // repeated playing snapshots: no dup

	assert.Equal(t, 1, lc.count("track playing"))
	assert.Equal(t, 1, lc.count("playback paused"))
	assert.Equal(t, 1, lc.count("playback resumed"))
	assert.Zero(t, lc.count("playback stopped"))

	// Pausing again after the resume is a fresh transition.
	a.playlogTick(pausedAt(1, 5))
	assert.Equal(t, 2, lc.count("playback paused"))
}

func TestPlaylogStopEndsActivityOnce(t *testing.T) {
	a, lc := newPlaylogApp(t)

	a.playlogTick(playingAt(1, 1))
	a.playlogTick(idleAfterStop(1))
	a.playlogTick(idleAfterStop(1)) // repeated idle snapshots: no dup

	assert.Equal(t, 1, lc.count("playback stopped"))
	rec, ok := lc.find("playback stopped")
	require.True(t, ok)
	assert.Equal(t, "t1", rec.attrs["track"])

	// Playback after the stop is a fresh, announced occurrence.
	a.playlogTick(playingAt(2, 1))
	assert.Equal(t, 2, lc.count("track playing"))
	assert.Equal(t, 1, lc.count("playback stopped"))
}

func TestPlaylogStopOfNeverPlayedTrackSilent(t *testing.T) {
	a, lc := newPlaylogApp(t)

	// A cued restore stopped before it ever played: nothing to report —
	// no play, no pause, no stop.
	a.playlogTick(pausedAt(1, 42))
	a.playlogTick(idleAfterStop(1))
	assert.Empty(t, lc.messages())
}

func TestPlaylogFailureLoggedOncePerOccurrence(t *testing.T) {
	a, lc := newPlaylogApp(t)

	a.playlogTick(playingAt(1, 1))
	failed := playingAt(1, 10)
	failed.Error = "playback failed: file missing on server"
	a.playlogTick(failed)
	a.playlogTick(failed) // repeat: no dup

	assert.Equal(t, 1, lc.count("playback failed"))
	rec, ok := lc.find("playback failed")
	require.True(t, ok)
	assert.Equal(t, "playback failed: file missing on server", rec.attrs["err"])
	assert.Equal(t, slog.LevelWarn, rec.level)

	// While the failure is on display, the player going idle adds no stop
	// line — the failure already tells the story. (A failure leaves
	// State.Error set even once mpv idles out.)
	idle := idleAfterStop(1)
	idle.Error = "playback failed: file missing on server"
	a.playlogTick(idle)
	assert.Zero(t, lc.count("playback stopped"))

	// The next occurrence gets a fresh chance to fail loudly.
	a.playlogTick(playingAt(2, 1))
	assert.Equal(t, 2, lc.count("track playing"))
	failed2 := playingAt(2, 5)
	failed2.Error = "playback failed: again"
	a.playlogTick(failed2)
	assert.Equal(t, 2, lc.count("playback failed"))
}

func TestPlaylogStaleErrorNotReattributed(t *testing.T) {
	a, lc := newPlaylogApp(t)

	// Track t1 fails after starting: one failure line.
	a.playlogTick(playingAt(1, 1))
	failed := playingAt(1, 5)
	failed.Error = "playback failed: file missing"
	a.playlogTick(failed)
	assert.Equal(t, 1, lc.count("playback failed"))

	// A new play starts while that failure is still on display (the player
	// keeps State.Error until a load succeeds): the stale error belongs to
	// the previous occurrence and must not be logged again.
	loading := playingAt(2, 0)
	loading.Loading, loading.Error = true, failed.Error
	a.playlogTick(loading)
	assert.Equal(t, 1, lc.count("playback failed"))

	// The new track loads cleanly and plays: still no new failure line.
	a.playlogTick(playingAt(2, 1))
	assert.Equal(t, 2, lc.count("track playing"))
	assert.Equal(t, 1, lc.count("playback failed"))

	// But its own genuine failure is reported.
	failed2 := playingAt(2, 9)
	failed2.Error = "playback failed: decode error"
	a.playlogTick(failed2)
	assert.Equal(t, 2, lc.count("playback failed"))
	assert.Equal(t, "playback failed: decode error", lc.last("playback failed").attrs["err"])
}

func TestPlaylogPlaylistAttrAndTempTrack(t *testing.T) {
	a, lc := newPlaylogApp(t)

	a.mu.Lock()
	a.st.playPlaylist = "pl-1"
	a.mu.Unlock()

	a.playlogTick(playingAt(1, 1))
	rec, ok := lc.find("track playing")
	require.True(t, ok)
	assert.Equal(t, "pl-1", rec.attrs["playlist"])

	// A temporary play-next track: flagged as temp, positioned within the
	// run, and carrying no playlist identity.
	a.playlogTick(player.State{
		Queue:          playlogQueue(),
		Index:          1,
		PlayNext:       []player.Track{{ID: "t9", Title: "Nine", Duration: 200}},
		PlayNextPos:    0,
		PlayNextActive: true,
		Playing:        true,
		Position:       1,
		PlaySeq:        2,
	})
	assert.Equal(t, 2, lc.count("track playing"))
	rec = lc.last("track playing")
	assert.Equal(t, "t9", rec.attrs["track"])
	assert.Equal(t, true, rec.attrs["temp"])
	assert.EqualValues(t, 0, rec.attrs["index"])
	assert.EqualValues(t, 1, rec.attrs["queue_len"])
	assert.NotContains(t, rec.attrs, "playlist")
}

// TestConnectAndBrowsingLogged checks the session-level events end to end:
// the successful connection (with the server reduced to its host — never
// credentials), the sidebar refresh and the playlist the browser opened.
func TestConnectAndBrowsingLogged(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "a", Name: "Alpha"}},
		map[string][]navidrome.Track{
			"a": {{ID: "t1", Title: "One", Duration: 300}},
		},
	)
	lc := &logCapture{}
	a := New(config.Config{}, filepath.Join(t.TempDir(), "config.json"), slog.New(lc))
	t.Cleanup(a.cancel)

	serverURL, err := url.Parse(s.URL())
	require.NoError(t, err)
	serverURL.User = url.UserPassword("alice", "secret")
	a.connect(serverURL.String(), "alice", "secret")
	waitFor(t, "connected with tracks loaded and browsing logged", func() bool {
		return stateOf(a, func(st *state) bool {
			return st.conn == connOnline &&
				equalStrings(trackIDs(st.tracks), []string{"t1"})
		}) && lc.count("playlist loaded") == 1
	})

	rec, ok := lc.find("connected to server")
	require.True(t, ok, "connection not logged")
	assert.Equal(t, hostForLog(s.URL()), rec.attrs["server"])
	assert.NotContains(t, rec.attrs["server"], "alice")
	assert.NotContains(t, rec.attrs["server"], "secret")

	assert.Equal(t, 1, lc.count("playlists loaded"))
	rec, ok = lc.find("playlist loaded")
	require.True(t, ok, "playlist load not logged")
	assert.Equal(t, "Alpha", rec.attrs["playlist"])
	assert.Equal(t, "a", rec.attrs["playlist_id"])
	assert.EqualValues(t, 1, rec.attrs["tracks"])
}

// TestRestorePositionLogged checks the cued startup restore logs the
// restored spot once the handover landed.
func TestRestorePositionLogged(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "a", Name: "Alpha"}},
		map[string][]navidrome.Track{
			"a": {{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}},
		},
	)
	lc := &logCapture{}
	a := New(config.Config{}, filepath.Join(t.TempDir(), "config.json"), slog.New(lc))
	t.Cleanup(a.cancel)
	a.cueQueue = func(_ *player.Player, _ []player.Track, _ int, _ float64) error {
		return nil
	}
	a.mu.Lock()
	a.st.creds = config.Config{ServerURL: s.URL(), Username: "alice"}
	a.resumePending = &config.Resume{
		ServerURL: s.URL(), Username: "alice",
		PlaylistID: "a", TrackIndex: 1, TrackID: "t2", PositionSecs: 42,
	}
	a.st.player = &player.Player{}
	a.st.playerReady = true
	a.st.client, _ = navidrome.New(s.URL(), "alice", "")
	a.st.gen = 1
	a.st.conn = connOnline
	a.st.playlists = []navidrome.Playlist{{ID: "a", Name: "Alpha"}}
	a.st.selectedID = "a"
	a.st.tracks = []navidrome.Track{{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}}
	a.mu.Unlock()

	a.cueResumeTry()
	waitFor(t, "restore logged", func() bool {
		return lc.count("restored saved playback position") == 1
	})
	rec, ok := lc.find("restored saved playback position")
	require.True(t, ok)
	assert.Equal(t, "a", rec.attrs["playlist"])
	assert.EqualValues(t, 1, rec.attrs["index"])
	assert.EqualValues(t, 42, rec.attrs["position_s"])
}

// TestQueueNextLogged checks the play-next append logs the queued track
// once the handover reached the player.
func TestQueueNextLogged(t *testing.T) {
	lc := &logCapture{}
	a := New(config.Config{}, filepath.Join(t.TempDir(), "config.json"), slog.New(lc))
	t.Cleanup(a.cancel)
	cl, err := navidrome.New("https://music.example.com", "alice", "")
	require.NoError(t, err)
	a.mu.Lock()
	a.st.player = &player.Player{}
	a.st.playerReady = true
	a.st.client = cl
	a.st.gen = 1
	a.mu.Unlock()
	a.snapshotState() // the frame's snapshot carries gen 1

	a.playNextHandover = func(_ *player.Player, _ []player.Track) error { return nil }

	a.queueTracksNext([]navidrome.Track{{ID: "t1", Title: "One"}}, 1)
	waitFor(t, "queue event logged", func() bool {
		return lc.count("track queued to play next") == 1
	})
	rec, ok := lc.find("track queued to play next")
	require.True(t, ok)
	assert.Equal(t, "t1", rec.attrs["track"])
	assert.Equal(t, "One", rec.attrs["title"])
}

func TestHostForLog(t *testing.T) {
	assert.Equal(t, "music.example.com:8443", hostForLog("https://user@music.example.com:8443/sub"))
	assert.Equal(t, "music.example.com", hostForLog("http://music.example.com"))
	assert.Equal(t, "", hostForLog("not a url"))
	assert.Equal(t, "", hostForLog("music.example.com"))
}
