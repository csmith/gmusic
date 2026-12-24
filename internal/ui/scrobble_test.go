package ui

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// scrobbleClock is a controllable clock for the scrobbler: tests advance it
// to model playback time exactly, independent of real scheduling speed.
type scrobbleClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *scrobbleClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *scrobbleClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// newScrobbleApp connects a test app to a fake server serving one playlist
// with two 300 s tracks, marks the player queue as belonging to the live
// session (as a playFrom handover would), and installs the controllable
// clock. Tests then feed player snapshots straight into scrobbleTick,
// standing in for watchPlayer.
func newScrobbleApp(t *testing.T) (*App, *fakeServer, *scrobbleClock) {
	t.Helper()
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One", Duration: 300, CoverArt: "cv-1"},
				{ID: "t2", Title: "Two", Duration: 300, CoverArt: "cv-2"},
			},
		},
	)
	a := newTestApp(t, config.Config{})
	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"connected with tracks loaded",
		func() bool {
			return stateOf(
				a,
				func(st *state) bool {
					return st.conn == connOnline && equalStrings(trackIDs(st.tracks), []string{"t1", "t2"})
				},
			)
		},
	)
	clk := &scrobbleClock{now: time.Now()}
	a.mu.Lock()
	a.st.playGen = a.st.gen
	a.scr.clock = clk.Now
	a.mu.Unlock()
	return a, s, clk
}

// scrobbleQueue is the fake player queue: two 300 s tracks.
func scrobbleQueue() []player.Track {
	return []player.Track{
		{ID: "t1", Title: "One", Duration: 300},
		{ID: "t2", Title: "Two", Duration: 300},
	}
}

// listen advances the clock by one second and feeds a playing snapshot at
// pos — the shape of one second of uninterrupted playback as the watcher
// would observe it — returning the accumulated listening time.
func listen(clk *scrobbleClock, a *App, seq uint64, index int, pos float64) float64 {
	clk.Advance(time.Second)
	a.scrobbleTick(
		player.State{
			Queue: scrobbleQueue(), Index: index, Playing: true,
			Position: pos, Duration: 300, PlaySeq: seq,
		},
	)
	return listenedOf(a)
}

// listenDur is listen with a custom mpv-reported duration.
func listenDur(clk *scrobbleClock, a *App, seq uint64, queue []player.Track, pos, duration float64) {
	clk.Advance(time.Second)
	a.scrobbleTick(
		player.State{
			Queue: queue, Index: 0, Playing: true,
			Position: pos, Duration: duration, PlaySeq: seq,
		},
	)
}

// listenUntil listens second by second until target seconds are credited
// (capped at 10 simulated minutes) and returns the position reached.
func listenUntil(clk *scrobbleClock, a *App, seq uint64, index int, pos, target float64) float64 {
	for i := 0; i < 600 && listenedOf(a) < target; i++ {
		pos++
		listen(clk, a, seq, index, pos)
	}
	return pos
}

func listenedOf(a *App) float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.scr.listened
}

func TestScrobbleRequestsUsePostedForm(t *testing.T) {
	// The fake server counts any non-POST or URL-query request and reads ids from
	// the body, so a regression to GET also fails the log assertions.
	a, s, clk := newScrobbleApp(t)

	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing posted", func() bool { return s.npRequests.Load() == 1 })
	listenUntil(clk, a, 1, 0, 1, 150)
	waitFor(t, "submission posted", func() bool { return s.subRequests.Load() == 1 })

	assert.Zero(
		t,
		s.badScrobbleReqs.Load(),
		"malformed scrobble requests (want POST, form-encoded auth+params, empty query)",
	)
	log := s.scrobbleLog()
	if assert.Len(t, log, 2, "want [now-playing t1, submission t1] read from the posted form") {
		assert.Equal(t, "t1", log[0].id)
		assert.True(t, log[1].submission)
	}
}

func TestScrobbleThresholdTable(t *testing.T) {
	cases := map[float64]float64{
		0:   0,  // unknown duration: nothing to listen for
		30:  15, // short track: half of it
		60:  30,
		240: 120,
		480: 240, // the four-minute cap kicks in
		600: 240, // min(300, 240) = 240
	}
	for dur, want := range cases {
		assert.InDelta(t, want, scrobbleThresholdSeconds(dur), 1e-9, "scrobbleThresholdSeconds(%v)", dur)
	}
}

