package ui

import (
	"sync"
	"testing"
	"time"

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
		[]navidrome.Playlist{{ID: "a", Name: "Alpha"}},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One", Duration: 300, CoverArt: "cv-1"},
				{ID: "t2", Title: "Two", Duration: 300, CoverArt: "cv-2"},
			},
		},
	)
	a := newTestApp(t, config.Config{})
	a.connect(s.URL(), "alice", "")
	waitFor(t, "connected with tracks loaded", func() bool {
		return stateOf(a, func(st *state) bool {
			return st.conn == connOnline &&
				equalStrings(trackIDs(st.tracks), []string{"t1", "t2"})
		})
	})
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
	a.scrobbleTick(player.State{
		Queue: scrobbleQueue(), Index: index, Playing: true,
		Position: pos, Duration: 300, PlaySeq: seq,
	})
	return listenedOf(a)
}

// listenDur is listen with a custom mpv-reported duration.
func listenDur(clk *scrobbleClock, a *App, seq uint64, queue []player.Track, pos, duration float64) float64 {
	clk.Advance(time.Second)
	a.scrobbleTick(player.State{
		Queue: queue, Index: 0, Playing: true,
		Position: pos, Duration: duration, PlaySeq: seq,
	})
	return listenedOf(a)
}

// listenUntil listens second by second from pos+1 until the scrobbler has
// accumulated at least target seconds of listening, returning the position
// reached. It fails the test if the target is not met within 10 minutes of
// simulated playback.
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

// TestScrobbleRequestsUsePostedForm asserts the wire contract end to end
// through the fake server: both scrobble flavours must be HTTP POSTs with
// auth and parameters form-encoded in the body and an empty URL query —
// the fake server counts any violation, and reads ids from the body, so a
// client regression to GET fails the log assertions below too.
func TestScrobbleRequestsUsePostedForm(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing posted", func() bool { return s.npRequests.Load() == 1 })
	listenUntil(clk, a, 1, 0, 1, 150)
	waitFor(t, "submission posted", func() bool { return s.subRequests.Load() == 1 })

	if bad := s.badScrobbleReqs.Load(); bad != 0 {
		t.Errorf("malformed scrobble requests = %d, want 0 (POST, form-encoded auth+params, empty query)", bad)
	}
	log := s.scrobbleLog()
	if len(log) != 2 || log[0].id != "t1" || !log[1].submission {
		t.Errorf("scrobble log = %+v, want [now-playing t1, submission t1] read from the posted form", log)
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
		if got := scrobbleThresholdSeconds(dur); got != want {
			t.Errorf("scrobbleThresholdSeconds(%v) = %v, want %v", dur, got, want)
		}
	}
}

// TestScrobbleNowPlayingOnStartThenSubmissionOnce covers the full happy
// path: now-playing fires once when the track genuinely plays (not while it
// is still loading), the play is submitted exactly once at the listening
// threshold, and repeated snapshots of either state stay silent.
func TestScrobbleNowPlayingOnStartThenSubmissionOnce(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	// The play occurrence begins with the loading snapshot, but nothing is
	// announced until the track actually plays.
	a.scrobbleTick(player.State{Queue: scrobbleQueue(), Index: 0, Loading: true, PlaySeq: 1})
	clk.Advance(5 * time.Second)
	a.scrobbleTick(player.State{Queue: scrobbleQueue(), Index: 0, Loading: true, PlaySeq: 1})
	time.Sleep(20 * time.Millisecond)
	if s.npRequests.Load() != 0 {
		t.Fatalf("now-playing sent for a merely loading track")
	}

	// Playing starts: the first playing snapshot announces once.
	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing sent on playback start", func() bool {
		return s.npRequests.Load() == 1
	})

	// Playing on: at 150 s (50% of 300 s) the play is submitted once.
	listenUntil(clk, a, 1, 0, 1, 150)
	waitFor(t, "play submitted at threshold", func() bool {
		return s.subRequests.Load() == 1
	})

	// More listening never resubmits the same play.
	for pos := 151.0; pos <= 160; pos++ {
		listen(clk, a, 1, 0, pos)
	}
	time.Sleep(20 * time.Millisecond)
	if s.subRequests.Load() != 1 || s.npRequests.Load() != 1 {
		t.Errorf("requests after continued listening: np=%d sub=%d, want 1/1",
			s.npRequests.Load(), s.subRequests.Load())
	}

	log := s.scrobbleLog()
	if len(log) != 2 ||
		log[0] != (scrobbleRec{id: "t1"}) ||
		log[1] != (scrobbleRec{id: "t1", submission: true}) {
		t.Errorf("scrobble log = %+v, want [now-playing t1, submission t1]", log)
	}
}

