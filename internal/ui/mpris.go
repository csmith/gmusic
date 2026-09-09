package ui

import (
	"context"
	"time"

	"chameth.com/gmusic/internal/media"
	"chameth.com/gmusic/internal/player"
)

// mediaAdapter adapts the app's transport to the MPRIS server (media keys,
// playerctl, desktop shells). It lives here because only the app knows how
// its state maps onto "playing": the media package stays UI-agnostic.
//
// D-Bus dispatches every call on its own goroutine, so all methods read
// app state through the mutex and hand commands to the same machinery the
// transport buttons use — identical sequencing, timeouts and error surfacing
// in the transport bar.
type mediaAdapter struct {
	app *App

	// transport, when non-nil, receives every transport command instead of
	// the app's playerOp. Production leaves it nil; tests install a sink
	// because ui tests never spawn mpv and cannot invoke player methods.
	transport func(name string, op func(*player.Player, context.Context) error)
}

// Status maps the app state onto an MPRIS Status. Safe from any goroutine.
func (m *mediaAdapter) Status() media.Status {
	a := m.app
	a.mu.Lock()
	ps, ready := a.st.ps, a.st.playerReady
	a.mu.Unlock()

	st := media.Status{Volume: ps.Volume}
	if !ready {
		return st
	}
	st.CanPlay = true
	st.CanPause = true
	// HasNext covers the temporary play-next run too: while it is pending
	// or current, Next plays it (then resumes the source at its cursor).
	st.CanNext = ps.HasNext()
	st.CanPrevious = len(ps.Queue) > 0 || len(ps.PlayNext) > 0
	switch {
	case ps.Playing && ps.Paused:
		st.State = media.Paused
	case ps.Playing || ps.Loading:
		// Buffering counts as playing: a track is on its way out.
		st.State = media.Playing
	default:
		st.State = media.Stopped
	}
	// Track metadata stays published while the player holds a programme,
	// even when stopped — desktop shells keep showing the last track, like
	// every native player. Current covers the temporary play-next run; the
	// parked fallbacks cover Stop mid-run (the interrupted temporary track)
	// and Stop on the source queue. The stream URL never crosses this
	// boundary: media.Track has no field for it (stream URLs embed auth
	// tokens).
	if t, ok := currentOrParkedTrack(ps); ok {
		dur := secondsDur(ps.Duration)
		if dur <= 0 {
			dur = time.Duration(t.Duration) * time.Second
		}
		st.Track = media.Track{
			ID:       t.ID,
			Title:    t.Title,
			Artist:   t.Artist,
			Album:    t.Album,
			Duration: dur,
		}
		st.Position = secondsDur(ps.Position)
	}
	return st
}

// mediaPlayAction is what the play key should do for a given snapshot.
type mediaPlayAction int

const (
	mediaPlaySelected mediaPlayAction = iota // like the transport play button
	mediaPlayResume                          // paused: toggle back on
	mediaPlayNoop                            // already audible or buffering
	mediaPlayRestart                         // stopped with a retained queue
)

// mediaPlayActionFor maps a player snapshot onto the play-key action.
// Pure so the whole decision matrix is testable without a player.
func mediaPlayActionFor(ps player.State) mediaPlayAction {
	switch {
	case len(ps.Queue) > 0 && ps.Paused:
		return mediaPlayResume
	case ps.Playing || ps.Loading:
		return mediaPlayNoop
	case len(ps.Queue) > 0:
		return mediaPlayRestart
	default:
		return mediaPlaySelected
	}
}

// mediaPauseOp and mediaResumeOp are the definite pause-state operations
// media keys map to. The player's Pause is a toggle — what the transport
// button wants — but media keys must be idempotent: a Pause key pressed
// twice must not resume, and a Play key must never pause. SetPaused gives
// that guarantee atomically: even when the snapshot the decision was made
// from has gone stale by the time the command runs, the outcome is a
// redundant no-op, never an inverted state.
func mediaPauseOp(p *player.Player, ctx context.Context) error  { return p.SetPaused(ctx, true) }
func mediaResumeOp(p *player.Player, ctx context.Context) error { return p.SetPaused(ctx, false) }

// command issues a transport command through the app's playerOp machinery —
// or records it on the test sink when one is installed (ui tests never
// spawn mpv, so they cannot invoke player methods).
func (m *mediaAdapter) command(name string, op func(*player.Player, context.Context) error) {
	if m.transport != nil {
		m.transport(name, op)
		return
	}
	m.app.playerOp(name, op)
}

// Play resumes a paused player; when stopped it restarts the retained
// player queue at the current track — or, if nothing was ever played,
// behaves like the transport play button. While playback is already under
// way it is a no-op — a media key must never restart the queue.
func (m *mediaAdapter) Play(ctx context.Context) error {
	a := m.app
	a.mu.Lock()
	ps, ready := a.st.ps, a.st.playerReady
	a.mu.Unlock()
	if !ready {
		a.setOpErr("player is not available")
		return nil
	}
	switch mediaPlayActionFor(ps) {
	case mediaPlayResume:
		// A definite resume, not the transport's toggle.
		m.command("play", mediaResumeOp)
	case mediaPlayRestart:
		// Stopped with a retained queue (after Stop or at the end of the
		// queue): restart it at the current track.
		a.restartQueueAtCurrentTrack()
	case mediaPlaySelected:
		a.playFrom(0)
	}
	return nil
}

