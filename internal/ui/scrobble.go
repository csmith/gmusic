package ui

import (
	"context"
	"time"

	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// scrobbleMinTrackSeconds is the Subsonic eligibility rule: tracks at or below
// this length are never scrobbled.
const scrobbleMinTrackSeconds = 30.0

// scrobbleMaxThresholdSeconds caps the listening threshold, which is
// otherwise half the track.
const scrobbleMaxThresholdSeconds = 4 * 60.0

// scrobbleSeekToleranceSeconds is how far position advance may outrun elapsed
// wall time before an observation counts as a seek instead of playback.
const scrobbleSeekToleranceSeconds = 1.5

// scrobbleRetryDelay is the wait before re-attempting a failed submission.
const scrobbleRetryDelay = 30 * time.Second

// scrobbler is the App's play-tracking state machine. Each player PlaySeq is
// one play occurrence: it announces now-playing once the track genuinely
// plays, and submits the play once it has been listened to for the threshold.
// Only position advance that keeps pace with wall time counts as listening.
//
// All fields are guarded by a.mu. tok is bumped by every play change and
// submission launch, so a late result can never apply to the wrong play.
type scrobbler struct {
	seq        uint64    // player PlaySeq of the current play occurrence
	id         string    // track the current play occurrence began with
	seen       bool      // any snapshot processed since the last reset
	npFor      uint64    // PlaySeq the now-playing notice was sent for
	started    time.Time // when the current play first actually played; zero until then
	listened   float64
	lastPos    float64
	lastAt     time.Time // monotonic timestamp of the previous snapshot
	submitted  bool      // play submission sent or in flight for this play
	retryAt    time.Time // earliest retry of a failed submission
	tok        int
	retryDelay time.Duration

	// clock is a seam for tests; production uses time.Now.
	clock func() time.Time
}

// newScrobbler returns the tracker with production timing.
func newScrobbler() scrobbler {
	return scrobbler{retryDelay: scrobbleRetryDelay, clock: time.Now}
}

// scrobbleTick folds one player snapshot into the scrobbler and dispatches
// any scrobble request it implies. Called from watchPlayer only.
func (a *App) scrobbleTick(ps player.State) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.scrobbleTickLocked(ps)
}

func (a *App) scrobbleTickLocked(ps player.State) {
	s := &a.scr
	now := s.clock()

	// Current covers the whole effective programme — a temporary play-next
	// track scrobbles like any other, its ID being an ordinary server
	// track ID.
	tr, _, ok := ps.Current()

	// A change of the player's playback sequence — or the first snapshot
	// after a player replacement — starts a new play occurrence: reset the
	// listening credit, the submission state and the retry timer. A failed
	// load never changes PlaySeq, so it cannot cause a spurious reset.
	if !s.seen || ps.PlaySeq != s.seq {
		s.seen = true
		s.seq = ps.PlaySeq
		s.id = tr.ID
		s.started = time.Time{}
		s.listened = 0
		s.lastPos = ps.Position
		s.lastAt = now
		s.submitted = false
		s.retryAt = time.Time{}
		s.tok++
	}

	// A stopped player (Player.Stop) keeps its queue and index but clears
	// the playing/paused/loading flags: such snapshots belong to no active
	// play, so they earn no credit and never announce or submit. The play's
	// submission already earned stays final; a stopped play simply stops
	// accumulating.
	//
	// The player also moves its cursor before the load that bumps PlaySeq.
	// Until then the new track has not begun, and the credit here belongs to
	// the old one.
	if !ok || tr.ID == "" || tr.ID != s.id {
		s.lastPos, s.lastAt = ps.Position, now
		return
	}
	id := tr.ID

	// Genuinely playing: loaded, unpaused and error-free.
	playing := ps.Playing && !ps.Paused && !ps.Loading && ps.Error == ""
	if playing && s.started.IsZero() {
		s.started = now
	}

	// Credit listening: forward position advance that does not outrun the
	// elapsed wall time, only while genuinely playing. Pauses freeze the
	// position; seeks and wake-from-sleep jumps outrun the clock and are
	// ignored. lastPos/lastAt always advance so the next comparison spans
	// only the newest gap.
	if playing {
		wall := now.Sub(s.lastAt).Seconds()
		if delta := ps.Position - s.lastPos; delta > 0 && delta <= wall+scrobbleSeekToleranceSeconds {
			s.listened += delta
		}
	}
	s.lastPos, s.lastAt = ps.Position, now

	// Now playing: once per play occurrence, and only once the track is
	// genuinely playing. A failed load never announces. A skip while paused
	// waits for the resume. Without a live session the gate stays open for a
	// later snapshot.
	if s.npFor != ps.PlaySeq && playing && a.sessionOwnsQueue() {
		s.npFor = ps.PlaySeq
		client, gen := a.st.client, a.st.gen
		go a.sendScrobble(client, gen, id, s.started, false, s.tok)
	}

	// Play submission: once per play occurrence, when the accumulated
	// listening reaches the threshold. The player-reported duration is the
	// real one; the queue metadata is the fallback until it is known.
	if s.submitted || now.Before(s.retryAt) {
		return
	}
	duration := ps.Duration
	if duration <= 0 {
		duration = float64(tr.Duration)
	}
	if duration <= scrobbleMinTrackSeconds || s.listened < scrobbleThresholdSeconds(duration) || !a.sessionOwnsQueue() {
		return
	}
	s.submitted = true
	s.retryAt = time.Time{} // a fresh attempt is no longer waiting on the throttle
	s.tok++
	client, gen, tok := a.st.client, a.st.gen, s.tok
	go a.sendScrobble(client, gen, id, s.started, true, tok)
}

// sendScrobble issues one scrobble request off the UI thread. The client
// and generation are captured at launch: the request always goes to the
// session the play belongs to, and the result is applied only if neither
// the play nor the session has moved on by the time it lands.
func (a *App) sendScrobble(client *navidrome.Client, gen int, id string, started time.Time, submission bool, tok int) {
	ctx, cancel := context.WithTimeout(a.ctx, requestTimeout)
	defer cancel()
	err := client.Scrobble(ctx, id, started, submission)

	if !submission {
		// Now-playing is advisory and instantly stale: log the outcome,
		// never retry.
		if err != nil {
			a.log.Warn("now-playing notification failed", "err", err)
		}
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if tok != a.scr.tok || gen != a.st.gen || a.ctx.Err() != nil {
		return // a newer play, a newer session or shutdown owns the state now
	}
	if err != nil {
		// The play was not recorded server-side: reopen the submission so
		// a later tick retries it (throttled) while the play is current.
		a.scr.submitted = false
		a.scr.retryAt = a.scr.clock().Add(a.scr.retryDelay)
		a.log.Warn("scrobble submission failed; will retry", "err", err)
		return
	}
	a.log.Info("scrobble submitted", "track", id)
}

// sessionOwnsQueue reports whether the live session resolved the player's
// queue. Call with a.mu held.
func (a *App) sessionOwnsQueue() bool {
	return a.st.client != nil && a.st.playGen == a.st.gen
}

// scrobbleThresholdSeconds is the listening time that records a play of the
// given duration: half of it, capped at four minutes.
func scrobbleThresholdSeconds(duration float64) float64 {
	t := duration / 2
	if t > scrobbleMaxThresholdSeconds {
		return scrobbleMaxThresholdSeconds
	}
	return t
}
