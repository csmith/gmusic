package ui

import (
	"strings"

	"chameth.com/gmusic/internal/player"
	"testing"
	"time"

	"chameth.com/gmusic/internal/navidrome"
)

// editRatingOf reads the optimistic rating of track t1 from both places it
// is applied to: the session metadata index and the visible table rows.
func editRatingOf(a *App) (meta int, row int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	meta = a.metaByID["t1"].Rating
	for _, tr := range a.st.tracks {
		if tr.ID == "t1" {
			row = tr.Rating
		}
	}
	return meta, row
}

func editStarredOf(a *App) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.metaByID["t1"].IsStarred()
}

func TestEditRatingAppliesAndPersists(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	a.editCurrentTrack(editRating, 4)

	// The optimistic application is immediate, in both the metadata index
	// and the visible table rows, and is reflected in the next snapshot.
	if meta, row := editRatingOf(a); meta != 4 || row != 4 {
		t.Fatalf("rating after edit: meta=%d row=%d, want 4/4", meta, row)
	}
	a.snapshotState()
	if a.snap.curMeta.Rating != 4 {
		t.Errorf("snapshot rating = %d, want 4", a.snap.curMeta.Rating)
	}

	waitFor(t, "setRating request", func() bool { return s.ratingRequests.Load() == 1 })
	if log := s.editLogCopy(); len(log) != 1 || log[0] != (editRec{kind: "rating", id: "t1", rating: 4}) {
		t.Errorf("edit log = %+v, want one rating t1=4", log)
	}
	time.Sleep(20 * time.Millisecond)
	if stateOf(a, func(st *state) bool { return st.opErr != "" }) {
		t.Error("op error set for a successful edit")
	}
}

func TestEditRatingRevertsOnFailure(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	a.editCurrentTrack(editRating, 4)
	waitFor(t, "first rating stored", func() bool { return s.ratingRequests.Load() == 1 })

	s.setFailRating(true)
	a.editCurrentTrack(editRating, 2)
	if meta, row := editRatingOf(a); meta != 2 || row != 2 {
		t.Fatalf("optimistic rating = %d/%d, want 2/2", meta, row)
	}

	waitFor(t, "revert after rejection", func() bool {
		meta, row := editRatingOf(a)
		return meta == 4 && row == 4
	})
	waitFor(t, "op error surfaced", func() bool {
		return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "rating") })
	})
}

func TestEditStarredToggleAndFailureRevert(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	// Love the track: optimistic starred state and a star request.
	a.editCurrentTrack(editStarred, 1)
	if !editStarredOf(a) {
		t.Fatal("track not starred after the edit")
	}
	waitFor(t, "star request", func() bool { return s.starRequests.Load() == 1 })
	if log := s.editLogCopy(); len(log) != 1 || log[0].kind != "star" || log[0].id != "t1" {
		t.Errorf("edit log = %+v, want one star of t1", log)
	}

	// Unloving against a failing server reverts to loved.
	s.setFailStar(true)
	a.editCurrentTrack(editStarred, 0)
	if editStarredOf(a) {
		t.Fatal("optimistic unstar did not apply")
	}
	waitFor(t, "revert to loved", func() bool { return editStarredOf(a) })
	waitFor(t, "loved op error surfaced", func() bool {
		return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "loved") })
	})
	if log := s.editLogCopy(); len(log) != 2 || log[1].kind != "unstar" {
		t.Errorf("second edit = %+v, want unstar", log[1:])
	}
}

// TestEditStaleResultDropped covers the race handling: while edit A sits on
// the wire, edit B supersedes it; when A finally succeeds it must neither
// revert B's value nor raise an error.
func TestEditStaleResultDropped(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	gate := s.queueEditResponse()
	a.editCurrentTrack(editRating, 4)
	waitFor(t, "edit A parked", func() bool { return s.ratingRequests.Load() == 1 })

	a.editCurrentTrack(editRating, 5)
	waitFor(t, "edit B completed", func() bool { return s.ratingRequests.Load() == 2 })
	if meta, _ := editRatingOf(a); meta != 5 {
		t.Fatalf("rating after edit B = %d, want 5", meta)
	}

	gate <- true // edit A lands, stale: it must change nothing
	time.Sleep(30 * time.Millisecond)
	if meta, _ := editRatingOf(a); meta != 5 {
		t.Errorf("stale edit changed the rating to %d, want 5 kept", meta)
	}
	if stateOf(a, func(st *state) bool { return st.opErr != "" }) {
		t.Error("stale successful edit produced an op error")
	}
}