func TestScrobbleNowPlayingOnStartThenSubmissionOnce(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	// The play occurrence begins with the loading snapshot, but nothing is
	// announced until the track actually plays.
	a.scrobbleTick(player.State{Queue: scrobbleQueue(), Index: 0, Loading: true, PlaySeq: 1})
	clk.Advance(5 * time.Second)
	a.scrobbleTick(player.State{Queue: scrobbleQueue(), Index: 0, Loading: true, PlaySeq: 1})
	time.Sleep(20 * time.Millisecond)
	require.Zero(t, s.npRequests.Load(), "now-playing sent for a merely loading track")

	// Playing starts: the first playing snapshot announces once.
	listen(clk, a, 1, 0, 1)
	waitFor(
		t,
		"now-playing sent on playback start",
		func() bool {
			return s.npRequests.Load() == 1
		},
	)

	// Playing on: at 150 s (50% of 300 s) the play is submitted once.
	listenUntil(clk, a, 1, 0, 1, 150)
	waitFor(
		t,
		"play submitted at threshold",
		func() bool {
			return s.subRequests.Load() == 1
		},
	)

	// More listening never resubmits the same play.
	for pos := 151.0; pos <= 160; pos++ {
		listen(clk, a, 1, 0, pos)
	}
	time.Sleep(20 * time.Millisecond)
	assert.EqualValues(t, 1, s.subRequests.Load(), "submissions after continued listening")
	assert.EqualValues(t, 1, s.npRequests.Load(), "now-playing after continued listening")

	log := s.scrobbleLog()
	assert.Equal(
		t,
		[]scrobbleRec{
			{id: "t1"},
			{id: "t1", submission: true},
		},
		log,
	)
}

func TestScrobblePauseResumeIsOnePlay(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing sent", func() bool { return s.npRequests.Load() == 1 })
	listenUntil(clk, a, 1, 0, 1, 60) // 60 s listened

	// Paused: the position is frozen; many snapshots over further wall
	// time must not change the credit or fire anything.
	for range 25 {
		clk.Advance(time.Second)
		a.scrobbleTick(
			player.State{
				Queue: scrobbleQueue(), Index: 0, Playing: true, Paused: true,
				Position: 60, Duration: 300, PlaySeq: 1,
			},
		)
	}
	assert.InDelta(t, 60.0, listenedOf(a), 1e-9, "listened after paused snapshots")
	assert.EqualValues(t, 1, s.npRequests.Load(), "now-playing across pause")
	assert.Zero(t, s.subRequests.Load(), "submissions across pause")

	// Resume: listening continues; no second now-playing, and the single
	// submission arrives at the threshold.
	listenUntil(clk, a, 1, 0, 60, 150)
	waitFor(
		t,
		"submission after resume",
		func() bool {
			return s.subRequests.Load() == 1
		},
	)
	time.Sleep(20 * time.Millisecond)
	assert.EqualValues(t, 1, s.npRequests.Load(), "now-playing after resume (resume is not a new play)")
}

func TestScrobbleNoAnnounceWhilePausedOnNewTrack(t *testing.T) {
	// Next while paused keeps the player paused on the new track, which has not
	// started playing yet.
	a, s, clk := newScrobbleApp(t)

	// Track 1 genuinely plays and is announced.
	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing for track 1", func() bool { return s.npRequests.Load() == 1 })

	// Next while paused: PlaySeq moves to 2 but the player stays paused at
	// position 0. Many paused snapshots over real wall time must not
	// announce the unplayed track.
	for range 10 {
		clk.Advance(time.Second)
		a.scrobbleTick(
			player.State{
				Queue: scrobbleQueue(), Index: 1, Playing: true, Paused: true,
				Position: 0, Duration: 300, PlaySeq: 2,
			},
		)
	}
	time.Sleep(20 * time.Millisecond)
	require.EqualValues(t, 1, s.npRequests.Load(), "now-playing while paused on track 2 (still only track 1's)")

	// Resume: track 2 actually starts playing now — announced exactly once.
	listen(clk, a, 2, 1, 1)
	waitFor(
		t,
		"now-playing for track 2 after resume",
		func() bool {
			return s.npRequests.Load() == 2
		},
	)
	time.Sleep(20 * time.Millisecond)
	assert.EqualValues(t, 2, s.npRequests.Load(), "now-playing after resume (no duplicate)")
	assert.Equal(t, scrobbleRec{id: "t2"}, s.scrobbleLog()[len(s.scrobbleLog())-1], "last scrobble")
}

