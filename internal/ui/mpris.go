package ui

import (
	"context"
	"errors"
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
	var rating int
	var artPath string
	if t, ok := currentOrParkedTrack(ps); ok {
		if meta, known := a.metaByID[t.ID]; known {
			rating, artPath = meta.Rating, a.artFiles[coverIDOf(meta)]
		}
	}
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
	st.CanPrevious = canGoPrevious(ps)
	switch {
	case toggleWouldPause(ps):
		// Buffering counts as playing: a track is on its way out.
		st.State = media.Playing
	case ps.Paused && (ps.Playing || ps.Loading):
		st.State = media.Paused
	default:
		st.State = media.Stopped
	}
	// Track metadata stays published while the player holds a programme,
	// even when stopped — desktop shells keep showing the last track, like
	// every native player. Current covers the temporary play-next run; the
	// parked fallbacks cover Stop mid-run (the interrupted temporary track)
	// and Stop on the source queue. The stream URL never crosses this
	// boundary: media.Track has no field for it (stream URLs embed auth
	// tokens), and art is only ever a local file's path.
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
			Rating:   rating,
			ArtPath:  artPath,
		}
		st.Position = secondsDur(ps.Position)
	}
	return st
}

// mediaPlayAction is what a play request (the media keys, or the transport
// play/pause when not pausing) should do for a given snapshot.
type mediaPlayAction int

const (
	mediaPlaySelected mediaPlayAction = iota // like the transport play button
	mediaPlayResume                          // paused: toggle back on
	mediaPlayNoop                            // already audible or buffering
	mediaPlayRestart                         // stopped with a retained programme
)

// mediaPlayActionFor maps a player snapshot onto the play action.
// Pure so the whole decision matrix is testable without a player.
func mediaPlayActionFor(ps player.State) mediaPlayAction {
	switch {
	case ps.Paused:
		return mediaPlayResume
	case ps.Playing || ps.Loading:
		return mediaPlayNoop
	case hasProgramme(ps):
		return mediaPlayRestart
	default:
		return mediaPlaySelected
	}
}

// mediaPauseOp and mediaResumeOp set the pause state outright instead of
// toggling it, so a command acting on a stale snapshot is at worst a no-op.
func mediaPauseOp(p *player.Player, ctx context.Context) error  { return p.SetPaused(ctx, true) }
func mediaResumeOp(p *player.Player, ctx context.Context) error { return p.SetPaused(ctx, false) }

// Play never restarts playback that is already under way.
func (m *mediaAdapter) Play(ctx context.Context) error {
	m.app.play(m.command)
	return nil
}

// playerCommand issues a transport command by name.
type playerCommand func(name string, op func(*player.Player, context.Context) error)

// play is the shared play action behind the media keys and the transport's
// play/pause control: see mediaAdapter.Play.
func (a *App) play(command playerCommand) {
	ps, ok := a.readyState()
	if !ok {
		return
	}
	switch mediaPlayActionFor(ps) {
	case mediaPlayResume:
		// A definite resume, not a toggle.
		command("play", mediaResumeOp)
	case mediaPlayRestart:
		// Stopped with a retained programme (after Stop or at the end of the
		// queue): restart it at the current track.
		a.restartQueueAtCurrentTrack()
	case mediaPlaySelected:
		a.playFrom(0)
	}
}

// playPause pauses audible playback and otherwise plays (see play). The pause
// side goes through the definite SetPaused, so it can never invert on a stale
// snapshot.
func (a *App) playPause(command playerCommand) {
	ps, ok := a.readyState()
	if !ok {
		return
	}
	if toggleWouldPause(ps) {
		command("pause", mediaPauseOp)
		return
	}
	a.play(command)
}

// toggleWouldPause reports whether play/pause pauses: audible or buffering.
func toggleWouldPause(ps player.State) bool {
	return mediaPlayActionFor(ps) == mediaPlayNoop
}

// readyState returns the player snapshot, or reports the player unavailable.
func (a *App) readyState() (player.State, bool) {
	a.mu.Lock()
	ps, ready := a.st.ps, a.st.playerReady
	a.mu.Unlock()
	if !ready {
		a.setOpErr("player is not available")
	}
	return ps, ready
}

// restartQueueAtCurrentTrack plays the retained programme again at the track
// it stopped on. It isn't a new programme, so the player keeps the queue, any
// armed run and the played record. It is sequenced exactly like the
// transport's playFrom handover: the playSeq bump marks the restart as the
// newest play request (dropping any resolution still in flight) and lets a
// later transport play supersede it, and the generation captured at decision
// time drops the handover when the connection is re-established before it
// lands. The player already holds the resolved stream URLs, so no server round
// trip is needed.
func (a *App) restartQueueAtCurrentTrack() {
	a.mu.Lock()
	ps, p, ready := a.st.ps, a.st.player, a.st.playerReady
	if !ready || !hasProgramme(ps) || ps.Playing || ps.Loading {
		a.mu.Unlock()
		return // a newer transport action already took over, or nothing to play
	}
	gen := a.st.gen
	a.playSeq++
	seq := a.playSeq
	a.st.resolving = false // any in-flight resolution was just superseded
	a.st.opErr = ""
	a.mu.Unlock()
	a.invalidate()

	// The re-check and handover run off the caller: a media key arrives on a
	// D-Bus goroutine and must not block it on the player.
	go a.handQueueRestart(p, seq, gen)
}

// handQueueRestart restarts the retained programme unless a newer play or a
// reconnect superseded it. The check and handover share handoverMu with the
// other programme handovers.
func (a *App) handQueueRestart(p *player.Player, seq, gen int) {
	a.handoverMu.Lock()
	defer a.handoverMu.Unlock()
	a.mu.Lock()
	stale := seq != a.playSeq || gen != a.st.gen
	a.mu.Unlock()
	if stale {
		return
	}
	if err := a.restartProgramme(p); err != nil {
		a.setOpErr("play: " + sanitizeErr(err))
	}
}

// Pause pauses playback; unlike the transport's toggle it never resumes.
func (m *mediaAdapter) Pause(ctx context.Context) error {
	m.command("pause", mediaPauseOp)
	return nil
}

// PlayPause pauses audible playback; otherwise it does what the play key
// does (resume, restart the retained queue, or start the selected playlist).
func (m *mediaAdapter) PlayPause(ctx context.Context) error {
	m.app.playPause(m.command)
	return nil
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

// SetRating rates any track the session knows, through the same optimistic,
// sequenced edit as the UI's own rating controls.
func (m *mediaAdapter) SetRating(ctx context.Context, id string, rating int) error {
	a := m.app
	a.mu.Lock()
	client, gen := a.st.client, a.st.gen
	tr, known := a.metaByID[id]
	a.mu.Unlock()
	switch {
	case client == nil:
		return errors.New("not connected")
	case !known:
		return media.ErrUnknownTrack
	}
	send := a.beginEdit(id, tr, editRating, rating, client, gen)
	if send == nil {
		return nil
	}
	if err := send(ctx); err != nil {
		return errors.New(sanitizeErr(err))
	}
	return nil
}

// command issues a transport command through the app's playerOp, or records
// it on the test sink when one is installed.
func (m *mediaAdapter) command(name string, op func(*player.Player, context.Context) error) {
	if m.transport != nil {
		m.transport(name, op)
		return
	}
	m.app.playerOp(name, op)
}

// secondsDur converts a player-reported second count to a time.Duration.
func secondsDur(s float64) time.Duration {
	return time.Duration(s * float64(time.Second))
}