// restartQueueAtCurrentTrack re-hands the retained player queue to the
// player at the track it stopped on — the media-key equivalent of pressing
// play on the row the queue is parked at. It is sequenced exactly like the
// transport's playFrom handover: the playSeq bump marks the restart as the
// newest play request (dropping any resolution still in flight) and lets a
// later transport play supersede it, and the generation captured at decision
// time drops the handover when the connection was re-established since the
// queue's stream URLs were resolved. The queue snapshot carries the stream
// URLs resolved when it was built (the same ones the player already holds),
// so no server round trip is needed.
func (a *App) restartQueueAtCurrentTrack() {
	a.mu.Lock()
	ps, p, ready := a.st.ps, a.st.player, a.st.playerReady
	if !ready || len(ps.Queue) == 0 || ps.Playing || ps.Loading {
		a.mu.Unlock()
		return // a newer transport action already took over, or nothing to play
	}
	idx := ps.Index
	if idx < 0 || idx >= len(ps.Queue) {
		idx = 0
	}
	queue := ps.Queue
	gen := a.st.gen
	a.playSeq++
	seq := a.playSeq
	a.st.resolving = false // any in-flight resolution was just superseded
	a.st.opErr = ""
	a.mu.Unlock()
	a.invalidate()

	// The re-check and handover run off the caller: a media key arrives on a
	// D-Bus goroutine and must not block it on the player.
	go a.handQueueRestart(p, queue, idx, seq, gen)
}

// handQueueRestart re-checks under the lock — like playFrom's resolver, so
// a newer transport play or a reconnect that landed since the snapshot
// supersedes the restart — and hands the retained queue back to the player
// at idx. The re-check and the handover share handoverMu with the other
// programme handovers, so the check is effective rather than a check-to-use
// race. Split from restartQueueAtCurrentTrack so tests can drive the
// staleness re-check deterministically.
func (a *App) handQueueRestart(p *player.Player, queue []player.Track, idx, seq, gen int) {
	a.handoverMu.Lock()
	defer a.handoverMu.Unlock()
	a.mu.Lock()
	stale := seq != a.playSeq || gen != a.st.gen
	a.mu.Unlock()
	if stale {
		return
	}
	if err := a.playQueue(p, queue, idx); err != nil {
		a.setOpErr("play: " + sanitizeErr(err))
	}
}

// Pause pauses playback idempotently: unlike the transport's pause button
// (a toggle), a Pause key on an already paused player must keep it paused.
// SetPaused(true) no-ops when nothing is loaded.
func (m *mediaAdapter) Pause(ctx context.Context) error {
	m.command("pause", mediaPauseOp)
	return nil
}

// PlayPause pauses audible playback; otherwise it does what the play key
// does (resume, restart the retained queue, or start the selected
// playlist). The pause side goes through the definite SetPaused, so like
// Pause and Play it can never invert on a stale snapshot.
func (m *mediaAdapter) PlayPause(ctx context.Context) error {
	a := m.app
	a.mu.Lock()
	ps, ready := a.st.ps, a.st.playerReady
	a.mu.Unlock()
	if !ready {
		a.setOpErr("player is not available")
		return nil
	}
	if mediaPlayActionFor(ps) == mediaPlayNoop {
		// Audible or buffering: a toggle means pause here.
		m.command("playpause", mediaPauseOp)
		return nil
	}
	return m.Play(ctx)
}

// Stop halts playback; the queue is retained so a later media-key Play
// restarts it at the stopped track. Idle players are left alone. A play
// resolution still in flight is invalidated too: while it runs the player
// snapshot still looks idle (nothing handed over yet), so it must widen
// "stopping" — otherwise the queue it is about to hand over would start
// right after the user stopped.
func (m *mediaAdapter) Stop(ctx context.Context) error {
	a := m.app
	a.mu.Lock()
	ps, ready := a.st.ps, a.st.playerReady
	stopping := ready && (ps.Playing || ps.Loading || ps.Paused || a.st.resolving)
	if stopping {
		a.playSeq++ // drop any in-flight play resolution
		a.st.resolving = false
	}
	a.mu.Unlock()
	if !stopping {
		return nil
	}
	// Also sent when only a resolution was in flight: the handover may have
	// just landed, and Player.Stop is a no-op on an idle player.
	m.command("stop", (*player.Player).Stop)
	return nil
}

// Next skips forward; the player no-ops at the end of the queue.
func (m *mediaAdapter) Next(ctx context.Context) error {
	m.command("next", (*player.Player).Next)
	return nil
}

// Previous skips back or restarts the current track.
func (m *mediaAdapter) Previous(ctx context.Context) error {
	m.command("previous", (*player.Player).Previous)
	return nil
}

// secondsDur converts a player-reported second count to a time.Duration.
func secondsDur(s float64) time.Duration {
	return time.Duration(s * float64(time.Second))
}
