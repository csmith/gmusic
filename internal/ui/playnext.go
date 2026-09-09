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
// generation it was resolved under: a reconnect drops it wholesale, so a
// stale temporary track can never follow a new session's programme.
// Nothing about the run is persisted — it lives in the player engine only,
// and the resume record skips it while it is active (see resume.go).
package ui

import (
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// pnAppend is one serialized play-next handover.
type pnAppend struct {
	tracks []player.Track
	gen    int // connection generation the URLs were resolved under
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
	case a.pnCh <- pnAppend{tracks: queue, gen: gen}:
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
// died between the click and here is dropped: the queue it was meant to
// join is gone (a Play replaced it, or the old session ended).
func (a *App) applyPlayNext(req pnAppend) {
	a.mu.Lock()
	p, ready := a.st.player, a.st.playerReady
	stale := !ready || req.gen != a.st.gen
	a.mu.Unlock()
	if stale {
		return
	}
	if err := a.playNextHandover(p, req.tracks); err != nil && a.ctx.Err() == nil {
		a.setOpErr("queue: " + sanitizeErr(err))
	}
}
