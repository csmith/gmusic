package ui

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// newPlayNextApp fakes a live session (client aimed nowhere real: StreamURL
// is a local build) with a ready player and no programme.
func newPlayNextApp(t *testing.T) *App {
	t.Helper()
	a := newTestApp(t, config.Config{})
	cl, err := navidrome.New("https://music.example.com", "alice", "")
	require.NoError(t, err)
	a.mu.Lock()
	a.st.client = cl
	a.st.gen = 1
	a.mu.Unlock()
	return a
}

func TestQueueNextRejectedAfterInterveningPlay(t *testing.T) {
	a := newPlayNextApp(t)
	a.snapshotState() // the frame's snapshot carries gen 1

	// Serialize the handovers' observable order.
	var mu sync.Mutex
	var log []string
	order := func(ev string) {
		mu.Lock()
		log = append(log, ev)
		mu.Unlock()
	}

	// The first append's handover parks on a gate, proving the pump is
	// busy inside handoverMu while the test stages a play behind it.
	entered := make(chan struct{})
	gate := make(chan struct{})
	var calls atomic.Int32
	a.playNextHandover = func(_ *player.Player, tracks []player.Track) error {
		if calls.Add(1) == 1 {
			order("pn1")
			close(entered)
			<-gate
			return nil
		}
		order("pn2")
		return nil
	}
	playHands := make(chan []player.Track, 1)
	a.playQueue = func(_ *player.Player, queue []player.Track, index int) error {
		order("play")
		playHands <- queue
		return nil
	}

	// Click 1: its append is picked up and parks inside the handover.
	a.queueTracksNext(
		[]navidrome.Track{
			{ID: "t1"},
		},
		1,
	)
	<-entered

	// Click 2: queued while the pump is busy, so it carries the play
	// handover counter from before the play below.
	a.queueTracksNext(
		[]navidrome.Track{
			{ID: "t2"},
		},
		1,
	)

	// The user presses Play: the play handover counter moves before
	// anything reaches the player.
	a.playTracks(
		[]navidrome.Track{
			{ID: "p1"},
		},
		"pl1",
		0,
		0,
		1,
	)

	// Release the parked append. The play handover must wait for it
	// (serialization), install the new programme — replacing the run the
	// parked append had just extended — and the second append must then be
	// rejected as stale rather than landing on the new programme.
	close(gate)
	waitFor(
		t,
		"play handover landed",
		func() bool {
			select {
			case <-playHands:
				return true
			default:
				return false
			}
		},
	)
	// The pump decides the second append right after the parked one
	// returns; a rejected append never reaches the handover seam, so only
	// a settle wait can prove the negative.
	time.Sleep(50 * time.Millisecond)
	require.EqualValues(t, 1, calls.Load(), "handovers (the post-play append must be rejected)")

	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), log...)
	}()
	require.Equal(
		t,
		[]string{"pn1", "play"},
		got,
		"handover order (play serialized behind the parked append, stale append never handed over)",
	)
	a.mu.Lock()
	playGen, playPlaylist, playSeq := a.st.playGen, a.st.playPlaylist, a.playSeq
	a.mu.Unlock()
	assert.Equal(t, 1, playGen, "playGen (the play's session)")
	assert.Equal(t, "pl1", playPlaylist)
	assert.NotZero(t, playSeq, "play handover counter did not move")
}

func TestQueueNextEstablishesEmptyProgrammeOwnership(t *testing.T) {
	a := newPlayNextApp(t)
	a.snapshotState()

	done := make(chan struct{})
	a.playNextHandover = func(_ *player.Player, _ []player.Track) error {
		close(done)
		return nil
	}

	// No queue has ever been handed over: playGen is still zero. The
	// queued-only run is still a programme the live session resolved, so
	// ownership must be established for scrobbling, art and edits.
	a.queueTracksNext(
		[]navidrome.Track{
			{ID: "t1", Title: "One"},
		},
		1,
	)
	<-done // the handover seam only runs after ownership was committed

	a.mu.Lock()
	playGen, playPlaylist := a.st.playGen, a.st.playPlaylist
	owns := a.sessionOwnsQueue()
	a.mu.Unlock()
	assert.Equal(t, 1, playGen, "playGen (queued-only run owned by the session)")
	assert.Empty(t, playPlaylist, "no playlist origin")
	assert.True(t, owns, "sessionOwnsQueue = false; queued-only playback would not scrobble")
}