// TestEditDroppedOnReconnect checks that a rejection landing after a
// reconnect neither reverts (the metadata index is gone) nor errors.
func TestEditDroppedOnReconnect(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	gate := s.queueEditResponse()
	s.setFailRating(true)
	a.editCurrentTrack(editRating, 4)
	waitFor(t, "edit parked", func() bool { return s.ratingRequests.Load() == 1 })

	a.mu.Lock()
	a.st.gen++ // a reconnect commits while the edit is in flight
	a.resetSessionLocked()
	a.st.playlists = nil
	a.mu.Unlock()
	gate <- true
	time.Sleep(30 * time.Millisecond)

	if stateOf(a, func(st *state) bool { return st.opErr != "" }) {
		t.Error("stale rejection surfaced an op error after reconnect")
	}
	if _, ok := func() (navidrome.Track, bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		tr, ok := a.metaByID["t1"]
		return tr, ok
	}(); ok {
		t.Error("metadata survived the session reset")
	}
}

func TestEditRejectTrackADoesNotRollbackTrackB(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)
	a.mu.Lock()
	rows := append([]navidrome.Track(nil), a.st.tracks...)
	gen := a.st.gen
	origA := rows[0].Rating
	a.mu.Unlock()
	gate := s.queueEditResponse()
	s.setFailRating(true)
	a.editTableRow(rows[0], gen, editRating, 4)
	waitFor(t, "track A request", func() bool { return s.ratingRequests.Load() == 1 })
	// Independent track B edit must survive A's rejection.
	s.setFailRating(false)
	a.editTableRow(rows[1], gen, editRating, 5)
	waitFor(t, "track B request", func() bool { return s.ratingRequests.Load() == 2 })
	gate <- false
	waitFor(t, "track A rejection", func() bool { return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "rating") }) })
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.metaByID[rows[0].ID].Rating != origA {
		t.Errorf("track A rating = %d, want rollback to %d", a.metaByID[rows[0].ID].Rating, origA)
	}
	if a.metaByID[rows[1].ID].Rating != 5 {
		t.Errorf("track B rating = %d, want independent edit 5", a.metaByID[rows[1].ID].Rating)
	}
}

func TestEditRejectRatingPreservesConcurrentLoved(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)
	a.mu.Lock()
	origRating := a.metaByID["t1"].Rating
	a.mu.Unlock()
	gate := s.queueEditResponse()
	s.setFailRating(true)
	a.editCurrentTrack(editRating, 4)
	waitFor(t, "rating request", func() bool { return s.ratingRequests.Load() == 1 })
	a.editCurrentTrack(editStarred, 1)
	waitFor(t, "loved request", func() bool { return s.starRequests.Load() == 1 })
	gate <- false
	waitFor(t, "rating rejection", func() bool { return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "rating") }) })
	if !editStarredOf(a) {
		t.Error("rejected rating cleared concurrent loved edit")
	}
	if got, _ := editRatingOf(a); got != origRating {
		t.Errorf("rating after rejection = %d, want %d", got, origRating)
	}
}

func TestEditStarRollbackPreservesExactTimestamp(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)
	const stamp = "2024-01-02T03:04:05Z"
	a.mu.Lock()
	tr := a.metaByID["t1"]
	tr.Starred = stamp
	a.metaByID["t1"] = tr
	a.st.tracks[0].Starred = stamp
	a.mu.Unlock()
	gate := s.queueEditResponse()
	s.setFailStar(true)
	a.editCurrentTrack(editStarred, 0)
	waitFor(t, "unstar request", func() bool { return s.starRequests.Load() == 1 })
	gate <- false
	waitFor(t, "star rejection", func() bool { return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "loved") }) })
	a.mu.Lock()
	defer a.mu.Unlock()
	if got := a.metaByID["t1"].Starred; got != stamp {
		t.Errorf("star timestamp = %q, want %q", got, stamp)
	}
}

