// Track edits: the transport bar's heart and stars are interactive. An
// edit applies optimistically to the session metadata and the visible
// table rows, is sent to the server asynchronously, and reverts both when
// the server rejects it — unless a newer edit or a newer session has since
// taken over, in which case the stale result is dropped wholesale.
package ui

import (
	"context"
	"time"

	"chameth.com/gmusic/internal/navidrome"
)

// editKind names which metadata field an edit touches.
type editKind int

const (
	editRating editKind = iota
	editStarred
)

func (k editKind) label() string {
	if k == editRating {
		return "rating"
	}
	return "loved"
}

// editCurrentTrack changes the playing track's rating (0–5) or loved state
// (value 1 stars it, 0 unstars it). The optimistic application happens
// under the lock; the request runs elsewhere. No-ops when nothing is
// playing, the metadata is unknown, the value does not change anything, or
// the queue belongs to an older session.
func (a *App) editCurrentTrack(kind editKind, value int) {
	a.mu.Lock()
	id := nowPlayingID(a.st.ps)
	client, gen := a.st.client, a.st.gen
	if client == nil || a.st.playGen != gen || id == "" {
		a.mu.Unlock()
		return
	}
	tr, ok := a.metaByID[id]
	if !ok {
		a.mu.Unlock()
		return
	}
	switch kind {
	case editRating:
		if value < 0 || value > 5 || tr.Rating == value {
			a.mu.Unlock()
			return
		}
	case editStarred:
		if tr.IsStarred() == (value == 1) {
			a.mu.Unlock()
			return
		}
	default:
		a.mu.Unlock()
		return
	}
	prev := tr
	tr = withEditedField(tr, kind, value)
	a.editSeq++
	seq := a.editSeq
	a.applyTrackEditLocked(id, tr)
	a.mu.Unlock()
	a.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, requestTimeout)
		defer cancel()
		var err error
		switch kind {
		case editRating:
			err = client.SetRating(ctx, id, value)
		case editStarred:
			err = client.SetStarred(ctx, id, value == 1)
		}

		a.mu.Lock()
		current := seq == a.editSeq && gen == a.st.gen && a.ctx.Err() == nil
		if current {
			if cur, known := a.metaByID[id]; known && cur != tr {
				// A track-list refetch replaced the metadata while the
				// request was on the wire. Its rows are the server's own
				// fresher answer, so a stale local snapshot must never
				// clobber them wholesale. An accepted edit whose value the
				// refetch does not show yet (it raced the server's own
				// processing of the edit) re-applies just the edited field
				// on top of the fresh row; a rejected one needs nothing —
				// the fresh rows already carry the server's unchanged value.
				if err == nil && !trackHasEditValue(cur, kind, value) {
					a.applyTrackEditLocked(id, withEditedField(cur, kind, value))
				}
			} else if err != nil {
				// Rejected and the optimistic value is still displayed:
				// undo it everywhere it was applied.
				a.applyTrackEditLocked(id, prev)
			}
		}
		a.mu.Unlock()
		if current && err != nil {
			a.setOpErr(kind.label() + ": " + sanitizeErr(err))
		}
	}()
}

// withEditedField returns tr with the given edit applied. The starred case
// stamps a fabricated local timestamp purely as a boolean UI
// representation: only its presence matters (IsStarred), it is never
// displayed as a time anywhere, and the next server refetch replaces it
// with the authoritative value.
func withEditedField(tr navidrome.Track, kind editKind, value int) navidrome.Track {
	switch kind {
	case editRating:
		tr.Rating = value
	case editStarred:
		if value == 1 {
			tr.Starred = time.Now().UTC().Format(time.RFC3339)
		} else {
			tr.Starred = ""
		}
	}
	return tr
}

// trackHasEditValue reports whether tr already carries the value an edit
// of the given kind would set.
func trackHasEditValue(tr navidrome.Track, kind editKind, value int) bool {
	if kind == editRating {
		return tr.Rating == value
	}
	return tr.IsStarred() == (value == 1)
}

// applyTrackEditLocked replaces the session metadata index and the visible
// table rows with the given version of the track. Both structures are
// rebuilt rather than mutated in place, so frames copying state under the
// lock never observe a half-applied edit. Call with a.mu held.
func (a *App) applyTrackEditLocked(id string, tr navidrome.Track) {
	nextMeta := make(map[string]navidrome.Track, len(a.metaByID))
	for key, v := range a.metaByID {
		nextMeta[key] = v
	}
	nextMeta[id] = tr
	a.metaByID = nextMeta

	if n := len(a.st.tracks); n > 0 {
		next := make([]navidrome.Track, n)
		copy(next, a.st.tracks)
		changed := false
		for i := range next {
			if next[i].ID == id {
				next[i] = tr
				changed = true
			}
		}
		if changed {
			a.st.tracks = next
		}
	}
}