func TestQueueNextPreservesOriginBeforeWatcherCatchesUp(t *testing.T) {
	a := newPlayNextApp(t)
	a.st.playGen = a.st.gen
	a.st.playPlaylist = "source-playlist"
	// Play has committed ownership, but the watcher still reports empty.
	a.st.ps = player.State{}
	called := false
	a.playNextHandover = func(_ *player.Player, _ []player.Track) error {
		called = true
		return nil
	}
	a.applyPlayNext(pnAppend{
		tracks: []player.Track{
			{ID: "next"},
		},
		gen:     a.st.gen,
		playSeq: a.playSeq,
	})
	require.True(t, called, "append not handed over")
	require.Equal(t, "source-playlist", a.st.playPlaylist, "source origin must survive a lagging watcher")
}

func TestQueueNextRejectsUnownedProgramme(t *testing.T) {
	a := newPlayNextApp(t)

	// A reconnect replaced the session (gen 2) while the player still runs
	// the old session's queue: playGen is zero. A click under the live
	// generation passes the click-time checks, but the pump must refuse to
	// extend a programme the live session does not own.
	a.mu.Lock()
	a.st.gen = 2
	a.st.ps = player.State{
		Queue: []player.Track{
			{ID: "old", Title: "Old"},
		},
		Playing: true,
	}
	a.mu.Unlock()

	var calls atomic.Int32
	a.playNextHandover = func(_ *player.Player, _ []player.Track) error {
		calls.Add(1)
		return nil
	}
	a.mu.Lock()
	seq := a.playSeq
	a.mu.Unlock()
	a.applyPlayNext(pnAppend{
		tracks: []player.Track{
			{ID: "new"},
		},
		gen:     2,
		playSeq: seq,
	})

	time.Sleep(30 * time.Millisecond)
	require.Zero(t, calls.Load(), "append landed on a programme the live session does not own")
}

func TestApplyPlayNextRejectsAfterPlayHandover(t *testing.T) {
	a := newPlayNextApp(t)

	// A play bumped the handover counter after the append was queued: the
	// programme the append was meant to extend is gone.
	a.mu.Lock()
	a.playSeq = 7
	a.mu.Unlock()

	var calls atomic.Int32
	a.playNextHandover = func(_ *player.Player, _ []player.Track) error {
		calls.Add(1)
		return nil
	}
	a.applyPlayNext(pnAppend{
		tracks: []player.Track{
			{ID: "late"},
		},
		gen:     1,
		playSeq: 6,
	})
	time.Sleep(30 * time.Millisecond)
	require.Zero(t, calls.Load(), "stale append reached the player after an intervening play")
}

func TestApplyPlayNextStopsAtShutdown(t *testing.T) {
	a := newPlayNextApp(t)

	var calls atomic.Int32
	a.playNextHandover = func(_ *player.Player, _ []player.Track) error {
		calls.Add(1)
		return nil
	}
	a.cancel() // shutdown
	a.applyPlayNext(pnAppend{
		tracks: []player.Track{
			{ID: "t1"},
		},
		gen:     1,
		playSeq: 0,
	})
	time.Sleep(30 * time.Millisecond)
	require.Zero(t, calls.Load(), "append reached the player after shutdown")
}

func TestQueueNextPreservesKnownMetadata(t *testing.T) {
	a := newPlayNextApp(t)

	// The session already holds authoritative metadata for t1 (a playlist
	// refetch or an accepted edit landed earlier); the queued search
	// result is an older snapshot and must not overwrite it. Unknown t2
	// must still be indexed.
	a.mu.Lock()
	a.metaByID = map[string]navidrome.Track{
		"t1": {ID: "t1", Title: "One", Rating: 4},
	}
	a.mu.Unlock()

	done := make(chan struct{})
	a.playNextHandover = func(_ *player.Player, tracks []player.Track) error {
		ids := make([]string, len(tracks))
		for i, tr := range tracks {
			ids[i] = tr.ID
		}
		assert.Equal(t, []string{"t1", "t2"}, ids, "handover")
		close(done)
		return nil
	}
	a.queueTracksNext(
		[]navidrome.Track{
			{ID: "t1", Title: "One", Rating: 0}, // stale search snapshot
			{ID: "t2", Title: "Two"},            // unknown to the session
		},
		1,
	)
	<-done

	a.mu.Lock()
	rating := a.metaByID["t1"].Rating
	_, t2Known := a.metaByID["t2"]
	a.mu.Unlock()
	assert.Equal(t, 4, rating, "t1 rating must stay authoritative (ad-hoc insert must not clobber)")
	assert.True(t, t2Known, "unknown queued track was not indexed")
}