func TestScrobbleAutoAdvanceWithCoalescedLoading(t *testing.T) {
	// Track 2's loading window is never observed, yet the PlaySeq change still
	// detects its start.
	a, s, clk := newScrobbleApp(t)

	// Track 1 plays for a while (no submission yet: 100 s < 150 s).
	listenUntil(clk, a, 1, 0, 0, 100)
	waitFor(t, "now-playing for track 1", func() bool { return s.npRequests.Load() == 1 })

	// Next observation: track 2 is already playing at 3 s. The Loading
	// window was coalesced away, but the new PlaySeq proves a new play
	// began: now-playing fires for track 2 and the credit restarts at
	// zero (the unobserved 3 s cannot be attributed).
	waitFor(
		t,
		"now-playing for track 2",
		func() bool {
			a.scrobbleTick(
				player.State{
					Queue: scrobbleQueue(), Index: 1, Playing: true,
					Position: 3, Duration: 300, PlaySeq: 2,
				},
			)
			return s.npRequests.Load() == 2
		},
	)
	assert.Zero(t, listenedOf(a), "listened after auto-advance (credit reset to the new track)")

	// Track 2 submits once its own threshold is reached.
	pos := listenUntil(clk, a, 2, 1, 3, 150)
	require.GreaterOrEqual(t, pos, 150.0, "stopped listening early")
	waitFor(t, "submission for track 2", func() bool { return s.subRequests.Load() == 1 })
	assert.Equal(t, scrobbleRec{id: "t2", submission: true}, s.scrobbleLog()[len(s.scrobbleLog())-1], "last scrobble")
}

func TestScrobbleIgnoresNewCursorBeforeItsLoad(t *testing.T) {
	a, s, clk := newScrobbleApp(t)
	queue := []player.Track{
		{ID: "long", Duration: 360},
		{ID: "short", Duration: 180},
	}
	tick := func(seq uint64, index int, pos float64) {
		clk.Advance(time.Second)
		a.scrobbleTick(
			player.State{
				Queue: queue, Index: index, Playing: true,
				Position: pos, Duration: float64(queue[index].Duration), PlaySeq: seq,
			},
		)
	}
	submitted := func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.scr.submitted
	}

	// 120 s is short of the long track's threshold but past the short one's.
	for pos := 0.0; pos <= 120; pos++ {
		tick(1, 0, pos)
	}
	require.InDelta(t, 120.0, listenedOf(a), 1e-9)

	// Next publishes the new cursor before the load bumps PlaySeq.
	tick(1, 1, 0)
	require.False(t, submitted(), "short track submitted with the long track's listening time")

	// Once loaded, the short track needs its own 90 s.
	for pos := 0.0; pos < 90; pos++ {
		tick(2, 1, pos)
	}
	require.False(t, submitted(), "short track submitted before its threshold")
	tick(2, 1, 90)
	require.True(t, submitted())

	waitFor(t, "short track submitted", func() bool { return s.subRequests.Load() == 1 })
	assert.Contains(t, s.scrobbleLog(), scrobbleRec{id: "short", submission: true})
}

func TestScrobbleReplaySameTrackIsNewPlay(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	// First play: announced and submitted.
	listen(clk, a, 1, 0, 1)
	waitFor(t, "first now-playing", func() bool { return s.npRequests.Load() == 1 })
	listenUntil(clk, a, 1, 0, 1, 150)
	waitFor(t, "first submission", func() bool { return s.subRequests.Load() == 1 })

	// The user replays the same row: a new play occurrence of the same
	// track. Now-playing fires again and the credit budget restarts.
	listen(clk, a, 2, 0, 0.5)
	waitFor(t, "now-playing for the replay", func() bool { return s.npRequests.Load() == 2 })
	assert.Zero(t, listenedOf(a), "listened after replay (previous credit discarded)")

	// A submitted first play does not block the replay's own submission.
	listenUntil(clk, a, 2, 0, 0.5, 150)
	waitFor(t, "second submission", func() bool { return s.subRequests.Load() == 2 })
}

