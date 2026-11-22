package ui

import (
	"context"
	"maps"
	"time"

	"chameth.com/gmusic/internal/navidrome"
)

// editKind names which metadata field an edit touches.
type editKind int

type editKey struct {
	id   string
	kind editKind
}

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
// (value 1 stars it, 0 unstars it). The edit is gated on the queue
// belonging to the live session and on the track's metadata being known.
// No-ops when nothing is playing or the value changes nothing.
func (a *App) editCurrentTrack(kind editKind, value int) {
	a.mu.Lock()
	id := nowPlayingID(a.st.ps)
	client, gen := a.st.client, a.st.gen
	if client == nil || a.st.playGen != gen || id == "" {
		a.mu.Unlock()
		return
	}
	tr, ok := a.metaByID[id]
	if !ok || !editChangesField(tr, kind, value) {
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	a.editTrack(id, tr, kind, value, client, gen)
}

// editTableRow edits a table row's track. Unlike editCurrentTrack it has no
// playGen gate, only the generation check.
func (a *App) editTableRow(tr navidrome.Track, snapGen int, kind editKind, value int) {
	a.mu.Lock()
	client, gen := a.st.client, a.st.gen
	if client == nil || snapGen != gen || tr.ID == "" || !editChangesField(tr, kind, value) {
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	a.editTrack(tr.ID, tr, kind, value, client, gen)
}

// editChangesField reports whether an edit of the given kind and value
// would change tr: no-op edits must not consume an editSeq slot.
func editChangesField(tr navidrome.Track, kind editKind, value int) bool {
	switch kind {
	case editRating:
		return value >= 0 && value <= 5 && tr.Rating != value
	case editStarred:
		return tr.IsStarred() != (value == 1)
	}
	return false
}

// editTrack applies an edit and sends it to the server in the background
// (see beginEdit).
func (a *App) editTrack(id string, tr navidrome.Track, kind editKind, value int, client *navidrome.Client, gen int) {
	if send := a.beginEdit(id, tr, kind, value, client, gen); send != nil {
		go func() { _ = send(a.ctx) }()
	}
}

// beginEdit applies an edit optimistically and returns the function that
// sends it, reverting on rejection unless a newer edit or session took over;
// nil means nothing to send. client and gen must be read with tr.
func (a *App) beginEdit(
	id string,
	tr navidrome.Track,
	kind editKind,
	value int,
	client *navidrome.Client,
	gen int,
) func(context.Context) error {
	a.mu.Lock()
	// A reconnect that slipped in between the caller's read and here must
	// not let a dead session's edit leak into the new session's index.
	if gen != a.st.gen || a.ctx.Err() != nil {
		a.mu.Unlock()
		return nil
	}
	if fresh, ok := a.metaByID[id]; ok {
		tr = fresh
	}
	if !editChangesField(tr, kind, value) {
		a.mu.Unlock()
		return nil
	}
	prev := tr
	metaRevision := a.metaRevision
	tr = withEditedField(tr, kind, value)
	key := editKey{id: id, kind: kind}
	a.editSeq[key]++
	seq := a.editSeq[key]
	a.editInFlight[key]++
	if a.scanEdits != nil {
		a.scanEdits[key] = true
	}
	a.applyTrackEditLocked(id, tr)
	a.mu.Unlock()
	a.invalidate()

	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, requestTimeout)
		defer cancel()
		var err error
		switch kind {
		case editRating:
			err = client.SetRating(ctx, id, value)
		case editStarred:
			err = client.SetStarred(ctx, id, value == 1)
		}

		a.mu.Lock()
		if a.editInFlight[key]--; a.editInFlight[key] == 0 {
			delete(a.editInFlight, key)
		}
		current := seq == a.editSeq[key] && gen == a.st.gen && a.ctx.Err() == nil
		if current {
			if cur, known := a.metaByID[id]; known {
				// Preserve fresher fields from a refetch or another edit; only
				// this request's field may be healed or rolled back.
				if err == nil && !trackHasEditValue(cur, kind, value) {
					a.applyTrackEditLocked(id, withEditedField(cur, kind, value))
				} else if err != nil && metaRevision == a.metaRevision && trackHasEditValue(cur, kind, value) {
					a.applyTrackEditLocked(id, restoreEditedField(cur, prev, kind))
				}
			}
		}
		a.mu.Unlock()
		if current {
			a.invalidate()
		}
		if current && err != nil {
			a.setOpErr(kind.label() + ": " + sanitizeErr(err))
		}
		return err
	}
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

// restoreEditedField restores the exact prior field value, including the
// original starred timestamp (rather than fabricating a new local timestamp).
func restoreEditedField(tr, prev navidrome.Track, kind editKind) navidrome.Track {
	if kind == editRating {
		tr.Rating = prev.Rating
	} else {
		tr.Starred = prev.Starred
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
	maps.Copy(nextMeta, a.metaByID)
	nextMeta[id] = tr
	a.metaByID = nextMeta
	if a.mixGen != nil {
		a.mixGen.UpdateTrack(tr)
	}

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
