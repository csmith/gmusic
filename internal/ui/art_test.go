package ui

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gioui.org/op/paint"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	require.NoError(t, png.Encode(&buf, img), "encode test png")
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
		Index:   index,
		Playing: true,
		PlaySeq: 1,
		Volume:  70,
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

	require.Equal(t, "cv-1", a.snap.curCover, "current cover")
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
	assert.Equal(t, "cv-1", q.Get("id"), "cover request id")
	assert.Equal(t, "600", q.Get("size"), "cover request size")

	// A cached cover is displayed without another request.
	a.maybeFetchArt()
	a.maybeFetchArt()
	time.Sleep(20 * time.Millisecond)
	assert.EqualValues(t, 1, s.coverRequests.Load(), "cover requests (cache hit)")
}

func TestArtPlaceholderWithoutMetadata(t *testing.T) {
	// A playing track without session metadata never triggers a fetch; the panel
	// shows its placeholder.
	a, s, _ := newScrobbleApp(t)

	a.mu.Lock()
	a.st.ps = player.State{
		Queue: []player.Track{
			{ID: "unknown-track", Title: "Mystery", Duration: 300},
		},
		Index:   0,
		Playing: true,
		PlaySeq: 1,
	}
	a.mu.Unlock()
	a.snapshotState()

	require.Empty(t, a.snap.curCover, "no cover for a track without session metadata")
	a.maybeFetchArt()
	time.Sleep(20 * time.Millisecond)
	assert.Zero(t, s.coverRequests.Load(), "cover requests")
	assert.False(t, artDisplayed(a), "art displayed without metadata")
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
	assert.False(t, artDisplayed(a), "art displayed despite failed fetch")

	// The failure armed the backoff: further frames must not retry.
	a.mu.Lock()
	until := a.artFailAfter["cv-1"]
	a.mu.Unlock()
	require.False(t, until.Before(time.Now()), "no failure backoff recorded")
	for range 10 {
		a.maybeFetchArt()
	}
	time.Sleep(30 * time.Millisecond)
	assert.EqualValues(t, 1, s.coverRequests.Load(), "cover requests (backoff must hold)")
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
	assert.False(t, hasStale, "stale cover result was stored")
	assert.EqualValues(t, 2, s.coverRequests.Load(), "cover requests")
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
	assert.True(t, empty, "session reset did not clear the art state")
}

func TestNowPlayingArtPanelRenders(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	// No metadata for the playing track: placeholder branch.
	require.Equal(
		t,
		image.Pt(windowWidthDp, windowHeightDp),
		frameApp(a, windowWidthDp, windowHeightDp).Size,
		"placeholder frame",
	)

	a.mu.Lock()
	a.metaByID = map[string]navidrome.Track{
		"t1": {ID: "t1", CoverArt: "cv-1"},
	}
	a.artCache["cv-1"] = paint.NewImageOp(image.NewNRGBA(image.Rect(0, 0, 5, 5)))
	a.mu.Unlock()
	a.snapshotState()
	require.True(t, artDisplayed(a), "cached art not displayed")
	require.Equal(
		t,
		image.Pt(windowWidthDp, windowHeightDp),
		frameApp(a, windowWidthDp, windowHeightDp).Size,
		"art frame",
	)
}

func TestArtAndRatingPublishedToMediaClients(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	s.setCover(testPNG(t, 8, 8, color.NRGBA{R: 0x10, G: 0x20, B: 0x30, A: 0xff}))
	a.mu.Lock()
	meta := a.metaByID["t1"]
	meta.Rating = 3
	a.metaByID["t1"] = meta
	a.mu.Unlock()
	adapt := &mediaAdapter{app: a}

	playQueue(a, 0)
	assert.Empty(t, adapt.Status().Track.ArtPath, "no cover file before the fetch")
	assert.Equal(t, 3, adapt.Status().Track.Rating, "rating")

	a.fetchCurrentArt() // no frame needed
	waitFor(t, "cover file published", func() bool { return adapt.Status().Track.ArtPath != "" })
	path := adapt.Status().Track.ArtPath
	assert.Equal(t, filepath.Join(a.cacheDir, "art"), filepath.Dir(path), "cover file lives in the cache")
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	_, format, err := image.DecodeConfig(f)
	require.NoError(t, err, "cover file decodes")
	assert.Equal(t, "jpeg", format)

	// A reconnect forgets the files: a new server's cover ids are its own.
	a.mu.Lock()
	a.resetSessionLocked()
	a.mu.Unlock()
	assert.Empty(t, adapt.Status().Track.ArtPath, "cover file after reset")
}

func TestSaveArtFileReusesAndPrunes(t *testing.T) {
	dir := t.TempDir()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))

	path, _, err := saveArtFile(dir, artFileName("https://srv/", "cv"), img)
	require.NoError(t, err)
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(path, old, old))
	require.NoError(t, os.WriteFile(path, []byte("marker"), 0o600))

	again, _, err := saveArtFile(dir, artFileName("https://srv", "cv"), img)
	require.NoError(t, err)
	assert.Equal(t, path, again, "trailing slash names the same server")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "marker", string(data), "an existing file is not rewritten")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.True(t, info.ModTime().After(old), "reuse refreshes the modification time")
	assert.NotEqual(t, path, filepath.Join(dir, artFileName("https://other", "cv")), "servers never share a file")

	// Fill past the limit with older files: the oldest go, the fresh one stays.
	for i := range artFileLimit - 1 {
		p, _, err := saveArtFile(dir, artFileName("https://srv", fmt.Sprint("old-", i)), img)
		require.NoError(t, err)
		at := old.Add(time.Duration(i) * time.Second)
		require.NoError(t, os.Chtimes(p, at, at))
	}
	_, pruned, err := saveArtFile(dir, artFileName("https://srv", "new"), img)
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, artFileName("https://srv", "old-0"))}, pruned)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, artFileLimit)
	_, err = os.Stat(path)
	assert.NoError(t, err, "the cover just used survives pruning")
}
