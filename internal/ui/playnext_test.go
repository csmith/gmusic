// Play-next regression tests: the handover-time guards in applyPlayNext —
// a queued append is rejected after an intervening Play/Cue, a new session
// never extends a programme it does not own, a queued-only programme is
// established as the live session's own, and shutdown stops the pump — plus
// the metadata rule that ad-hoc session inserts never overwrite authoritative
// entries the session already holds.
package ui

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	if err != nil {
		t.Fatal(err)
	}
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
	a.queueTracksNext([]navidrome.Track{{ID: "t1"}}, 1)
	<-entered

	// Click 2: queued while the pump is busy, so it carries the play
	// handover counter from before the play below.
	a.queueTracksNext([]navidrome.Track{{ID: "t2"}}, 1)

	// The user presses Play: the play handover counter moves before
	// anything reaches the player.
	a.playTracks([]navidrome.Track{{ID: "p1"}}, "pl1", 0, 0, 1)

	// Release the parked append. The play handover must wait for it
	// (serialization), install the new programme — replacing the run the
	// parked append had just extended — and the second append must then be
	// rejected as stale rather than landing on the new programme.
	close(gate)
	waitFor(t, "play handover landed", func() bool {
		select {
		case <-playHands:
			return true
		default:
			return false
		}
	})
	// The pump decides the second append right after the parked one
	// returns; a rejected append never reaches the handover seam, so only
	// a settle wait can prove the negative.
	time.Sleep(50 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("handovers = %d, want 1 (the post-play append must be rejected)", calls.Load())
	}

	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), log...)
	}()
	if len(got) != 2 || got[0] != "pn1" || got[1] != "play" {
		t.Fatalf("handover order = %v, want [pn1 play] (play serialized behind the parked append, stale append never handed over)", got)
	}
	a.mu.Lock()
	playGen, playPlaylist, playSeq := a.st.playGen, a.st.playPlaylist, a.playSeq
	a.mu.Unlock()
	if playGen != 1 {
		t.Errorf("playGen = %d, want 1 (the play's session)", playGen)
	}
	if playPlaylist != "pl1" {
		t.Errorf("playPlaylist = %q, want pl1", playPlaylist)
	}
	if playSeq == 0 {
		t.Error("play handover counter did not move")
	}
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
	a.queueTracksNext([]navidrome.Track{{ID: "t1", Title: "One"}}, 1)
	<-done // the handover seam only runs after ownership was committed

	a.mu.Lock()
	playGen, playPlaylist := a.st.playGen, a.st.playPlaylist
	owns := a.sessionOwnsQueue()
	a.mu.Unlock()
	if playGen != 1 {
		t.Errorf("playGen = %d, want 1 (queued-only run owned by the session)", playGen)
	}
	if playPlaylist != "" {
		t.Errorf("playPlaylist = %q, want none (no playlist origin)", playPlaylist)
	}
	if !owns {
		t.Error("sessionOwnsQueue = false; queued-only playback would not scrobble")
	}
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
	a.applyPlayNext(pnAppend{tracks: []player.Track{{ID: "next"}}, gen: a.st.gen, playSeq: a.playSeq})
	if !called || a.st.playPlaylist != "source-playlist" {
		t.Fatalf("append called=%v, playlist=%q; source origin must survive a lagging watcher", called, a.st.playPlaylist)
	}
}

func TestQueueNextRejectsUnownedProgramme(t *testing.T) {
	a := newPlayNextApp(t)

	// A reconnect replaced the session (gen 2) while the player still runs
	// the old session's queue: playGen is zero. A click under the live
	// generation passes the click-time checks, but the pump must refuse to
	// extend a programme the live session does not own.
	a.mu.Lock()
	a.st.gen = 2
	a.st.ps = player.State{Queue: []player.Track{{ID: "old", Title: "Old"}}, Playing: true}
	a.mu.Unlock()

	var calls atomic.Int32
	a.playNextHandover = func(_ *player.Player, _ []player.Track) error {
		calls.Add(1)
		return nil
	}
	a.mu.Lock()
	seq := a.playSeq
	a.mu.Unlock()
	a.applyPlayNext(pnAppend{tracks: []player.Track{{ID: "new"}}, gen: 2, playSeq: seq})

	time.Sleep(30 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("append landed on a programme the live session does not own")
	}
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
	a.applyPlayNext(pnAppend{tracks: []player.Track{{ID: "late"}}, gen: 1, playSeq: 6})
	time.Sleep(30 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("stale append reached the player after an intervening play")
	}
}

func TestApplyPlayNextStopsAtShutdown(t *testing.T) {
	a := newPlayNextApp(t)

	var calls atomic.Int32
	a.playNextHandover = func(_ *player.Player, _ []player.Track) error {
		calls.Add(1)
		return nil
	}
	a.cancel() // shutdown
	a.applyPlayNext(pnAppend{tracks: []player.Track{{ID: "t1"}}, gen: 1, playSeq: 0})
	time.Sleep(30 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("append reached the player after shutdown")
	}
}

func TestQueueNextPreservesKnownMetadata(t *testing.T) {
	a := newPlayNextApp(t)

	// The session already holds authoritative metadata for t1 (a playlist
	// refetch or an accepted edit landed earlier); the queued search
	// result is an older snapshot and must not overwrite it. Unknown t2
	// must still be indexed.
	a.mu.Lock()
	a.metaByID = map[string]navidrome.Track{"t1": {ID: "t1", Title: "One", Rating: 4}}
	a.mu.Unlock()

	done := make(chan struct{})
	a.playNextHandover = func(_ *player.Player, tracks []player.Track) error {
		if len(tracks) != 2 || tracks[0].ID != "t1" || tracks[1].ID != "t2" {
			t.Errorf("handover = %+v, want [t1 t2]", tracks)
		}
		close(done)
		return nil
	}
	a.queueTracksNext([]navidrome.Track{
		{ID: "t1", Title: "One", Rating: 0}, // stale search snapshot
		{ID: "t2", Title: "Two"},            // unknown to the session
	}, 1)
	<-done

	a.mu.Lock()
	rating := a.metaByID["t1"].Rating
	_, t2Known := a.metaByID["t2"]
	a.mu.Unlock()
	if rating != 4 {
		t.Errorf("t1 rating = %d, want the authoritative 4 (ad-hoc insert must not clobber)", rating)
	}
	if !t2Known {
		t.Error("unknown queued track was not indexed")
	}
}
