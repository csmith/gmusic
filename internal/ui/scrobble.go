package ui

import (
	"context"
	"time"

	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// Scrobbling follows the Subsonic/Last.fm rules:
//
//   - when a track actually starts playing, the server is told it is "now
//     playing" (scrobble, submission=false) — once per play occurrence,
//     never again for pause/resume or repeated snapshots, and never for a
//     load that failed before starting;
//   - once the track has been actually listened to for min(50% of its
//     duration, four minutes), the play is recorded (scrobble,
//     submission=true) — exactly once per play occurrence, retried with a
//     throttle if the server rejects it while the play is still current;
//   - only tracks longer than 30 seconds are eligible, and seeking never
//     counts toward the threshold: only genuine forward playback does.
//
// Play occurrences come from the player's own PlaySeq counter, which the
// player bumps once per file load it starts. Any change of PlaySeq between
// two snapshots is proof a new play began — auto-advance, next/previous, a
// restart of the same track, or an explicit replay — even when snapshots
// were coalesced and the loading window was never observed. Pauses, seeks
// and repeated snapshots never change PlaySeq.
//
// "Actual listening" is measured by comparing each snapshot's position
// advance against the monotonic wall time since the previous snapshot:
// position advance is credited only while the player reports playing,
// unpaused, loaded and error-free, and only when it does not outrun the
// elapsed wall time by more than a small tolerance. A seek therefore moves
// the position without credit, a pause accumulates nothing (the position
// freezes), a wake-from-sleep jump is rejected, and delayed observations of
// genuine playback still credit the full advance.
const (
	// Tracks at or below this length are never scrobbled (Subsonic rule:
	// eligible tracks are longer than 30 seconds).
	scrobbleMinTrackSeconds = 30.0
	// Listening threshold: min(half the track, four minutes).
	scrobbleMaxThresholdSeconds = 4 * 60.0
	// Slack between elapsed wall time and position advance before an
	// observation is treated as a discontinuity (seek) instead of playback.
	scrobbleSeekToleranceSeconds = 1.5
	// Wait before re-attempting a failed play submission.
	scrobbleRetryDelay = 30 * time.Second
)

// scrobbler is the App's play-tracking state machine. All fields are
// guarded by a.mu; scrobbleTickLocked runs on watchPlayer's goroutine and
// the submit completion callback may adjust the retry bookkeeping. tok is a
// monotonic launch token: every play change and every submission launch
// bumps it, so a late result can never apply to the wrong play.
type scrobbler struct {
	seq        uint64 // player PlaySeq of the current play occurrence
	seen       bool   // any snapshot processed since the last reset
	npFor      uint64 // PlaySeq the now-playing notice was sent for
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

	// A change of the player's playback sequence — or the first snapshot
	// after a player replacement — starts a new play occurrence: reset the
	// listening credit, the submission state and the retry timer. A failed
	// load never changes PlaySeq, so it cannot cause a spurious reset.
	if !s.seen || ps.PlaySeq != s.seq {
		s.seen = true
		s.seq = ps.PlaySeq
		s.listened = 0
		s.lastPos = ps.Position
		s.lastAt = now
		s.submitted = false
		s.retryAt = time.Time{}
		s.tok++
	}

	// Current covers the whole effective programme — a temporary play-next
	// track scrobbles like any other, its ID being an ordinary server
	// track ID. A stopped player (Player.Stop) keeps its queue and index
	// but clears the playing/paused/loading flags: such snapshots belong
	// to no active play, so they earn no credit and never announce or
	// submit. The play's submission already earned stays final; a stopped
	// play simply stops accumulating.
	tr, _, ok := ps.Current()
	if !ok || tr.ID == "" {
		s.lastPos, s.lastAt = ps.Position, now
		return
	}
	id := tr.ID

	// Credit listening: forward position advance that does not outrun the
	// elapsed wall time, only while genuinely playing. Pauses freeze the
	// position; seeks and wake-from-sleep jumps outrun the clock and are
	// ignored. lastPos/lastAt always advance so the next comparison spans
	// only the newest gap.
	if ps.Playing && !ps.Paused && !ps.Loading && ps.Error == "" {
		wall := now.Sub(s.lastAt).Seconds()
		if delta := ps.Position - s.lastPos; delta > 0 && delta <= wall+scrobbleSeekToleranceSeconds {
			s.listened += delta
		}
	}
	s.lastPos, s.lastAt = ps.Position, now

	// Now playing: once per play occurrence, and only once the player
	// shows the track genuinely playing — loaded (not loading), unpaused
	// and error-free — so a load attempt that failed never announces and a
	// Next/Previous pressed while paused does not announce the unplayed
	// track either: the announcement waits for the resume, which starts
	// the track's actual playback. If no session could announce
	// (offline), the gate stays open and a later snapshot announces; a
	// sent notice is never repeated.
	if s.npFor != ps.PlaySeq && ps.Playing && !ps.Paused && !ps.Loading && ps.Error == "" && a.sessionOwnsQueue() {
		s.npFor = ps.PlaySeq
		client, gen := a.st.client, a.st.gen
		go a.sendScrobble(client, gen, id, false, s.tok)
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
	if duration <= scrobbleMinTrackSeconds ||
		s.listened < scrobbleThresholdSeconds(duration) ||
		!a.sessionOwnsQueue() {
		return
	}
	s.submitted = true
	s.retryAt = time.Time{} // a fresh attempt is no longer waiting on the throttle
	s.tok++
	client, gen, tok := a.st.client, a.st.gen, s.tok
	go a.sendScrobble(client, gen, id, true, tok)
}

// sendScrobble issues one scrobble request off the UI thread. The client
// and generation are captured at launch: the request always goes to the
// session the play belongs to, and the result is applied only if neither
// the play nor the session has moved on by the time it lands.
func (a *App) sendScrobble(client *navidrome.Client, gen int, id string, submission bool, tok int) {
	ctx, cancel := context.WithTimeout(a.ctx, requestTimeout)
	defer cancel()
	err := client.Scrobble(ctx, id, submission)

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

// sessionOwnsQueue reports whether the queue the player is running was
// resolved by the currently live session. Scrobbles are only issued for
// tracks the live client can actually identify; after a reconnect the old
// queue goes silent until the user plays from the new session. Call with
// a.mu held.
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