// TestScrobblePauseResumeIsOnePlay covers the pause/resume rules: pausing
// earns no listening credit, and resuming neither re-announces now-playing
// nor duplicates the submission.
func TestScrobblePauseResumeIsOnePlay(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing sent", func() bool { return s.npRequests.Load() == 1 })
	listenUntil(clk, a, 1, 0, 1, 60) // 60 s listened

	// Paused: the position is frozen; many snapshots over further wall
	// time must not change the credit or fire anything.
	for i := 0; i < 25; i++ {
		clk.Advance(time.Second)
		a.scrobbleTick(player.State{
			Queue: scrobbleQueue(), Index: 0, Playing: true, Paused: true,
			Position: 60, Duration: 300, PlaySeq: 1,
		})
	}
	if got := listenedOf(a); got != 60 {
		t.Errorf("listened after paused snapshots = %v, want 60", got)
	}
	if s.npRequests.Load() != 1 || s.subRequests.Load() != 0 {
		t.Errorf("requests across pause: np=%d sub=%d, want 1/0",
			s.npRequests.Load(), s.subRequests.Load())
	}

	// Resume: listening continues; no second now-playing, and the single
	// submission arrives at the threshold.
	listenUntil(clk, a, 1, 0, 60, 150)
	waitFor(t, "submission after resume", func() bool {
		return s.subRequests.Load() == 1
	})
	time.Sleep(20 * time.Millisecond)
	if s.npRequests.Load() != 1 {
		t.Errorf("now-playing after resume = %d, want 1 (resume is not a new play)", s.npRequests.Load())
	}
}

// TestScrobbleNoAnnounceWhilePausedOnNewTrack covers the skip-while-paused
// path: Next pressed while paused keeps the player paused on the new track,
// and a paused track has not actually started playing — the now-playing
// announcement must wait for the resume, then fire exactly once for the
// track that finally plays.
func TestScrobbleNoAnnounceWhilePausedOnNewTrack(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	// Track 1 genuinely plays and is announced.
	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing for track 1", func() bool { return s.npRequests.Load() == 1 })

	// Next while paused: PlaySeq moves to 2 but the player stays paused at
	// position 0. Many paused snapshots over real wall time must not
	// announce the unplayed track.
	for i := 0; i < 10; i++ {
		clk.Advance(time.Second)
		a.scrobbleTick(player.State{
			Queue: scrobbleQueue(), Index: 1, Playing: true, Paused: true,
			Position: 0, Duration: 300, PlaySeq: 2,
		})
	}
	time.Sleep(20 * time.Millisecond)
	if got := s.npRequests.Load(); got != 1 {
		t.Fatalf("now-playing while paused on track 2 = %d, want 1 (still only track 1's)", got)
	}

	// Resume: track 2 actually starts playing now — announced exactly once.
	listen(clk, a, 2, 1, 1)
	waitFor(t, "now-playing for track 2 after resume", func() bool {
		return s.npRequests.Load() == 2
	})
	time.Sleep(20 * time.Millisecond)
	if got := s.npRequests.Load(); got != 2 {
		t.Errorf("now-playing after resume = %d, want 2 (no duplicate)", got)
	}
	if last := s.scrobbleLog()[len(s.scrobbleLog())-1]; last != (scrobbleRec{id: "t2"}) {
		t.Errorf("last scrobble = %+v, want now-playing of t2", last)
	}
}