func TestScrobbleSubmitsFirstPlaybackTime(t *testing.T) {
	a, s, clk := newScrobbleApp(t)
	a.mu.Lock()
	a.scr.retryDelay = 0 // tests need not wait out the production throttle
	a.mu.Unlock()
	millis := func() string { return strconv.FormatInt(clk.Now().UnixMilli(), 10) }

	// Neither loading nor sitting paused starts the play.
	a.scrobbleTick(player.State{Queue: scrobbleQueue(), Loading: true, PlaySeq: 1})
	clk.Advance(5 * time.Second)
	a.scrobbleTick(player.State{Queue: scrobbleQueue(), Playing: true, Paused: true, Duration: 300, PlaySeq: 1})

	listen(clk, a, 1, 0, 1)
	first := millis()
	listenUntil(clk, a, 1, 0, 1, 60)

	// A pause, then a seek back to the beginning, keep the original start.
	clk.Advance(time.Minute)
	a.scrobbleTick(
		player.State{
			Queue: scrobbleQueue(), Playing: true, Paused: true,
			Position: 60, Duration: 300, PlaySeq: 1,
		},
	)
	listen(clk, a, 1, 0, 0)

	// So does retrying a rejected submission.
	s.setFailSubmission(true)
	pos := listenUntil(clk, a, 1, 0, 0, 150)
	waitFor(
		t,
		"retry scheduled",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return !a.scr.submitted && !a.scr.retryAt.IsZero()
		},
	)
	s.setFailSubmission(false)
	listen(clk, a, 1, 0, pos+1)
	waitFor(t, "retried submission", func() bool { return len(s.submissionTimes()) == 2 })

	// A replay of the same track has its own start.
	listen(clk, a, 2, 0, 0.5)
	replay := millis()
	listenUntil(clk, a, 2, 0, 0.5, 150)
	waitFor(t, "replay submission", func() bool { return len(s.submissionTimes()) == 3 })

	assert.Equal(t, []string{first, first, replay}, s.submissionTimes())
}

func TestScrobbleSeeksEarnNoCredit(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing sent", func() bool { return s.npRequests.Load() == 1 })
	listenUntil(clk, a, 1, 0, 1, 100)

	// Forward seek from 100 s to 290 s: the position jumps far past the
	// elapsed wall time, so it earns nothing.
	clk.Advance(time.Second)
	a.scrobbleTick(
		player.State{
			Queue: scrobbleQueue(), Index: 0, Playing: true,
			Position: 290, Duration: 300, PlaySeq: 1,
		},
	)
	assert.InDelta(t, 100.0, listenedOf(a), 1e-9, "listened after forward seek")
	// Playing on from 290 s: positions exceed the threshold, but the
	// accumulated listening (100 + 10) never reaches 150 s.
	for pos := 291.0; pos <= 300; pos++ {
		listen(clk, a, 1, 0, pos)
	}
	time.Sleep(20 * time.Millisecond)
	require.Zero(t, s.subRequests.Load(), "submission fired on seek-past-threshold")

	// Backward seek: no credit, no identity change.
	clk.Advance(time.Second)
	a.scrobbleTick(
		player.State{
			Queue: scrobbleQueue(), Index: 0, Playing: true,
			Position: 50, Duration: 300, PlaySeq: 1,
		},
	)
	assert.InDelta(t, 110.0, listenedOf(a), 1e-9, "listened after backward seek")
	assert.EqualValues(t, 1, s.npRequests.Load(), "now-playing after seeks (a seek is not a new play)")

	// Listening from 50 s: 40 more seconds of real playback reaches 150 s
	// and submits exactly once.
	listenUntil(clk, a, 1, 0, 50, 150)
	waitFor(
		t,
		"submission from genuine listening",
		func() bool {
			return s.subRequests.Load() == 1
		},
	)
}