func TestEditDisplayedRowUsesIDAfterReorder(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)
	a.mu.Lock()
	displayed := a.st.tracks[0]
	a.st.tracks[0], a.st.tracks[1] = a.st.tracks[1], a.st.tracks[0]
	gen := a.st.gen
	a.mu.Unlock()
	a.editTableRow(displayed, gen, editRating, 4)
	waitFor(t, "reordered row edit", func() bool { return s.ratingRequests.Load() == 1 })
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.metaByID[displayed.ID].Rating != 4 {
		t.Errorf("edited row by position, metadata rating=%d", a.metaByID[displayed.ID].Rating)
	}
}

func TestEditDisplayedRowOldGenerationNoRequest(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)
	a.mu.Lock()
	row, gen := a.st.tracks[0], a.st.gen
	a.st.gen++
	a.mu.Unlock()
	a.editTableRow(row, gen, editRating, 4)
	time.Sleep(20 * time.Millisecond)
	if s.ratingRequests.Load() != 0 {
		t.Error("old-generation displayed row produced request")
	}
}

func TestEditRejectDoesNotClobberSameValueRefetch(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)
	gate := s.queueEditResponse()
	s.setFailRating(true)
	a.editCurrentTrack(editRating, 4)
	waitFor(t, "edit parked", func() bool { return s.ratingRequests.Load() == 1 })
	// Refetch returns the same optimistic rating but authoritative newer fields.
	a.mu.Lock()
	fresh := []navidrome.Track{{ID: "t1", Title: "One", Rating: 4, PlayCount: 99}, {ID: "t2", Title: "Two"}}
	a.st.tracks = fresh
	a.indexTracksLocked(fresh)
	a.mu.Unlock()
	gate <- false
	waitFor(t, "rejection", func() bool { return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "rating") }) })
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.metaByID["t1"].Rating != 4 || a.metaByID["t1"].PlayCount != 99 {
		t.Errorf("same-value refetch clobbered: %+v", a.metaByID["t1"])
	}
}

func TestEditGatedWithoutSessionOrValue(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	// A queue from an older session (playGen stale) cannot be edited.
	a.mu.Lock()
	a.st.gen++
	a.mu.Unlock()
	a.editCurrentTrack(editRating, 3)
	time.Sleep(20 * time.Millisecond)
	if s.ratingRequests.Load() != 0 {
		t.Error("stale session produced a setRating request")
	}

	// Unknown playing track: no request either.
	a.mu.Lock()
	a.st.playGen = a.st.gen
	a.st.ps.Queue = []player.Track{{ID: "unknown", Title: "X"}}
	a.mu.Unlock()
	a.editCurrentTrack(editRating, 3)
	time.Sleep(20 * time.Millisecond)
	if s.ratingRequests.Load() != 0 {
		t.Error("unknown track produced a setRating request")
	}

	// Same-value edits are no-ops even with everything in place.
	a.mu.Lock()
	a.st.ps.Queue = []player.Track{{ID: "t1", Title: "One"}}
	a.metaByID = nil
	a.indexTracksLocked([]navidrome.Track{{ID: "t1", Title: "One", Rating: 3}})
	a.mu.Unlock()
	a.editCurrentTrack(editRating, 3)
	time.Sleep(20 * time.Millisecond)
	if s.ratingRequests.Load() != 0 {
		t.Error("same-value edit produced a setRating request")
	}
}

// TestEditRevertDoesNotClobberRefetch: while a failing edit is on the
// wire, a playlist refetch replaces the rows with fresh server data (a
// newer play count). The revert must not restore the stale pre-edit row
// over it; the server's fresh answer is authoritative.
func TestEditRevertDoesNotClobberRefetch(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	gate := s.queueEditResponse()
	s.setFailRating(true)
	a.editCurrentTrack(editRating, 4)
	waitFor(t, "edit parked", func() bool { return s.ratingRequests.Load() == 1 })

	// A refetch commits fresh server rows while the edit is in flight.
	fresh := []navidrome.Track{
		{ID: "t1", Title: "One", Duration: 300, PlayCount: 7, CoverArt: "cv-1"},
		{ID: "t2", Title: "Two", Duration: 300},
	}
	a.mu.Lock()
	a.st.tracks = fresh
	a.indexTracksLocked(fresh)
	a.mu.Unlock()

	gate <- true // the rejection lands
	waitFor(t, "op error surfaced", func() bool {
		return stateOf(a, func(st *state) bool { return st.opErr != "" })
	})

	a.mu.Lock()
	defer a.mu.Unlock()
	if row := a.st.tracks[0]; row.PlayCount != 7 || row.Rating != 0 {
		t.Errorf("row after rejected edit = playCount %d rating %d, want 7/0 (fresh row kept)",
			row.PlayCount, row.Rating)
	}
	if meta := a.metaByID["t1"]; meta.PlayCount != 7 || meta.Rating != 0 {
		t.Errorf("metadata after rejected edit = playCount %d rating %d, want 7/0",
			meta.PlayCount, meta.Rating)
	}
}