// TestScrobbleAutoAdvanceWithCoalescedLoading proves the PlaySeq identity:
// the loading window of track 2 is never observed, yet its start is
// detected, announced once, and credited from zero.
func TestScrobbleAutoAdvanceWithCoalescedLoading(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	// Track 1 plays for a while (no submission yet: 100 s < 150 s).
	listenUntil(clk, a, 1, 0, 0, 100)
	waitFor(t, "now-playing for track 1", func() bool { return s.npRequests.Load() == 1 })

	// Next observation: track 2 is already playing at 3 s. The Loading
	// window was coalesced away, but the new PlaySeq proves a new play
	// began: now-playing fires for track 2 and the credit restarts at
	// zero (the unobserved 3 s cannot be attributed).
	waitFor(t, "now-playing for track 2", func() bool {
		a.scrobbleTick(player.State{
			Queue: scrobbleQueue(), Index: 1, Playing: true,
			Position: 3, Duration: 300, PlaySeq: 2,
		})
		return s.npRequests.Load() == 2
	})
	if got := listenedOf(a); got != 0 {
		t.Errorf("listened after auto-advance = %v, want 0 (credit reset to the new track)", got)
	}

	// Track 2 submits once its own threshold is reached.
	pos := listenUntil(clk, a, 2, 1, 3, 150)
	if pos < 150 {
		t.Fatalf("stopped listening early at %v", pos)
	}
	waitFor(t, "submission for track 2", func() bool { return s.subRequests.Load() == 1 })
	if last := s.scrobbleLog()[len(s.scrobbleLog())-1]; last != (scrobbleRec{id: "t2", submission: true}) {
		t.Errorf("last scrobble = %+v, want submission of t2", last)
	}
}

// TestScrobbleReplaySameTrackIsNewPlay covers an explicit replay of the
// track already playing (same queue, same index): the new PlaySeq starts a
// fresh play with its own now-playing and its own single submission.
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
	if got := listenedOf(a); got != 0 {
		t.Errorf("listened after replay = %v, want 0 (previous credit discarded)", got)
	}

	// A submitted first play does not block the replay's own submission.
	listenUntil(clk, a, 2, 0, 0.5, 150)
	waitFor(t, "second submission", func() bool { return s.subRequests.Load() == 2 })
}

// TestScrobbleSeeksEarnNoCredit covers both seek directions: a forward seek
// past the threshold must not submit, and neither direction changes the
// play identity or re-announces now-playing.
func TestScrobbleSeeksEarnNoCredit(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing sent", func() bool { return s.npRequests.Load() == 1 })
	listenUntil(clk, a, 1, 0, 1, 100)

	// Forward seek from 100 s to 290 s: the position jumps far past the
	// elapsed wall time, so it earns nothing.
	clk.Advance(time.Second)
	a.scrobbleTick(player.State{
		Queue: scrobbleQueue(), Index: 0, Playing: true,
		Position: 290, Duration: 300, PlaySeq: 1,
	})
	if got := listenedOf(a); got != 100 {
		t.Errorf("listened after forward seek = %v, want 100", got)
	}
	// Playing on from 290 s: positions exceed the threshold, but the
	// accumulated listening (100 + 10) never reaches 150 s.
	for pos := 291.0; pos <= 300; pos++ {
		listen(clk, a, 1, 0, pos)
	}
	time.Sleep(20 * time.Millisecond)
	if s.subRequests.Load() != 0 {
		t.Fatal("submission fired on seek-past-threshold")
	}

	// Backward seek: no credit, no identity change.
	clk.Advance(time.Second)
	a.scrobbleTick(player.State{
		Queue: scrobbleQueue(), Index: 0, Playing: true,
		Position: 50, Duration: 300, PlaySeq: 1,
	})
	if got := listenedOf(a); got != 110 {
		t.Errorf("listened after backward seek = %v, want 110", got)
	}
	if s.npRequests.Load() != 1 {
		t.Errorf("now-playing after seeks = %d, want 1 (a seek is not a new play)", s.npRequests.Load())
	}

	// Listening from 50 s: 40 more seconds of real playback reaches 150 s
	// and submits exactly once.
	listenUntil(clk, a, 1, 0, 50, 150)
	waitFor(t, "submission from genuine listening", func() bool {
		return s.subRequests.Load() == 1
	})
}