func TestScrobbleDelayedObservationsCreditPlayback(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	// Start, then 30 s of playback observed in one delayed snapshot.
	a.scrobbleTick(player.State{Queue: scrobbleQueue(), Index: 0, Loading: true, PlaySeq: 1})
	listen(clk, a, 1, 0, 0)
	clk.Advance(30 * time.Second)
	assert.InDelta(t, 30.0, listen(clk, a, 1, 0, 30), 1e-9, "listened after delayed observation")

	// One second later the position has jumped to 75 s: a seek (45 s of
	// advance over ~1 s of wall time) earns nothing.
	clk.Advance(time.Second)
	a.scrobbleTick(
		player.State{
			Queue: scrobbleQueue(), Index: 0, Playing: true,
			Position: 75, Duration: 300, PlaySeq: 1,
		},
	)
	assert.InDelta(t, 30.0, listenedOf(a), 1e-9, "listened after seek-like jump")

	// A 60 s gap with no snapshots and no position movement (suspended or
	// paused) is not credited either.
	clk.Advance(60 * time.Second)
	a.scrobbleTick(
		player.State{
			Queue: scrobbleQueue(), Index: 0, Playing: true,
			Position: 75, Duration: 300, PlaySeq: 1,
		},
	)
	assert.InDelta(t, 30.0, listenedOf(a), 1e-9, "listened after silent gap")

	// Real playback continues at 1 s per snapshot and reaches the threshold.
	listenUntil(clk, a, 1, 0, 75, 150)
	waitFor(
		t,
		"submission after delayed-credit listening",
		func() bool {
			return s.subRequests.Load() == 1
		},
	)
}

func TestScrobbleEligibilityRules(t *testing.T) {
	// The player's reported duration wins over queue metadata; an unknown
	// duration never submits.
	a, s, clk := newScrobbleApp(t)

	// A track of exactly 30 s is not eligible, but its start is announced.
	thirty := []player.Track{
		{ID: "t30", Title: "Short", Duration: 30},
	}
	a.scrobbleTick(player.State{Queue: thirty, Index: 0, Playing: true, Position: 1, Duration: 30, PlaySeq: 1})
	waitFor(t, "now-playing for a 30 s track", func() bool { return s.npRequests.Load() == 1 })
	for pos := 2.0; pos <= 29; pos++ {
		listenDur(clk, a, 1, thirty, pos, 30)
	}
	time.Sleep(20 * time.Millisecond)
	assert.Zero(t, s.subRequests.Load(), "30-second track was submitted")

	// A 31 s track: threshold 15.5 s of listening.
	short := []player.Track{
		{ID: "t31", Title: "Edge", Duration: 31},
	}
	a.scrobbleTick(player.State{Queue: short, Index: 0, Playing: true, Position: 1, Duration: 31, PlaySeq: 2})
	waitFor(t, "now-playing for the 31 s track", func() bool { return s.npRequests.Load() == 2 })
	for pos := 2.0; pos <= 16; pos++ {
		listenDur(clk, a, 2, short, pos, 31)
	}
	time.Sleep(20 * time.Millisecond)
	assert.Zero(t, s.subRequests.Load(), "31-second track submitted before 15.5 s of listening")
	listenDur(clk, a, 2, short, 17, 31)
	waitFor(
		t,
		"31-second track submitted at 15.5+ s listened",
		func() bool {
			return s.subRequests.Load() == 1
		},
	)

	// Unknown duration anywhere: listening accumulates but nothing
	// submits. The player-reported duration (31) is what made the
	// previous play eligible; here neither source knows better.
	mystery := []player.Track{
		{ID: "tm", Title: "Mystery"},
	}
	a.scrobbleTick(player.State{Queue: mystery, Index: 0, Playing: true, Position: 1, PlaySeq: 3})
	waitFor(
		t,
		"now-playing for unknown-duration track",
		func() bool {
			return s.npRequests.Load() == 3
		},
	)
	for pos := 2.0; pos <= 200; pos++ {
		listenDur(clk, a, 3, mystery, pos, 0)
	}
	time.Sleep(20 * time.Millisecond)
	assert.EqualValues(t, 1, s.subRequests.Load(), "submission count with unknown durations (only the 31 s track)")
}

