package ui

import (
	"strings"
	"time"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// Playback position persistence ("resume") remembers where the user stood
// when the app last closed and — after the next startup's automatic
// connect — opens that playlist and cues the same track and position,
// paused. Nothing ever auto-plays: the restored queue waits for the user.
//
// The record is scoped to the server and account it was made under: it is
// restored only when the freshly connected credentials match, so one
// account's position can never surface in another's session, and it is
// updated only while the live session's own queue is playing.
//
// The restore rule is strict so a server-side playlist reorder can never
// resume a different song at a stale position: the saved track must still
// sit at the saved index in the freshly fetched playlist. Anything else —
// a moved, replaced or vanished track — resets the restore to the playlist
// start. A vanished playlist skips the restore entirely.
//
// Recording follows the player's snapshots (like scrobbling). Saves are
// throttled while only the seconds advance (at most one position write per
// resume interval); every change of the restore point itself — playlist or
// track — is flushed immediately, and shutdown folds the player's freshest
// snapshot into the final config flush, so closing the window loses at
// most one position interval.

// defaultResumeSaveInterval bounds how often a moving playback position is
// written to the config file. New copies it into the App so tests can
// shrink it.
const defaultResumeSaveInterval = 5 * time.Second

// sameAccount reports whether a saved resume record belongs to the given
// credentials. Server URLs compare ignoring a trailing slash — the only
// difference a manual settings edit typically introduces.
func sameAccount(r *config.Resume, creds config.Config) bool {
	if r == nil {
		return false
	}
	return strings.TrimRight(r.ServerURL, "/") == strings.TrimRight(creds.ServerURL, "/") &&
		r.Username == creds.Username
}

// resumeRecordLocked folds one player snapshot into the resume record
// (a.st.creds.Resume). It records only while the queue the player is
// running was resolved by the live session AND belongs to a known playlist
// — a queue left over from an older session has no trustworthy playlist
// identity and would persist cross-session confusion. Call with a.mu held.
// It reports whether the record changed, and whether that change moved the
// restore point itself (playlist or track) rather than just the seconds
// within it.
func (a *App) resumeRecordLocked(ps player.State) (changed, moved bool) {
	if !a.sessionOwnsQueue() || a.st.playPlaylist == "" {
		return false, false
	}
	if ps.PlayNextActive {
		// A temporary play-next track is current — or was, before a stop
		// mid-run (PlayNextActive deliberately survives the stop, while
		// Current()'s temp flag does not): Queue[Index] is not loaded and
		// the source cursor has not played. Recording it — with the
		// temporary track's position, no less — would corrupt the source's
		// resume point, so skip until the run drains and the source
		// resumes at its cursor.
		return false, false
	}
	if ps.Index < 0 || ps.Index >= len(ps.Queue) {
		return false, false
	}
	id := ps.Queue[ps.Index].ID
	if id == "" {
		return false, false
	}
	pos := ps.Position
	if pos < 0 {
		pos = 0
	}
	r := &config.Resume{
		ServerURL:    a.st.creds.ServerURL,
		Username:     a.st.creds.Username,
		PlaylistID:   a.st.playPlaylist,
		TrackIndex:   ps.Index,
		TrackID:      id,
		PositionSecs: pos,
	}
	old := a.st.creds.Resume
	if old != nil && *old == *r {
		return false, false
	}
	moved = old == nil || old.PlaylistID != r.PlaylistID ||
		old.TrackIndex != r.TrackIndex || old.TrackID != r.TrackID
	a.st.creds.Resume = r
	return true, moved
}

// resumeTick folds one player snapshot into the resume record and
// schedules its persistence. Called from watchPlayer only. It never blocks
// on disk while holding the state lock: a moved restore point (new
// playlist or track) is flushed right after unlocking, a moving position
// is throttled through resumeSaveTimer.
func (a *App) resumeTick(ps player.State) {
	a.mu.Lock()
	changed, moved := a.resumeRecordLocked(ps)
	if changed && !moved && !a.resumeSavePending {
		a.resumeSavePending = true
		a.resumeSaveTimer = time.AfterFunc(a.resumeSaveInterval, a.resumeSaveFlush)
	}
	a.mu.Unlock()
	if changed && moved {
		a.saveConfig()
	}
}

// resumeSaveFlush runs on a timer goroutine: the throttled position save.
// saveConfig is a no-op once shutdown has begun, and shutdown stops this
// timer anyway, so no flush outlives the window.
func (a *App) resumeSaveFlush() {
	a.mu.Lock()
	a.resumeSavePending = false
	a.resumeSaveTimer = nil
	a.mu.Unlock()
	a.saveConfig()
}

// foldFinalResumeLocked captures the player's freshest position into the
// resume record for shutdown's final config flush. The player is still
// alive at this point (shutdown closes it afterwards), so its last
// snapshot is at most one snapshot interval behind the moment the window
// closed. Call with a.mu held.
func (a *App) foldFinalResumeLocked(p *player.Player) {
	if p == nil || !a.st.playerReady {
		return
	}
	a.resumeRecordLocked(p.Snapshot())
}

// resumeSelectionLocked picks the sidebar index a pending resume record
// restores into, right after a fresh session's playlist list has landed.
// It reports ok=false — leaving the default selection — when there is
// nothing to restore: no pending record, a record for another server or
// account, a player that already carries a queue this run (a reconnect
// must never interrupt running playback to re-cue — a temporary play-next
// run the user armed is playback in progress too), or a playlist that no
// longer exists (which also consumes the stale record). Call with a.mu
// held.
func (a *App) resumeSelectionLocked(pls []navidrome.Playlist) (index int, ok bool) {
	r := a.resumePending
	if r == nil || !sameAccount(r, a.st.creds) ||
		len(a.st.ps.Queue) > 0 || a.st.ps.PlayNextActive {
		return 0, false
	}
	for i, p := range pls {
		if p.ID == r.PlaylistID {
			return i, true
		}
	}
	a.resumePending = nil // the saved playlist is gone; nothing to restore
	return 0, false
}

// cueResumeTry performs the cued restore for the pending resume record.
// It runs whenever one of its preconditions may just have become true —
// the resume playlist's tracks finished loading, the player finished
// starting — and re-checks everything under the lock, so extra calls are
// harmless. If the player is still starting up it nudges ensurePlayer and
// stays pending; the ensurePlayer success path calls back.
func (a *App) cueResumeTry() {
	a.mu.Lock()
	r := a.resumePending
	switch {
	case r == nil || !sameAccount(r, a.st.creds):
		a.mu.Unlock()
		return
	case len(a.st.ps.Queue) > 0 || a.st.ps.PlayNextActive:
		// Something already played this run (or a temporary play-next run
		// the user armed is in progress) — the restore moment has passed.
		// Drop the pending record so it can never clobber later playback
		// (e.g. when the saved playlist is merely re-selected).
		a.resumePending = nil
		a.mu.Unlock()
		return
	case a.st.selectedID != r.PlaylistID || len(a.st.tracks) == 0:
		a.mu.Unlock()
		return
	}
	p, ready := a.st.player, a.st.playerReady
	if !ready {
		a.mu.Unlock()
		a.ensurePlayer() // no-op while an attempt is already in flight
		return
	}
	// Strict restore rule: the saved song must still sit at the saved
	// index; otherwise the playlist changed under us and the restore
	// resets to the playlist start.
	index, pos := 0, 0.0
	if r.TrackIndex >= 0 && r.TrackIndex < len(a.st.tracks) &&
		a.st.tracks[r.TrackIndex].ID == r.TrackID {
		index, pos = r.TrackIndex, r.PositionSecs
	}
	if pos < 0 {
		pos = 0
	}
	tracks := a.st.tracks
	plID := r.PlaylistID
	tracksSeq := a.tracksSeq
	gen := a.st.gen
	a.playSeq++ // the cue is a queue handover: a newer play supersedes it
	seq := a.playSeq
	a.st.opErr = ""
	a.mu.Unlock()
	a.invalidate()

	go func() {
		a.mu.Lock()
		queue, resErr := a.resolveQueueLocked(a.st.client, tracks)
		a.mu.Unlock()
		if resErr != nil {
			a.setOpErr("resume: stream " + sanitizeErr(resErr))
			return
		}
		// Serialized against the play and play-next handovers with the
		// staleness re-check inside the same critical section — the cued
		// restore must never land behind (or in front of) a handover it was
		// decided against. The state lock is never held across the blocking
		// player IPC.
		a.handoverMu.Lock()
		a.mu.Lock()
		stale := seq != a.playSeq || tracksSeq != a.tracksSeq || gen != a.st.gen
		if !stale {
			// The handover will go ahead: this queue belongs to this
			// session and to the saved playlist, so recording and
			// scrobbling may treat it as the live queue from now on.
			a.st.playGen = gen
			a.st.playPlaylist = r.PlaylistID
			a.resumePending = nil // consumed: this handover owns the restore
		}
		a.mu.Unlock()
		if stale {
			a.handoverMu.Unlock()
			return
		}
		err := a.cueQueue(p, queue, index, pos)
		a.handoverMu.Unlock()
		if err != nil {
			a.setOpErr("resume: " + sanitizeErr(err))
			return
		}
		a.log.Info("restored saved playback position", "playlist", plID, "index", index, "position_s", int(pos+0.5))
	}()
}