// TestEditSuccessHealsRefetchedStaleRows: a refetch landing while a
// successful edit is in flight briefly shows the pre-edit value (it raced
// the server processing the edit); when the acceptance lands, just the
// edited field is re-applied on top of the fresh row so the UI converges
// on the server's state without losing its fresher fields.
func TestEditSuccessHealsRefetchedStaleRows(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	gate := s.queueEditResponse()
	a.editCurrentTrack(editRating, 4)
	waitFor(t, "edit parked", func() bool { return s.ratingRequests.Load() == 1 })

	fresh := []navidrome.Track{
		{ID: "t1", Title: "One", Duration: 300, PlayCount: 9, CoverArt: "cv-1"},
		{ID: "t2", Title: "Two", Duration: 300},
	}
	a.mu.Lock()
	a.st.tracks = fresh
	a.indexTracksLocked(fresh)
	a.mu.Unlock()

	gate <- true // the acceptance lands
	waitFor(t, "edit healed onto fresh rows", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.metaByID["t1"].Rating == 4
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	if row := a.st.tracks[0]; row.PlayCount != 9 || row.Rating != 4 {
		t.Errorf("row after healed edit = playCount %d rating %d, want 9/4",
			row.PlayCount, row.Rating)
	}
}

func TestNavidromeSetRatingAndStarEndpoints(t *testing.T) {
	// Endpoint coverage lives at the client level; here only the wiring
	// through the fake server is checked for the unstar direction.
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)
	a.editCurrentTrack(editStarred, 1)
	waitFor(t, "star", func() bool { return s.starRequests.Load() == 1 })
	a.editCurrentTrack(editStarred, 0)
	waitFor(t, "unstar", func() bool { return s.starRequests.Load() == 2 })
	if editStarredOf(a) {
		t.Error("track still starred after successful unstar")
	}
}

// TestEditRequestsUsePostedForm locks in the transport contract of the
// rating/star/unstar endpoints: like scrobbles, they must arrive as HTTP
// POSTs with every parameter — token auth included — form-encoded in the
// request body and an empty URL query, and the fake server must have read
// id/rating from the posted form (rating 0 = cleared rating).
func TestEditRequestsUsePostedForm(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	a.editCurrentTrack(editRating, 4)
	waitFor(t, "setRating posted", func() bool { return s.ratingRequests.Load() == 1 })
	a.editCurrentTrack(editRating, 0)
	waitFor(t, "clear posted", func() bool { return s.ratingRequests.Load() == 2 })
	a.editCurrentTrack(editStarred, 1)
	waitFor(t, "star posted", func() bool { return s.starRequests.Load() == 1 })
	a.editCurrentTrack(editStarred, 0)
	waitFor(t, "unstar posted", func() bool { return s.starRequests.Load() == 2 })

	if bad := s.badEditReqs.Load(); bad != 0 {
		t.Errorf("malformed edit requests = %d, want 0 (POST, form-encoded auth+params, empty query)", bad)
	}
	log := s.editLogCopy()
	want := []editRec{
		{kind: "rating", id: "t1", rating: 4},
		{kind: "rating", id: "t1", rating: 0}, // cleared rating
		{kind: "star", id: "t1"},
		{kind: "unstar", id: "t1"},
	}
	if len(log) != len(want) {
		t.Fatalf("edit log = %+v, want %+v", log, want)
	}
	for i := range want {
		if log[i] != want[i] {
			t.Errorf("edit log[%d] = %+v, want %+v (read from the posted form)", i, log[i], want[i])
		}
	}
}