func TestScrobbleSubmissionRetriesAfterFailure(t *testing.T) {
	a, s, clk := newScrobbleApp(t)
	a.mu.Lock()
	a.scr.retryDelay = 0 // tests need not wait out the production throttle
	a.mu.Unlock()

	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing sent", func() bool { return s.npRequests.Load() == 1 })

	// The submission at the threshold is held by the server and then
	// rejected.
	gate := s.queueScrobbleResponse()
	listenUntil(clk, a, 1, 0, 1, 150)
	waitFor(t, "submission parked", func() bool { return s.subRequests.Load() == 1 })
	gate <- false

	// The failure handler reopens the submission; the next tick retries.
	waitFor(
		t,
		"retry scheduled",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return !a.scr.submitted && !a.scr.retryAt.IsZero()
		},
	)
	listen(clk, a, 1, 0, 151)
	waitFor(t, "retried submission", func() bool { return s.subRequests.Load() == 2 })
	waitFor(
		t,
		"retry accepted",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.scr.submitted && a.scr.retryAt.IsZero()
		},
	)

	// Success is final for this play: no more requests.
	listen(clk, a, 1, 0, 152)
	listen(clk, a, 1, 0, 153)
	time.Sleep(20 * time.Millisecond)
	assert.EqualValues(t, 2, s.subRequests.Load(), "submission requests (one rejection, one retry)")
}

func TestScrobbleNowPlayingFailureDoesNotRetry(t *testing.T) {
	// A retried now-playing notice would be stale by the time it ran.
	a, s, clk := newScrobbleApp(t)
	s.setFailNowPlaying(true)

	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing attempt", func() bool { return s.npRequests.Load() == 1 })

	// Repeated playing snapshots must not retry the failed notice.
	s.setFailNowPlaying(false)
	listenUntil(clk, a, 1, 0, 1, 20)
	time.Sleep(20 * time.Millisecond)
	assert.EqualValues(t, 1, s.npRequests.Load(), "now-playing requests (no retries)")

	// The play itself still submits at the threshold.
	listenUntil(clk, a, 1, 0, 20, 150)
	waitFor(
		t,
		"submission despite failed notice",
		func() bool {
			return s.subRequests.Load() == 1
		},
	)
}

func TestScrobbleStaleResultsDropped(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing for play 1", func() bool { return s.npRequests.Load() == 1 })
	listenUntil(clk, a, 1, 0, 1, 100)

	// Park play 1's submission, then start play 2 while it is in flight.
	gate := s.queueScrobbleResponse()
	listenUntil(clk, a, 1, 0, 100, 150)
	waitFor(t, "play 1 submission parked", func() bool { return s.subRequests.Load() == 1 })
	listen(clk, a, 2, 0, 0.5) // play 2 of the same track begins
	waitFor(t, "now-playing for play 2", func() bool { return s.npRequests.Load() == 2 })

	gate <- true // the stale result lands: it must change nothing
	time.Sleep(30 * time.Millisecond)
	a.mu.Lock()
	submitted, retryAt := a.scr.submitted, a.scr.retryAt
	a.mu.Unlock()
	require.False(t, submitted, "stale result mutated play 2's submitted state")
	require.True(t, retryAt.IsZero(), "stale result mutated play 2's retryAt: %v", retryAt)

	// Play 2 submits normally on its own threshold.
	listenUntil(clk, a, 2, 0, 0.5, 150)
	waitFor(t, "play 2 submission", func() bool { return s.subRequests.Load() == 2 })
}

