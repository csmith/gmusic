package ui

import (
	"chameth.com/gmusic/internal/player"
)

// playTracker folds observed player snapshots into at-most-once log events,
// one occurrence per player PlaySeq. Seeks, volume changes and prefetching are
// deliberately not logged.
// All fields are guarded by a.mu; playlogTickLocked runs on the watchPlayer
// goroutine.
type playTracker struct {
	seq        uint64 // player PlaySeq of the observed play occurrence
	seen       bool   // any snapshot processed since the last player reset
	playLogged bool   // this occurrence's play has been announced
	errLogged  bool   // this occurrence's playback failure has been logged
	errCarried string // failure text already on display when the occurrence started
	paused     bool   // the previous observation showed the current track paused
	active     bool   // the previous observation had a current track
	lastID     string // track id of the last current track (for the stop line)
}

// playlogTick folds one player snapshot into the playback log. Called from
// watchPlayer only.
func (a *App) playlogTick(ps player.State) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.playlogTickLocked(ps)
}

// playlogTickLocked is the tracker's state machine. Call with a.mu held.
func (a *App) playlogTickLocked(ps player.State) {
	p := &a.plog
	tr, temp, ok := ps.Current()
	active := ok && (ps.Playing || ps.Paused || ps.Loading)

	// A PlaySeq change — or the first snapshot after a player reset —
	// starts a new play occurrence. The paused flag deliberately survives
	// the boundary: a track replaced while paused (Next during a pause)
	// continues the same pause into the new occurrence. An error already
	// on display at the boundary belongs to the previous occurrence (the
	// player keeps State.Error until a load succeeds) and must not be
	// re-reported for this one.
	if !p.seen || ps.PlaySeq != p.seq {
		p.seen, p.seq = true, ps.PlaySeq
		p.playLogged, p.errLogged = false, false
		p.errCarried = ps.Error
	}
	if ps.Error == "" {
		p.errCarried = "" // the carried error is gone; later failures are this occurrence's own
	}

	// Genuinely playing: loaded, unpaused and error-free — the same gate
	// the now-playing scrobble uses, so a failed load is never mistaken
	// for playback and a cued, paused restore stays silent until resumed.
	playing := ok && ps.Playing && !ps.Paused && !ps.Loading && ps.Error == ""

	switch {
	case playing && !p.playLogged:
		p.playLogged = true
		p.paused = false
		a.logPlayStartedLocked(ps, tr, temp)
	case playing:
		// A later snapshot of an announced occurrence: only emerging from
		// an observed pause is worth a line.
		if p.paused {
			a.log.Info("playback resumed", "track", tr.ID)
		}
		p.paused = false
	case ok && ps.Paused && p.playLogged && !p.paused:
		p.paused = true
		a.log.Info("playback paused", "track", tr.ID)
	}

	// Going idle ends the stretch of activity: one stop line per stretch,
	// only for something that was reported playing, and never when a
	// playback failure is on display (its own line explains the silence).
	if active {
		p.active, p.lastID = true, tr.ID
	} else if p.active && p.playLogged {
		p.active = false
		if ps.Error == "" {
			a.log.Info("playback stopped", "track", p.lastID)
		}
	} else {
		p.active = false
	}

	// Failures are per occurrence: a load that failed after starting logs
	// once, and the next occurrence gets a fresh chance — without
	// re-reporting the failure that was still on display at its start.
	if ps.Error != "" && ps.Error != p.errCarried && !p.errLogged {
		p.errLogged = true
		a.log.Warn("playback failed", "err", ps.Error)
	}
}

// logPlayStartedLocked emits an occurrence's single "track playing" line:
// who is playing, where in the programme it sits, and (for source tracks)
// the playlist the queue came from. Call with a.mu held.
func (a *App) logPlayStartedLocked(ps player.State, tr player.Track, temp bool) {
	dur := ps.Duration
	if dur <= 0 {
		dur = float64(tr.Duration)
	}
	attrs := []any{
		"track", tr.ID,
		"title", tr.Title,
		"artist", tr.Artist,
		"temp", temp,
	}
	if dur > 0 {
		attrs = append(attrs, "duration_s", int(dur+0.5))
	}
	if temp {
		attrs = append(attrs, "index", ps.PlayNextPos, "queue_len", len(ps.PlayNext))
	} else {
		attrs = append(attrs, "index", ps.Index, "queue_len", len(ps.Queue))
		if a.st.playPlaylist != "" {
			attrs = append(attrs, "playlist", a.st.playPlaylist)
		}
	}
	a.log.Info("track playing", attrs...)
}