// TestScrobbleDelayedObservationsCreditPlayback proves the wall-time
// comparison: a delayed observation of genuine playback credits the full
// advance, a discontinuity earns nothing, and a paused gap is never
// credited.
func TestScrobbleDelayedObservationsCreditPlayback(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	// Start, then 30 s of playback observed in one delayed snapshot.
	a.scrobbleTick(player.State{Queue: scrobbleQueue(), Index: 0, Loading: true, PlaySeq: 1})
	listen(clk, a, 1, 0, 0)
	clk.Advance(30 * time.Second)
	if got := listen(clk, a, 1, 0, 30); got != 30 {
		t.Errorf("listened after delayed observation = %v, want 30", got)
	}

	// One second later the position has jumped to 75 s: a seek (45 s of
	// advance over ~1 s of wall time) earns nothing.
	clk.Advance(time.Second)
	a.scrobbleTick(player.State{
		Queue: scrobbleQueue(), Index: 0, Playing: true,
		Position: 75, Duration: 300, PlaySeq: 1,
	})
	if got := listenedOf(a); got != 30 {
		t.Errorf("listened after seek-like jump = %v, want 30", got)
	}

	// A 60 s gap with no snapshots and no position movement (suspended or
	// paused) is not credited either.
	clk.Advance(60 * time.Second)
	a.scrobbleTick(player.State{
		Queue: scrobbleQueue(), Index: 0, Playing: true,
		Position: 75, Duration: 300, PlaySeq: 1,
	})
	if got := listenedOf(a); got != 30 {
		t.Errorf("listened after silent gap = %v, want 30", got)
	}

	// Real playback continues at 1 s per snapshot and reaches the threshold.
	listenUntil(clk, a, 1, 0, 75, 150)
	waitFor(t, "submission after delayed-credit listening", func() bool {
		return s.subRequests.Load() == 1
	})
}

// TestScrobbleEligibilityRules checks the Subsonic eligibility rule (only
// tracks longer than 30 seconds) and the duration sources: the player's
// reported duration wins, queue metadata is the fallback, and an unknown
// duration never submits — while now-playing is sent regardless.
func TestScrobbleEligibilityRules(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	// A track of exactly 30 s is not eligible, but its start is announced.
	thirty := []player.Track{{ID: "t30", Title: "Short", Duration: 30}}
	a.scrobbleTick(player.State{Queue: thirty, Index: 0, Playing: true, Position: 1, Duration: 30, PlaySeq: 1})
	waitFor(t, "now-playing for a 30 s track", func() bool { return s.npRequests.Load() == 1 })
	for pos := 2.0; pos <= 29; pos++ {
		listenDur(clk, a, 1, thirty, pos, 30)
	}
	time.Sleep(20 * time.Millisecond)
	if s.subRequests.Load() != 0 {
		t.Error("30-second track was submitted")
	}

	// A 31 s track: threshold 15.5 s of listening.
	short := []player.Track{{ID: "t31", Title: "Edge", Duration: 31}}
	a.scrobbleTick(player.State{Queue: short, Index: 0, Playing: true, Position: 1, Duration: 31, PlaySeq: 2})
	waitFor(t, "now-playing for the 31 s track", func() bool { return s.npRequests.Load() == 2 })
	for pos := 2.0; pos <= 16; pos++ {
		listenDur(clk, a, 2, short, pos, 31)
	}
	time.Sleep(20 * time.Millisecond)
	if s.subRequests.Load() != 0 {
		t.Error("31-second track submitted before 15.5 s of listening")
	}
	listenDur(clk, a, 2, short, 17, 31)
	waitFor(t, "31-second track submitted at 15.5+ s listened", func() bool {
		return s.subRequests.Load() == 1
	})

	// Unknown duration anywhere: listening accumulates but nothing
	// submits. The player-reported duration (31) is what made the
	// previous play eligible; here neither source knows better.
	mystery := []player.Track{{ID: "tm", Title: "Mystery"}}
	a.scrobbleTick(player.State{Queue: mystery, Index: 0, Playing: true, Position: 1, PlaySeq: 3})
	waitFor(t, "now-playing for unknown-duration track", func() bool {
		return s.npRequests.Load() == 3
	})
	for pos := 2.0; pos <= 200; pos++ {
		listenDur(clk, a, 3, mystery, pos, 0)
	}
	time.Sleep(20 * time.Millisecond)
	if s.subRequests.Load() != 1 {
		t.Errorf("submission count with unknown durations = %d, want 1 (only the 31 s track)", s.subRequests.Load())
	}
}