func TestScrobbleSilentForStaleSession(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	// Simulate a reconnect: the generation moved on, the queue did not.
	a.mu.Lock()
	a.st.gen++
	a.mu.Unlock()

	listen(clk, a, 1, 0, 1)
	listenUntil(clk, a, 1, 0, 1, 200)
	time.Sleep(30 * time.Millisecond)
	require.Zero(t, s.npRequests.Load(), "stale session produced now-playing requests")
	require.Zero(t, s.subRequests.Load(), "stale session produced submission requests")

	// A play handed over by the new session scrobbles normally again.
	a.mu.Lock()
	a.st.playGen = a.st.gen
	a.mu.Unlock()
	gate := s.queueScrobbleResponse()
	listen(clk, a, 1, 0, 1)
	waitFor(
		t,
		"now-playing after session owns queue",
		func() bool {
			return s.npRequests.Load() == 1
		},
	)
	listenUntil(clk, a, 1, 0, 1, 150)
	waitFor(t, "submission parked", func() bool { return s.subRequests.Load() == 1 })

	// The session is replaced while the submission is in flight: the
	// result is dropped and no retry is scheduled for the dead play.
	a.mu.Lock()
	a.st.gen++
	a.mu.Unlock()
	gate <- true
	time.Sleep(30 * time.Millisecond)
	a.mu.Lock()
	submitted, retryAt := a.scr.submitted, a.scr.retryAt
	a.mu.Unlock()
	assert.True(t, submitted, "post-reconnect result changed submitted state")
	assert.True(t, retryAt.IsZero(), "post-reconnect result changed retryAt: %v", retryAt)
	assert.EqualValues(t, 1, s.subRequests.Load(), "submission requests (no retry after reconnect)")
}

func TestScrobbleSubmissionThrottledAfterFailure(t *testing.T) {
	a, s, clk := newScrobbleApp(t)
	s.setFailSubmission(true)
	a.mu.Lock()
	a.scr.retryDelay = time.Hour
	a.mu.Unlock()

	listen(clk, a, 1, 0, 1)
	listenUntil(clk, a, 1, 0, 1, 150)
	waitFor(
		t,
		"failed submission scheduled a retry",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return !a.scr.submitted && !a.scr.retryAt.IsZero()
		},
	)

	// Ticks while throttled relaunch nothing.
	listenUntil(clk, a, 1, 0, 150, 160)
	time.Sleep(20 * time.Millisecond)
	assert.EqualValues(t, 1, s.subRequests.Load(), "submission requests (throttle must hold)")

	// Stopping the player freezes the play: no credit, no requests, and
	// the earned retry stays armed for when playback resumes.
	for range 10 {
		clk.Advance(time.Second)
		a.scrobbleTick(player.State{Queue: scrobbleQueue(), Index: 0, PlaySeq: 1})
	}
	assert.InDelta(t, 160.0, listenedOf(a), 1e-9, "listened after stopped snapshots")
	assert.EqualValues(t, 1, s.subRequests.Load(), "submissions after stop")
	assert.EqualValues(t, 1, s.npRequests.Load(), "now-playing after stop")
}

func TestScrobbleCoversPlayNextTempTracks(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	ps := func(pos float64) player.State {
		return player.State{
			Queue: scrobbleQueue(),
			Index: 0, // the source cursor, parked during the run
			PlayNext: []player.Track{
				{ID: "x1", Title: "Temp", Duration: 300},
			},
			PlayNextPos:    0,
			PlayNextActive: true,
			Playing:        true,
			Position:       pos,
			Duration:       300,
			PlaySeq:        7,
		}
	}

	// Playback of the temp track starts: now-playing announces the temp id
	// (the first tick only seeds the play occurrence).
	a.scrobbleTick(ps(1))
	waitFor(t, "now-playing for the temp track", func() bool { return s.npRequests.Load() == 1 })
	log := s.scrobbleLog()
	require.Equal(
		t,
		[]scrobbleRec{
			{id: "x1"},
		},
		log,
		"want [now-playing x1]",
	)

	// Listening credit accumulates across the temp track's snapshots.
	for i := 2; listenedOf(a) < 150; i++ {
		clk.Advance(time.Second)
		a.scrobbleTick(ps(float64(i)))
		require.LessOrEqual(t, i, 400, "listening credit never reached the threshold")
	}
	waitFor(t, "submission for the temp track", func() bool { return s.subRequests.Load() == 1 })
	log = s.scrobbleLog()
	if assert.Len(t, log, 2, "want [now-playing x1, submission x1]") {
		assert.Equal(t, scrobbleRec{id: "x1", submission: true}, log[1])
	}
}
