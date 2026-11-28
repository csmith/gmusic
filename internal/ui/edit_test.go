package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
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
	meta, row := editRatingOf(a)
	require.Equal(t, 4, meta, "metadata rating after edit")
	require.Equal(t, 4, row, "row rating after edit")
	a.snapshotState()
	assert.Equal(t, 4, a.snap.curMeta.Rating, "snapshot rating")

	waitFor(t, "setRating request", func() bool { return s.ratingRequests.Load() == 1 })
	assert.Equal(
		t,
		[]editRec{
			{kind: "rating", id: "t1", rating: 4},
		},
		s.editLogCopy(),
		"edit log",
	)
	time.Sleep(20 * time.Millisecond)
	assert.False(t, stateOf(a, func(st *state) bool { return st.opErr != "" }), "op error set for a successful edit")
}

func TestEditRatingRevertsOnFailure(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	a.editCurrentTrack(editRating, 4)
	waitFor(t, "first rating stored", func() bool { return s.ratingRequests.Load() == 1 })

	s.setFailRating(true)
	a.editCurrentTrack(editRating, 2)
	meta, row := editRatingOf(a)
	require.Equal(t, 2, meta, "optimistic metadata rating")
	require.Equal(t, 2, row, "optimistic row rating")

	waitFor(
		t,
		"revert after rejection",
		func() bool {
			meta, row := editRatingOf(a)
			return meta == 4 && row == 4
		},
	)
	waitFor(
		t,
		"op error surfaced",
		func() bool {
			return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "rating") })
		},
	)
}

func TestEditStarredToggleAndFailureRevert(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	// Love the track: optimistic starred state and a star request.
	a.editCurrentTrack(editStarred, 1)
	require.True(t, editStarredOf(a), "track not starred after the edit")
	waitFor(t, "star request", func() bool { return s.starRequests.Load() == 1 })
	if log := s.editLogCopy(); assert.Len(t, log, 1, "edit log") {
		assert.Equal(t, "star", log[0].kind)
		assert.Equal(t, "t1", log[0].id)
	}

	// Unloving against a failing server reverts to loved.
	s.setFailStar(true)
	a.editCurrentTrack(editStarred, 0)
	require.False(t, editStarredOf(a), "optimistic unstar did not apply")
	waitFor(t, "revert to loved", func() bool { return editStarredOf(a) })
	waitFor(
		t,
		"loved op error surfaced",
		func() bool {
			return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "loved") })
		},
	)
	if log := s.editLogCopy(); assert.Len(t, log, 2, "edit log") {
		assert.Equal(t, "unstar", log[1].kind, "second edit")
	}
}