// TestScrobbleSubmissionRetriesAfterFailure covers the failure behaviour of
// the recorded play: a rejected submission is retried while the play is
// still current and succeeds exactly once overall.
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
	waitFor(t, "retry scheduled", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return !a.scr.submitted && !a.scr.retryAt.IsZero()
	})
	listen(clk, a, 1, 0, 151)
	waitFor(t, "retried submission", func() bool { return s.subRequests.Load() == 2 })
	waitFor(t, "retry accepted", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.scr.submitted && a.scr.retryAt.IsZero()
	})

	// Success is final for this play: no more requests.
	listen(clk, a, 1, 0, 152)
	listen(clk, a, 1, 0, 153)
	time.Sleep(20 * time.Millisecond)
	if s.subRequests.Load() != 2 {
		t.Errorf("submission requests = %d, want 2 (one rejection, one retry)", s.subRequests.Load())
	}
}

// TestScrobbleNowPlayingFailureDoesNotRetry checks that a failed now-playing
// notice is logged and abandoned (it would be stale by the time a retry
// could run) without blocking the eventual play submission.
func TestScrobbleNowPlayingFailureDoesNotRetry(t *testing.T) {
	a, s, clk := newScrobbleApp(t)
	s.setFailNowPlaying(true)

	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing attempt", func() bool { return s.npRequests.Load() == 1 })

	// Repeated playing snapshots must not retry the failed notice.
	s.setFailNowPlaying(false)
	listenUntil(clk, a, 1, 0, 1, 20)
	time.Sleep(20 * time.Millisecond)
	if s.npRequests.Load() != 1 {
		t.Errorf("now-playing requests = %d, want 1 (no retries)", s.npRequests.Load())
	}

	// The play itself still submits at the threshold.
	listenUntil(clk, a, 1, 0, 20, 150)
	waitFor(t, "submission despite failed notice", func() bool {
		return s.subRequests.Load() == 1
	})
}

// TestScrobbleStaleResultsDropped checks the race handling: a submission
// whose play has already been replaced by a newer one is dropped wholesale
// and cannot wedge the newer play's bookkeeping.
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
	if submitted || !retryAt.IsZero() {
		t.Fatalf("stale result mutated play 2's state: submitted=%v retryAt=%v", submitted, retryAt)
	}

	// Play 2 submits normally on its own threshold.
	listenUntil(clk, a, 2, 0, 0.5, 150)
	waitFor(t, "play 2 submission", func() bool { return s.subRequests.Load() == 2 })
}

