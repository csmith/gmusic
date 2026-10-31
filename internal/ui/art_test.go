package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"

	"gioui.org/op/paint"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// testPNG encodes a small PNG image for the fake server to serve.
func testPNG(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

// playQueue plays track t1 (or the given index) and refreshes the snapshot
// so currentArtLocked sees the new playing state.
func playQueue(a *App, index int) {
	a.mu.Lock()
	a.st.ps = player.State{
		Queue: []player.Track{
			{ID: "t1", Title: "One", Duration: 300},
			{ID: "t2", Title: "Two", Duration: 300},
		},
		Index: index, Playing: true, PlaySeq: 1, Volume: 70,
	}
	a.mu.Unlock()
	a.snapshotState()
}

// artDisplayed reports whether the snapshot currently holds decoded art.
func artDisplayed(a *App) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.snap.curArt != (paint.ImageOp{})
}

func TestArtFetchedForPlayingTrackAndCached(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	s.setCover(testPNG(t, 8, 8, color.NRGBA{R: 0x10, G: 0x20, B: 0x30, A: 0xff}))

	playQueue(a, 0)

	if a.snap.curCover != "cv-1" {
		t.Fatalf("current cover = %q, want cv-1", a.snap.curCover)
	}
	a.maybeFetchArt()
	waitFor(
		t,
		"cover fetched",
		func() bool {
			a.snapshotState()
			return artDisplayed(a)
		},
	)

	q := s.lastCoverQueryOf()
	if q.Get("id") != "cv-1" || q.Get("size") != "600" {
		t.Errorf("cover request = id %q size %q, want cv-1/600", q.Get("id"), q.Get("size"))
	}

	// A cached cover is displayed without another request.
	a.maybeFetchArt()
	a.maybeFetchArt()
	time.Sleep(20 * time.Millisecond)
	if got := s.coverRequests.Load(); got != 1 {
		t.Errorf("cover requests = %d, want 1 (cache hit)", got)
	}
}

func TestArtPlaceholderWithoutMetadata(t *testing.T) {
	// A playing track without session metadata never triggers a fetch; the panel
	// shows its placeholder.
	a, s, _ := newScrobbleApp(t)

	a.mu.Lock()
	a.st.ps = player.State{
		Queue: []player.Track{{ID: "unknown-track", Title: "Mystery", Duration: 300}},
		Index: 0, Playing: true, PlaySeq: 1,
	}
	a.mu.Unlock()
	a.snapshotState()

	if a.snap.curCover != "" {
		t.Fatalf("cover = %q, want none for a track without session metadata", a.snap.curCover)
	}
	a.maybeFetchArt()
	time.Sleep(20 * time.Millisecond)
	if got := s.coverRequests.Load(); got != 0 {
		t.Errorf("cover requests = %d, want 0", got)
	}
	if artDisplayed(a) {
		t.Error("art displayed without metadata")
	}
}

func TestArtFetchFailureBacksOff(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	s.setFailCover(true)

	playQueue(a, 0)
	for range 10 {
		a.maybeFetchArt()
	}
	waitFor(t, "first cover attempt", func() bool { return s.coverRequests.Load() == 1 })
	time.Sleep(30 * time.Millisecond)
	if artDisplayed(a) {
		t.Error("art displayed despite failed fetch")
	}

	// The failure armed the backoff: further frames must not retry.
	a.mu.Lock()
	until := a.artFailAfter["cv-1"]
	a.mu.Unlock()
	if until.Before(time.Now()) {
		t.Fatalf("no failure backoff recorded")
	}
	for range 10 {
		a.maybeFetchArt()
	}
	time.Sleep(30 * time.Millisecond)
	if got := s.coverRequests.Load(); got != 1 {
		t.Errorf("cover requests = %d, want 1 (backoff must hold)", got)
	}
}

func TestArtStaleResultDropped(t *testing.T) {
	// A parked fetch for track 1 is superseded by track 2's; when the stale
	// result lands it must be dropped wholesale.
	a, s, _ := newScrobbleApp(t)
	s.setCover(testPNG(t, 6, 6, color.NRGBA{A: 0xff}))

	playQueue(a, 0)
	gate := s.queueCoverResponse()
	a.maybeFetchArt()
	waitFor(t, "first cover parked", func() bool { return s.coverRequests.Load() == 1 })

	playQueue(a, 1) // now playing t2 → cover cv-2
	a.maybeFetchArt()
	waitFor(
		t,
		"second cover fetched",
		func() bool {
			a.snapshotState()
			return a.snap.curCover == "cv-2" && artDisplayed(a)
		},
	)

	gate <- true // the stale cv-1 result lands after the switch
	time.Sleep(30 * time.Millisecond)
	a.mu.Lock()
	_, hasStale := a.artCache["cv-1"]
	a.mu.Unlock()
	if hasStale {
		t.Error("stale cover result was stored")
	}
	if got := s.coverRequests.Load(); got != 2 {
		t.Errorf("cover requests = %d, want 2", got)
	}
}

func TestArtDroppedOnReconnect(t *testing.T) {
	// A fetch in flight across a session replacement stores nothing, and the
	// reset drops the metadata index and art cache.
	a, s, _ := newScrobbleApp(t)
	s.setCover(testPNG(t, 6, 6, color.NRGBA{A: 0xff}))

	playQueue(a, 0)
	gate := s.queueCoverResponse()
	a.maybeFetchArt()
	waitFor(t, "cover parked", func() bool { return s.coverRequests.Load() == 1 })

	// A reconnect commits: generation bumps and the session resets.
	a.mu.Lock()
	a.st.gen++
	a.resetSessionLocked()
	a.mu.Unlock()
	gate <- true
	time.Sleep(30 * time.Millisecond)

	a.mu.Lock()
	empty := len(a.artCache) == 0 && a.metaByID == nil && a.artInflight == ""
	a.mu.Unlock()
	if !empty {
		t.Error("session reset did not clear the art state")
	}
}

func TestNowPlayingArtPanelRenders(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	// No metadata for the playing track: placeholder branch.
	if d := frameApp(a, windowWidthDp, windowHeightDp); d.Size != (image.Pt(windowWidthDp, windowHeightDp)) {
		t.Fatalf("placeholder frame = %v", d.Size)
	}

	a.mu.Lock()
	a.metaByID = map[string]navidrome.Track{"t1": {ID: "t1", CoverArt: "cv-1"}}
	a.artCache["cv-1"] = paint.NewImageOp(image.NewNRGBA(image.Rect(0, 0, 5, 5)))
	a.mu.Unlock()
	a.snapshotState()
	if !artDisplayed(a) {
		t.Fatal("cached art not displayed")
	}
	if d := frameApp(a, windowWidthDp, windowHeightDp); d.Size != (image.Pt(windowWidthDp, windowHeightDp)) {
		t.Fatalf("art frame = %v", d.Size)
	}
}