func TestEditStaleResultDropped(t *testing.T) {
	// Edit A sits on the wire while edit B supersedes it; when A succeeds it must
	// neither revert B's value nor raise an error.
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 0)

	gate := s.queueEditResponse()
	a.editCurrentTrack(editRating, 4)
	waitFor(t, "edit A parked", func() bool { return s.ratingRequests.Load() == 1 })

	a.editCurrentTrack(editRating, 5)
	waitFor(t, "edit B completed", func() bool { return s.ratingRequests.Load() == 2 })
	meta, _ := editRatingOf(a)
	require.Equal(t, 5, meta, "rating after edit B")

	gate <- true // edit A lands, stale: it must change nothing
	time.Sleep(30 * time.Millisecond)
	meta, _ = editRatingOf(a)
	assert.Equal(t, 5, meta, "stale edit changed the rating")
	assert.False(
		t,
		stateOf(a, func(st *state) bool { return st.opErr != "" }),
		"stale successful edit produced an op error",
	)
}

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

	assert.False(
		t,
		stateOf(a, func(st *state) bool { return st.opErr != "" }),
		"stale rejection surfaced an op error after reconnect",
	)
	_, ok := func() (navidrome.Track, bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		tr, ok := a.metaByID["t1"]
		return tr, ok
	}()
	assert.False(t, ok, "metadata survived the session reset")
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
	waitFor(
		t,
		"track A rejection",
		func() bool {
			return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "rating") })
		},
	)
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.Equal(t, origA, a.metaByID[rows[0].ID].Rating, "track A rating must roll back")
	assert.Equal(t, 5, a.metaByID[rows[1].ID].Rating, "track B rating must keep its independent edit")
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
	waitFor(
		t,
		"rating rejection",
		func() bool {
			return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "rating") })
		},
	)
	assert.True(t, editStarredOf(a), "rejected rating cleared concurrent loved edit")
	got, _ := editRatingOf(a)
	assert.Equal(t, origRating, got, "rating after rejection")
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
	waitFor(
		t,
		"star rejection",
		func() bool {
			return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "loved") })
		},
	)
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.Equal(t, stamp, a.metaByID["t1"].Starred, "star timestamp")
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
	assert.Equal(t, 4, a.metaByID[displayed.ID].Rating, "edited row by position")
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
	assert.Zero(t, s.ratingRequests.Load(), "old-generation displayed row produced request")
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
	fresh := []navidrome.Track{
		{ID: "t1", Title: "One", Rating: 4, PlayCount: 99},
		{ID: "t2", Title: "Two"},
	}
	a.st.tracks = fresh
	a.indexTracksLocked(fresh)
	a.mu.Unlock()
	gate <- false
	waitFor(
		t,
		"rejection",
		func() bool {
			return stateOf(a, func(st *state) bool { return strings.Contains(st.opErr, "rating") })
		},
	)
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.Equal(t, 4, a.metaByID["t1"].Rating, "same-value refetch clobbered: %+v", a.metaByID["t1"])
	assert.EqualValues(t, 99, a.metaByID["t1"].PlayCount, "same-value refetch clobbered: %+v", a.metaByID["t1"])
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
	assert.Zero(t, s.ratingRequests.Load(), "stale session produced a setRating request")

	// Unknown playing track: no request either.
	a.mu.Lock()
	a.st.playGen = a.st.gen
	a.st.ps.Queue = []player.Track{
		{ID: "unknown", Title: "X"},
	}
	a.mu.Unlock()
	a.editCurrentTrack(editRating, 3)
	time.Sleep(20 * time.Millisecond)
	assert.Zero(t, s.ratingRequests.Load(), "unknown track produced a setRating request")

	// Same-value edits are no-ops even with everything in place.
	a.mu.Lock()
	a.st.ps.Queue = []player.Track{
		{ID: "t1", Title: "One"},
	}
	a.metaByID = nil
	a.indexTracksLocked([]navidrome.Track{
		{ID: "t1", Title: "One", Rating: 3},
	})
	a.mu.Unlock()
	a.editCurrentTrack(editRating, 3)
	time.Sleep(20 * time.Millisecond)
	assert.Zero(t, s.ratingRequests.Load(), "same-value edit produced a setRating request")
}

func TestEditRevertDoesNotClobberRefetch(t *testing.T) {
	// A refetch lands newer server rows while a failing edit is on the wire. The
	// revert must not restore the stale pre-edit row over them.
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
	waitFor(
		t,
		"op error surfaced",
		func() bool {
			return stateOf(a, func(st *state) bool { return st.opErr != "" })
		},
	)

	a.mu.Lock()
	defer a.mu.Unlock()
	row := a.st.tracks[0]
	assert.EqualValues(t, 7, row.PlayCount, "row play count after rejected edit (fresh row kept)")
	assert.Zero(t, row.Rating, "row rating after rejected edit (fresh row kept)")
	meta := a.metaByID["t1"]
	assert.EqualValues(t, 7, meta.PlayCount, "metadata play count after rejected edit")
	assert.Zero(t, meta.Rating, "metadata rating after rejected edit")
}

func TestEditSuccessHealsRefetchedStaleRows(t *testing.T) {
	// A refetch racing a successful edit briefly shows the pre-edit value. When
	// the acceptance lands, only the edited field is re-applied over the fresh
	// row.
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
	waitFor(
		t,
		"edit healed onto fresh rows",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.metaByID["t1"].Rating == 4
		},
	)
	a.mu.Lock()
	defer a.mu.Unlock()
	row := a.st.tracks[0]
	assert.EqualValues(t, 9, row.PlayCount, "row play count after healed edit")
	assert.Equal(t, 4, row.Rating, "row rating after healed edit")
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
	assert.False(t, editStarredOf(a), "track still starred after successful unstar")
}

func TestEditRequestsUsePostedForm(t *testing.T) {
	// Like scrobbles, edits must be POSTs with every parameter (auth included) in
	// the form body and an empty URL query. Rating 0 means a cleared rating.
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

	assert.Zero(t, s.badEditReqs.Load(), "malformed edit requests (POST, form-encoded auth+params, empty query)")
	log := s.editLogCopy()
	want := []editRec{
		{kind: "rating", id: "t1", rating: 4},
		{kind: "rating", id: "t1", rating: 0}, // cleared rating
		{kind: "star", id: "t1"},
		{kind: "unstar", id: "t1"},
	}
	assert.Equal(t, want, log, "edit log (read from the posted form)")
}
