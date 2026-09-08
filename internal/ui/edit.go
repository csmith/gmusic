// Track edits: the transport bar's heart and stars and every track table
// row's heart and stars are interactive. An edit applies optimistically to
// the session metadata and the visible table rows, is sent to the server
// asynchronously, and reverts both when the server rejects it — unless a
// newer edit or a newer session has since taken over, in which case the
// stale result is dropped wholesale.
package ui

import (
	"context"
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

// editTableRow changes the track shown in table row i (the loved heart and
// rating stars are clickable in every row). The optimistic application and
// sequencing are the transport bar's: applied under the lock, sent
// asynchronously, reverted on rejection unless a newer edit or a newer
// session has taken over. Unlike editCurrentTrack there is no playGen gate
// — the table exists whenever a session is live — but the same generation
// sequencing drops an in-flight result whose session died.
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

// editTrack applies the edit optimistically under the lock and sends it to
// the server asynchronously, reverting both on rejection — unless a newer
// edit or a newer session has since taken over, in which case the stale
// result is dropped wholesale. client and gen must have been read under the
// lock together with tr.
func (a *App) editTrack(id string, tr navidrome.Track, kind editKind, value int, client *navidrome.Client, gen int) {
	a.mu.Lock()
	// A reconnect that slipped in between the caller's read and here must
	// not let a dead session's edit leak into the new session's index.
	if gen != a.st.gen || a.ctx.Err() != nil {
		a.mu.Unlock()
		return
	}
	if fresh, ok := a.metaByID[id]; ok {
		tr = fresh
	}
	if !editChangesField(tr, kind, value) {
		a.mu.Unlock()
		return
	}
	prev := tr
	metaRevision := a.metaRevision
	tr = withEditedField(tr, kind, value)
	key := editKey{id: id, kind: kind}
	a.editSeq[key]++
	seq := a.editSeq[key]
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
		current := seq == a.editSeq[editKey{id: id, kind: kind}] && gen == a.st.gen && a.ctx.Err() == nil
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
func editFieldValue(tr navidrome.Track, kind editKind) int {
	if kind == editRating {
		return tr.Rating
	}
	if tr.IsStarred() {
		return 1
	}
	return 0
}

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
