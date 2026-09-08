package ui

import (
	"image"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// layoutListInf mirrors layout.List's main-axis maximum for non-uniform
// children: every row is laid out with an effectively unbounded height.
const layoutListInf = 1e6

// headlessContext builds a frame context for w×h pixels without any display
// connection. Recorded operations are never rendered, so these tests exercise
// only layout math; the visual result is proven separately by the Xvfb smoke.
func headlessContext(ops *op.Ops, w, h int) layout.Context {
	return layout.Context{
		Ops:         ops,
		Now:         time.Now(),
		Metric:      unit.Metric{},
		Constraints: layout.Exact(image.Pt(w, h)),
	}
}

// frameApp runs one full frame headlessly and returns the root dimensions.
func frameApp(a *App, w, h int) layout.Dimensions {
	var ops op.Ops
	gtx := headlessContext(&ops, w, h)
	a.frame(gtx)
	return a.layoutRoot(gtx)
}

// goOnline fakes a live session: two playlists, tracks for the selected one,
// and a playing queue so every transport-bar branch renders.
func goOnline(a *App) {
	a.mu.Lock()
	a.st.conn = connOnline
	a.st.playlists = []navidrome.Playlist{
		{ID: "pl1", Name: "Chill Mix", SongCount: 5, Duration: 1500},
		{ID: "pl2", Name: "Focus", SongCount: 3, Duration: 900},
	}
	a.st.tracks = []navidrome.Track{
		{ID: "t1", Title: "Slow Tide", Artist: "Mock Artist A", Album: "Wavetable", Duration: 300},
		{ID: "t2", Title: "Glass Harbour", Artist: "Mock Artist B", Album: "Wavetable", Duration: 310},
		{ID: "t3", Title: "Northern Lights", Artist: "Mock Artist C", Album: "Long Play", Duration: 290},
	}
	a.st.tracksPlaylist = "Chill Mix"
	a.st.selected = 0
	a.st.playerReady = true
	a.st.ps = player.State{
		Queue:    []player.Track{{ID: "t1", Title: "Slow Tide", Artist: "Mock Artist A", Album: "Wavetable", Duration: 300}},
		Index:    0,
		Playing:  true,
		Duration: 300,
		Position: 42,
		Volume:   70,
	}
	a.mu.Unlock()
	a.snapshotState()
	// Component-level tests below call layout functions directly, skipping
	// the handleEvents pass that normally keeps row clickables in sync.
	a.ensureRowWidgets()
}

// rigidSlotContext reproduces what a vertical Flex hands its Rigid children:
// minimum zeroed, maximum equal to the remaining space — the whole window for
// the transport bar, since gio lays out Rigid children before Flexed ones.
func rigidSlotContext(ops *op.Ops, w, h int) layout.Context {
	gtx := headlessContext(ops, w, h)
	gtx.Constraints = layout.Constraints{Max: image.Pt(w, h)}
	return gtx
}

// TestTransportBoundedHeightAsRigidChild guards the root layout: the
// transport bar sits in a Rigid slot whose maximum is the full window
// height, and it must report only its natural height. A background fill
// that returns Constraints.Max from a Stack Expanded child inflates the
// transport to the whole window, starving the Flexed main area to zero
// height (the "blank main area, transport at top" regression).
func TestTransportBoundedHeightAsRigidChild(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	d := a.layoutTransport(rigidSlotContext(&op.Ops{}, windowWidthDp, windowHeightDp))

	if d.Size.X != windowWidthDp {
		t.Errorf("transport width = %d, want %d", d.Size.X, windowWidthDp)
	}
	if d.Size.Y <= 0 {
		t.Fatalf("transport height = %d, want positive", d.Size.Y)
	}
	if d.Size.Y > windowHeightDp/2 {
		t.Fatalf("transport height = %d, want a bounded bar (<= %d); expanded fill consumed the window",
			d.Size.Y, windowHeightDp/2)
	}
}

// TestMainPositiveDimensions checks the flexed main area under the exact
// height the root Flex grants it once the transport takes its natural share:
// it must fill the window width (sidebar + tracks) and the granted height.
func TestMainPositiveDimensions(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	mainH := windowHeightDp - 100
	var ops op.Ops
	gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
	gtx.Constraints = layout.Exact(image.Pt(windowWidthDp, mainH))
	d := a.layoutMain(gtx)

	if d.Size.X != windowWidthDp {
		t.Errorf("main width = %d, want %d (sidebar %d + flexed tracks)", d.Size.X, windowWidthDp, sidebarWidthDp)
	}
	if d.Size.Y != mainH {
		t.Errorf("main height = %d, want %d", d.Size.Y, mainH)
	}
}

// TestSidebarFixedWidth checks that the sidebar keeps its fixed width even
// when offered the whole window, and never exceeds the offered height.
func TestSidebarFixedWidth(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	var ops op.Ops
	gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
	gtx.Constraints = layout.Constraints{Max: image.Pt(windowWidthDp, windowHeightDp)}
	d := a.layoutSidebar(gtx)

	if d.Size.X != sidebarWidthDp {
		t.Errorf("sidebar width = %d, want %d", d.Size.X, sidebarWidthDp)
	}
	if d.Size.Y > windowHeightDp {
		t.Errorf("sidebar height = %d, exceeds offered %d", d.Size.Y, windowHeightDp)
	}
}

// TestFillRowListElementSize guards the row background: material.List lays
// each element out with an effectively unbounded main axis, and a fill that
// reports Constraints.Max would turn every row into a million-pixel monster
// so no second row is ever laid out.
func TestFillRowListElementSize(t *testing.T) {
	a := New(config.Config{}, "unused.json", testLogger())

	var ops op.Ops
	gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
	gtx.Constraints = layout.Constraints{
		Min: image.Point{},
		Max: image.Pt(836, layoutListInf), // tracks area width, list main axis
	}
	content := func(gtx layout.Context) layout.Dimensions {
		return layout.Dimensions{Size: image.Pt(500, 40)}
	}
	d := fillRow(gtx, a.cols.selectedBg, content)

	if d.Size.Y != 40 {
		t.Errorf("fillRow height = %d, want the content height 40", d.Size.Y)
	}
	if d.Size.X != 836 {
		t.Errorf("fillRow width = %d, want the full offered width 836", d.Size.X)
	}
}

// TestRootFrameStatesRender walks the frame through the online window's
// empty, loading, error and populated states. Every state must fill the
// window exactly (positive main area) and never panic.
func TestRootFrameStatesRender(t *testing.T) {
	states := map[string]func(a *App){
		"first-run-form": func(a *App) {},
		"online-empty": func(a *App) {
			goOnline(a)
			a.mu.Lock()
			a.st.playlists, a.st.tracks, a.st.selected = nil, nil, -1
			a.mu.Unlock()
			a.snapshotState()
		},
		"loading-playlists": func(a *App) {
			goOnline(a)
			a.mu.Lock()
			a.st.playlists = nil
			a.st.playlistsLoading = true
			a.mu.Unlock()
			a.snapshotState()
		},
		"loading-tracks": func(a *App) {
			goOnline(a)
			a.mu.Lock()
			a.st.tracks = nil
			a.st.tracksLoading = true
			a.mu.Unlock()
			a.snapshotState()
		},
		"playlists-error": func(a *App) {
			goOnline(a)
			a.mu.Lock()
			a.st.playlists = nil
			a.st.playlistsErr = "server unreachable"
			a.mu.Unlock()
			a.snapshotState()
		},
		"tracks-error": func(a *App) {
			goOnline(a)
			a.mu.Lock()
			a.st.tracks = nil
			a.st.tracksErr = "tracks could not be loaded"
			a.mu.Unlock()
			a.snapshotState()
		},
		"populated-playing": func(a *App) { goOnline(a) },
	}

	for name, setup := range states {
		t.Run(name, func(t *testing.T) {
			a := newTestApp(t, config.Config{})
			setup(a)
			d := frameApp(a, windowWidthDp, windowHeightDp)
			want := image.Pt(windowWidthDp, windowHeightDp)
			if d.Size != want {
				t.Errorf("root = %v, want %v (window filled)", d.Size, want)
			}
		})
	}
}

// TestTransportBoundedWithAndWithoutQueue keeps the transport a bounded bar
// in both of its shapes: empty ("Nothing playing") and with a queue, where
// an extra text line and a progress bar render below the controls.
func TestTransportBoundedWithAndWithoutQueue(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)
	withQueue := a.layoutTransport(rigidSlotContext(&op.Ops{}, windowWidthDp, windowHeightDp))

	a.mu.Lock()
	a.st.ps = player.State{Volume: 70}
	a.mu.Unlock()
	a.snapshotState()
	empty := a.layoutTransport(rigidSlotContext(&op.Ops{}, windowWidthDp, windowHeightDp))

	if withQueue.Size.Y < empty.Size.Y {
		t.Errorf("transport with queue = %d, want at least the empty height %d",
			withQueue.Size.Y, empty.Size.Y)
	}
	for _, d := range []struct {
		name string
		h    int
	}{{"empty", empty.Size.Y}, {"with queue", withQueue.Size.Y}} {
		if d.h <= 0 || d.h > windowHeightDp/4 {
			t.Errorf("%s transport height = %d, want a bounded bar in (0, %d]",
				d.name, d.h, windowHeightDp/4)
		}
	}
}
