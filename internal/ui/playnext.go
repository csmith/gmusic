// Temporary play-next queueing: the track table's per-row Queue action and
// the search overlay's Queue button append tracks to the player's temporary
// FIFO run (player.PlayNext) without disturbing the source queue — once the
// run drains, the source continues at its preserved cursor. Stream URLs are
// resolved once per track through the session cache, exactly like playFrom,
// and the tracks' metadata joins the session index so album art, the
// transport bar's heart/stars and edits treat temporary tracks like any
// other (playlists refetched later merge over the index, so the entries
// survive until the session ends).
//
// Appends are serialized onto one pump goroutine (pnCh) so rapid clicks
// reach the player in click order, and each handover carries the connection
// generation it was resolved under plus the app's play handover counter at
// click time: a reconnect drops it wholesale, and a Play or Cue that
// intervened after the click rejects it, so a stale temporary track can
// never follow a programme it was not queued for. The staleness checks and
// the handover itself run under handoverMu — the same critical section the
// Play/Cue handovers use — so the checks are effective rather than a
// check-to-use race. Nothing about the run is persisted — it lives in the
// player engine only, and the resume record skips it while it is active
// (see resume.go).
package ui

import (
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// pnAppend is one serialized play-next handover.
type pnAppend struct {
	tracks []player.Track
	gen    int // connection generation the URLs were resolved under
	// playSeq is the app's play handover counter when the click happened.
	// A Play or Cue bumps it before anything reaches the player, so a
	// mismatch at apply time means the programme this run was meant to
	// extend has been replaced.
	playSeq int
}

// pnAppendQueue bounds the handovers that may pile up while the player is
// stuck; a full channel surfaces an error instead of blocking the frame.
const pnAppendQueue = 32

// queueTracksNext appends tracks to the player's temporary play-next run.
// snapGen must be the connection generation the caller read the tracks
// under (the same pattern as editTableRow); a newer session drops the
// append wholesale. Frame goroutine; the handover itself happens on the
// pump goroutine.
func (a *App) queueTracksNext(tracks []navidrome.Track, snapGen int) {
	a.mu.Lock()
	client, gen := a.st.client, a.st.gen
	if client == nil || snapGen != gen || len(tracks) == 0 {
		a.mu.Unlock()
		return
	}
	playSeq := a.playSeq
	queue, err := a.resolveQueueLocked(client, tracks)
	if err == nil {
		// Temporary tracks join the session metadata index so the sidebar
		// art and the transport bar's metadata follow them; no metadata
		// revision bump — nothing was refetched from the server.
		a.indexSessionTracksLocked(tracks)
	}
	a.mu.Unlock()
	if err != nil {
		a.setOpErr("queue: " + sanitizeErr(err))
		return
	}
	select {
	case a.pnCh <- pnAppend{tracks: queue, gen: gen, playSeq: playSeq}:
	default:
		a.setOpErr("queue: player is not accepting tracks")
	}
}

// pumpPlayNext applies play-next handovers one at a time, in request
// order. It exits at shutdown.
func (a *App) pumpPlayNext() {
	for {
		select {
		case <-a.ctx.Done():
			return
		case req := <-a.pnCh:
			a.applyPlayNext(req)
		}
	}
}

// applyPlayNext hands one append to the player. A handover whose session
// died, whose programme was replaced by a Play/Cue, or whose queue the
// live session does not own is dropped: the run it was meant to extend is
// gone or not this session's business. The checks and the handover share
// handoverMu with the Play/Cue handovers, so a check that passes cannot be
// overtaken by a programme replacement that lands mid-handover — the
// replacement waits, then supersedes the whole programme cleanly.
func (a *App) applyPlayNext(req pnAppend) {
	a.handoverMu.Lock()
	defer a.handoverMu.Unlock()

	a.mu.Lock()
	p, ready := a.st.player, a.st.playerReady
	sourceEmpty := len(a.st.ps.Queue) == 0 && len(a.st.ps.PlayNext) == 0
	stale := !ready || a.ctx.Err() != nil ||
		req.gen != a.st.gen || req.playSeq != a.playSeq ||
		(!sourceEmpty && a.st.playGen != a.st.gen)
	if stale {
		a.mu.Unlock()
		return
	}
	if sourceEmpty && a.st.playGen != a.st.gen {
		// The watcher snapshot can lag an already committed Play/Cue.
		// Never erase the playlist origin of a programme we already own.
		// A queued-only programme is a programme like any other: this
		// session resolved the tracks, so from here on scrobbling, album
		// art and transport edits treat the run as the live session's
		// queue. It has no playlist origin, so the resume record is left
		// alone.
		a.st.playGen = a.st.gen
		a.st.playPlaylist = ""
	}
	a.mu.Unlock()

	if err := a.playNextHandover(p, req.tracks); err != nil {
		if a.ctx.Err() == nil {
			a.setOpErr("queue: " + sanitizeErr(err))
		}
		return
	}
	if len(req.tracks) == 1 {
		a.log.Info("track queued to play next", "track", req.tracks[0].ID, "title", req.tracks[0].Title)
	} else {
		a.log.Info("tracks queued to play next", "count", len(req.tracks))
	}
}