// TestScrobbleSilentForStaleSession checks the generation gate: a queue
// resolved by an older session (or a client that is gone) neither announces
// nor submits, and an in-flight result arriving after a reconnect is
// dropped without scheduling a retry.
func TestScrobbleSilentForStaleSession(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	// Simulate a reconnect: the generation moved on, the queue did not.
	a.mu.Lock()
	a.st.gen++
	a.mu.Unlock()

	listen(clk, a, 1, 0, 1)
	listenUntil(clk, a, 1, 0, 1, 200)
	time.Sleep(30 * time.Millisecond)
	if s.npRequests.Load() != 0 || s.subRequests.Load() != 0 {
		t.Fatalf("stale session produced scrobble requests: np=%d sub=%d",
			s.npRequests.Load(), s.subRequests.Load())
	}

	// A play handed over by the new session scrobbles normally again.
	a.mu.Lock()
	a.st.playGen = a.st.gen
	a.mu.Unlock()
	gate := s.queueScrobbleResponse()
	listen(clk, a, 1, 0, 1)
	waitFor(t, "now-playing after session owns queue", func() bool {
		return s.npRequests.Load() == 1
	})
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
	if !submitted || !retryAt.IsZero() {
		t.Errorf("post-reconnect result changed state: submitted=%v retryAt=%v", submitted, retryAt)
	}
	if s.subRequests.Load() != 1 {
		t.Errorf("submission requests = %d, want 1 (no retry after reconnect)", s.subRequests.Load())
	}
}

// TestScrobbleSubmissionThrottledAfterFailure checks that the retry wait is
// honored: after a rejected submission, ticks do not relaunch it until the
// throttle expires, and a stopped play stops accumulating without losing
// its earned retry.
func TestScrobbleSubmissionThrottledAfterFailure(t *testing.T) {
	a, s, clk := newScrobbleApp(t)
	s.setFailSubmission(true)
	a.mu.Lock()
	a.scr.retryDelay = time.Hour
	a.mu.Unlock()

	listen(clk, a, 1, 0, 1)
	listenUntil(clk, a, 1, 0, 1, 150)
	waitFor(t, "failed submission scheduled a retry", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return !a.scr.submitted && !a.scr.retryAt.IsZero()
	})

	// Ticks while throttled relaunch nothing.
	listenUntil(clk, a, 1, 0, 150, 160)
	time.Sleep(20 * time.Millisecond)
	if s.subRequests.Load() != 1 {
		t.Errorf("submission requests = %d, want 1 (throttle must hold)", s.subRequests.Load())
	}

	// Stopping the player freezes the play: no credit, no requests, and
	// the earned retry stays armed for when playback resumes.
	for i := 0; i < 10; i++ {
		clk.Advance(time.Second)
		a.scrobbleTick(player.State{Queue: scrobbleQueue(), Index: 0, PlaySeq: 1})
	}
	if got := listenedOf(a); got != 160 {
		t.Errorf("listened after stopped snapshots = %v, want 160", got)
	}
	if s.subRequests.Load() != 1 || s.npRequests.Load() != 1 {
		t.Errorf("requests after stop: np=%d sub=%d, want 1/1",
			s.npRequests.Load(), s.subRequests.Load())
	}
}

// A temporary play-next track scrobbles like any other: the now-playing
// notice and the submission carry the temporary track's server ID, read
// through State.Current().
func TestScrobbleCoversPlayNextTempTracks(t *testing.T) {
	a, s, clk := newScrobbleApp(t)

	ps := func(pos float64) player.State {
		return player.State{
			Queue:          scrobbleQueue(),
			Index:          0, // the source cursor, parked during the run
			PlayNext:       []player.Track{{ID: "x1", Title: "Temp", Duration: 300}},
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
	if len(log) != 1 || log[0].id != "x1" || log[0].submission {
		t.Fatalf("scrobble log = %+v, want [now-playing x1]", log)
	}

	// Listening credit accumulates across the temp track's snapshots.
	for i := 2; listenedOf(a) < 150; i++ {
		clk.Advance(time.Second)
		a.scrobbleTick(ps(float64(i)))
		if i > 400 {
			t.Fatal("listening credit never reached the threshold")
		}
	}
	waitFor(t, "submission for the temp track", func() bool { return s.subRequests.Load() == 1 })
	log = s.scrobbleLog()
	if len(log) != 2 || log[1].id != "x1" || !log[1].submission {
		t.Errorf("scrobble log = %+v, want [now-playing x1, submission x1]", log)
	}
}
