// Regression tests for the frame input paths beyond plain clicks: the
// Space play/pause shortcut, the track table's accelerated wheel scrolling,
// and the row click routing that lets the loved heart and rating stars be
// clicked without starting playback.
//
// The tests drive a real input.Router through frame-shaped passes, so the
// event routing — including gio's hit-testing of nested and overlapping
// input areas — is exercised exactly as in the running app.
package ui

import (
	"fmt"
	"image"
	"sync"
	"sync/atomic"

	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// eventTest bundles an App with a real input router and a frame-shaped
// context. Tests lay out what they need, call r.Frame to collect the input
// areas, queue pointer/key events, and run one more pass to drain them —
// the same flow as app.FrameEvent plus a frame of event delivery.
type eventTest struct {
	a   *App
	gtx layout.Context
	r   input.Router
}

func newEventTest(t *testing.T, a *App) *eventTest {
	t.Helper()
	et := &eventTest{a: a}
	et.gtx = layout.Context{Ops: new(op.Ops), Source: et.r.Source()}
	return et
}

// frame runs one full app frame against the router.
func (et *eventTest) frame() {
	et.gtx.Reset()
	et.gtx.Metric = unit.Metric{}
	et.gtx.Now = time.Now()
	et.gtx.Constraints = layout.Exact(image.Pt(windowWidthDp, windowHeightDp))
	et.a.frame(et.gtx)
	et.r.Frame(et.gtx.Ops)
}

// pressSpace queues a Space keystroke (press and release).
func (et *eventTest) pressSpace() {
	et.r.Queue(
		key.Event{Name: key.NameSpace, State: key.Press},
		key.Event{Name: key.NameSpace, State: key.Release},
	)
}

// seedTracks replaces the visible tracks with n synthetic ones so the
// table has content to scroll, and resyncs the row widgets the way the
// frame's event pass would.
func seedTracks(a *App, n int) {
	a.mu.Lock()
	tracks := make([]navidrome.Track, n)
	for i := range tracks {
		tracks[i] = navidrome.Track{
			ID: fmt.Sprintf("t%d", i), Title: fmt.Sprintf("Track %d", i),
			Artist: "Artist", Album: "Album", Duration: 300, TrackNum: i%12 + 1,
		}
	}
	a.st.tracks = tracks
	a.st.tracksPlaylist = "Big"
	a.st.selected = 0
	a.mu.Unlock()
	a.snapshotState()
	a.ensureRowWidgets()
	a.ensureRowEditWidgets()
}

// TestTableWheelScrollsOneRowPerNotch locks in the wheel-scroll speed: one
// wheel notch (10 scroll units) must advance the table about one row — not
// gio's built-in fixed 10 dp step, and not the scaled delta plus the list's
// own raw step on top. Overscrolling clamps at both ends.
func TestTableWheelScrollsOneRowPerNotch(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)
	const n = 40
	seedTracks(a, n)

	et := newEventTest(t, a)
	et.frame()

	rowPx := float32(a.w.trackList.Position.Length) / n
	if rowPx <= 0 {
		t.Fatalf("list Length = %d, want a positive content estimate after layout",
			a.w.trackList.Position.Length)
	}
	// Absolute scroll position: the list normalizes Position across layout
	// (a full row consumed turns Offset into First), so Offset alone is
	// not meaningful — First*rowHeight+Offset is.
	absPos := func() float32 {
		p := a.w.trackList.Position
		return float32(p.First)*rowPx + float32(p.Offset)
	}
	pos := f32.Pt(sidebarWidthDp+200, 400) // over the table rows
	tick := time.Duration(0)
	burst := func(dir float32, k int) {
		for i := 0; i < k; i++ {
			tick += 10 * time.Millisecond
			et.r.Queue(pointer.Event{
				Kind:     pointer.Scroll,
				Source:   pointer.Mouse,
				Position: pos,
				Scroll:   f32.Pt(0, wheelNotchUnits*dir),
				Time:     tick,
			})
		}
	}
	offsetWithin := func(want, tol float32, what string) {
		t.Helper()
		got := absPos()
		if d := got - want; d < -tol || d > tol {
			t.Errorf("%s: scroll position = %.1f, want %.1f (±%.0f) (First=%d Offset=%d)",
				what, got, want, tol, a.w.trackList.Position.First, a.w.trackList.Position.Offset)
		}
	}

	// One notch advances about one row. An offset of 0 means the
	// interceptor is dead; rowPx+10 means the list's own fixed step is
	// applied on top of the scaled one.
	burst(1, 1)
	et.frame()
	offsetWithin(rowPx, 2, "after one notch")

	// Twenty more notches accumulate linearly.
	burst(1, 20)
	et.frame()
	offsetWithin(21*rowPx, 23, "after 21 notches")

	// Far past the end, the position clamps with the last row visible.
	burst(1, 500)
	et.frame()
	if p := a.w.trackList.Position; p.First+p.Count != n {
		t.Errorf("after overscroll First+Count = %d, want %d (list clamped at the end)",
			p.First+p.Count, n)
	} else if p.First == 0 {
		t.Error("after overscroll First = 0, want the list to have scrolled")
	}

	// Far past the start, it clamps back to the very top.
	burst(-1, 1000)
	et.frame()
	if p := a.w.trackList.Position; p.First != 0 || p.Offset != 0 {
		t.Errorf("after overscroll up First = %d Offset = %d, want 0/0", p.First, p.Offset)
	}
}

// rowHarness aims clicks at exact cells of a single track row laid out at
// the window origin inside a real input router. Each pass mirrors the
// app's frame order: route row events first (draining clicks), then lay
// the row (registering its input areas), then hand the areas to the router.
type rowHarness struct {
	et      *eventTest
	pass    func()
	title   f32.Point
	heart   f32.Point
	star1   f32.Point
	star5   f32.Point
	rowH    int
	tick    time.Duration
	mu      sync.Mutex
	plays   int
	playing int
}

// playCount snapshots the recorded play handovers.
func (h *rowHarness) playCount() (calls, index int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.plays, h.playing
}

func newRowHarness(t *testing.T, a *App) *rowHarness {
	t.Helper()
	h := &rowHarness{et: newEventTest(t, a)}

	// Play requests are recorded, never handed to mpv.
	a.playQueue = func(_ *player.Player, _ []player.Track, index int) error {
		h.mu.Lock()
		h.plays++
		h.playing = index
		h.mu.Unlock()
		return nil
	}

	// Column geometry: the shared 16 dp gutters, three flexed text columns
	// (weights 0.37/0.30/0.30 of what remains — together the full share),
	// then the rigid heart (26 dp), stars (72 dp), plays (48 dp), time
	// (56 dp) and queue (34 dp) columns. Flex rounding shifts cells by a
	// pixel or two; the aim points sit well clear of the cell edges.
	var m unit.Metric
	tableW := windowWidthDp - sidebarWidthDp
	left := m.Dp(tableInset.Left)
	const heartW, starsW, playsW, timeW, queueW = 26, 72, 48, 56, 34
	texts := tableW - left - m.Dp(tableInset.Right) - heartW - starsW - playsW - timeW - queueW
	y := func() float32 { return float32(h.rowH / 2) }
	h.title = f32.Pt(float32(left+40), y())
	h.heart = f32.Pt(float32(left+texts+heartW/2), y())
	h.star1 = f32.Pt(float32(left+texts+heartW+starsW/10), y())
	h.star5 = f32.Pt(float32(left+texts+heartW+starsW*9/10), y())

	h.pass = func() {
		gtx := &h.et.gtx
		a.snapshotState() // as every production frame starts
		gtx.Reset()
		gtx.Metric = unit.Metric{}
		gtx.Now = time.Now()
		gtx.Constraints = layout.Constraints{
			Min: image.Pt(0, 0),
			Max: image.Pt(tableW, layoutListInf),
		}
		a.ensureRowEditWidgets()
		a.handleTableRowEvents(*gtx)
		d := a.layoutTrackRow(*gtx, 0)
		h.rowH = d.Size.Y
		h.et.r.Frame(gtx.Ops)
	}
	// First pass lays the row so the harness learns its height and the
	// router learns the input areas.
	h.pass()
	for _, p := range []*f32.Point{&h.title, &h.heart, &h.star1, &h.star5} {
		p.Y = float32(h.rowH / 2)
	}
	return h
}

// click sends a primary-button click at p and runs one routing pass. A
// Move precedes the press: gio only turns a release into a click for a
// pointer it has seen enter the area.
func (h *rowHarness) click(p f32.Point) {
	h.tick += 50 * time.Millisecond
	h.et.r.Queue(pointer.Event{
		Kind: pointer.Move, Source: pointer.Mouse,
		Position: p, Time: h.tick,
	})
	h.tick += 50 * time.Millisecond
	h.et.r.Queue(pointer.Event{
		Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary,
		Position: p, Time: h.tick,
	})
	h.tick += 50 * time.Millisecond
	h.et.r.Queue(pointer.Event{
		Kind: pointer.Release, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary,
		Position: p, Time: h.tick,
	})
	h.pass()
}

// TestTableRowClicksPlayButEditClicksDoNot is the regression guard for the
// clickable table love/rating controls: clicking a row's heart or stars
// edits that row's track optimistically (and on the server), while a click
// on any other part of the row plays from it. Because gio delivers nested
// pointer areas' events to parents too, an edit click also completes the
// row's own click — which must be suppressed, or loving a track would
// start playing it.
//
// TestTableRowsWithWheelInterceptorRouteAllPointerTargets lays out the full
// table (including the pass-through wheel interceptor), then exercises a row
// play click, love/rating controls, and scrollbar drag through the real router.
func TestTableRowsWithWheelInterceptorRouteAllPointerTargets(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	seedTracks(a, 40)
	var plays atomic.Int32
	a.playQueue = func(_ *player.Player, _ []player.Track, index int) error { plays.Add(1); return nil }
	et := newEventTest(t, a)
	et.frame()
	click := func(p f32.Point) {
		et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p})
		et.r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p})
		et.r.Queue(pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: p})
		et.frame()
	}
	// First visible row sits below the table header; these points are in the
	// actual laid-out cells at the standard test window size.
	click(f32.Pt(sidebarWidthDp+80, 220))
	waitFor(t, "full-table row play", func() bool { return plays.Load() == 1 })
	findTarget := func(x float32, hovered func() bool) f32.Point {
		t.Helper()
		for y := float32(120); y < 320; y += 2 {
			p := f32.Pt(x, y)
			et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p})
			et.frame()
			if hovered() {
				return p
			}
		}
		t.Fatal("pointer target not found in table")
		return f32.Point{}
	}
	click(findTarget(861, func() bool {
		for i := range a.w.rowLoveBtns {
			if a.w.rowLoveBtns[i].Hovered() {
				return true
			}
		}
		return false
	}))
	waitFor(t, "full-table heart", func() bool { return s.starRequests.Load() == 1 })
	click(findTarget(938, func() bool {
		for i := range a.w.rowStarsBtns {
			for k := range a.w.rowStarsBtns[i] {
				if a.w.rowStarsBtns[i][k].Hovered() {
					return true
				}
			}
		}
		return false
	}))
	waitFor(t, "full-table rating", func() bool { return s.ratingRequests.Load() == 1 })
	if plays.Load() != 1 {
		t.Fatal("editing metadata started playback")
	}
	// Locate the actual indicator rather than accidentally testing a content drag.
	var indicator f32.Point
	found := false
	for x := float32(windowWidthDp - 40); x < windowWidthDp && !found; x += 2 {
		indicator = f32.Pt(x, 180)
		et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: indicator})
		et.frame()
		found = a.w.trackList.IndicatorHovered()
	}
	if !found {
		t.Fatal("scrollbar indicator is not reachable")
	}
	before := a.w.trackList.Position
	et.r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: indicator})
	et.frame()
	end := indicator.Add(f32.Pt(0, 200))
	et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: end})
	et.frame()
	if !a.w.trackList.Scrollbar.Dragging() {
		t.Fatal("scrollbar did not receive drag")
	}
	et.r.Queue(pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: end})
	et.frame()
	after := a.w.trackList.Position
	if before.First == after.First && before.Offset == after.Offset {
		t.Fatal("scrollbar drag did not move the full table")
	}
}

func TestTableRowClicksPlayButEditClicksDoNot(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	seedTracks(a, 2)
	h := newRowHarness(t, a)

	// Heart click: loved, edited on the server, and not played.
	h.click(h.heart)
	waitFor(t, "heart click starred row 0", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.st.tracks) > 0 && a.st.tracks[0].IsStarred()
	})
	waitFor(t, "heart click sent a star request", func() bool { return s.starRequests.Load() == 1 })
	time.Sleep(30 * time.Millisecond)
	if calls, _ := h.playCount(); calls != 0 {
		t.Fatalf("heart click started playback %d time(s); edit clicks must not play", calls)
	}

	// Star click: rating 5 applied optimistically and sent; clicking the
	// current rating's star again clears it.
	h.click(h.star5)
	waitFor(t, "star click rated row 0", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.st.tracks) > 0 && a.st.tracks[0].Rating == 5
	})
	waitFor(t, "star click sent a rating request", func() bool { return s.ratingRequests.Load() == 1 })
	h.click(h.star5)
	waitFor(t, "same star click cleared the rating", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.st.tracks) > 0 && a.st.tracks[0].Rating == 0
	})
	waitFor(t, "clearing sent a second rating request", func() bool { return s.ratingRequests.Load() == 2 })
	time.Sleep(30 * time.Millisecond)
	if calls, _ := h.playCount(); calls != 0 {
		t.Fatalf("star click started playback %d time(s); edit clicks must not play", calls)
	}

	// Anywhere else on the row plays from it, with no extra edit requests.
	h.click(h.title)
	waitFor(t, "title click played row 0", func() bool {
		calls, _ := h.playCount()
		return calls == 1
	})
	time.Sleep(30 * time.Millisecond)
	if _, index := h.playCount(); index != 0 {
		t.Errorf("row click played index %d, want 0", index)
	}
	if n := s.starRequests.Load(); n != 1 {
		t.Errorf("star requests after a play click = %d, want 1", n)
	}
	if n := s.ratingRequests.Load(); n != 2 {
		t.Errorf("rating requests after a play click = %d, want 2", n)
	}
}

// TestSpaceTogglesPlaybackWithoutHijackingTextEntry covers the Space
// shortcut end to end through the input pipeline. transportPause is
// replaced with a counting stub (the same seam pattern as playQueue), so
// dispatch is observable without a real mpv player.
func TestSpaceTogglesPlaybackWithoutHijackingTextEntry(t *testing.T) {
	a, _, _ := newScrobbleApp(t)
	a.mu.Lock()
	a.st.ps = player.State{Queue: scrobbleQueue(), Index: 0}
	a.mu.Unlock()

	var mu sync.Mutex
	toggles := 0
	a.transportPause = func() {
		mu.Lock()
		toggles++
		mu.Unlock()
	}

	et := newEventTest(t, a)
	et.frame()
	togglesOf := func() int {
		mu.Lock()
		defer mu.Unlock()
		return toggles
	}

	// Online, no form, a loaded queue: Space toggles the transport.
	et.pressSpace()
	et.frame()
	waitFor(t, "space reached the transport action", func() bool { return togglesOf() == 1 })

	// The settings form covering the app swallows Space: no toggle fires
	// even with the queue still loaded.
	a.mu.Lock()
	a.settingsOpen = true
	a.mu.Unlock()
	a.snapshotState()
	et.frame()
	et.pressSpace()
	et.frame()
	time.Sleep(20 * time.Millisecond)
	if n := togglesOf(); n != 1 {
		t.Errorf("space while the settings form was open toggled %d more time(s), want 0", n-1)
	}

	// A focused connection editor keeps its keystrokes: the Space is
	// inserted into the server URL editor and toggles nothing. The form
	// stays open here — its editors only hold focus while laid out — so
	// both guards (form visible, editor focused) are in force.
	et.gtx.Execute(key.FocusCmd{Tag: &a.w.urlEd})
	et.frame()
	if !et.gtx.Focused(&a.w.urlEd) {
		t.Fatal("server URL editor did not take focus")
	}
	// Desktop text entry arrives as edit events, not raw key events; the
	// raw Space keystroke is what the shortcut filter would see.
	et.r.Queue(key.EditEvent{Text: " "})
	et.frame()
	et.pressSpace()
	et.frame()
	if got := a.w.urlEd.Text(); got != " " {
		t.Errorf("space in a focused editor produced %q, want a typed space", got)
	}
	time.Sleep(20 * time.Millisecond)
	if n := togglesOf(); n != 1 {
		t.Errorf("space in a focused editor toggled %d more time(s), want 0", n-1)
	}

	// Back online with the form closed and nothing focused, Space works
	// again — the guards are conditional, not sticky.
	a.mu.Lock()
	a.settingsOpen = false
	a.mu.Unlock()
	a.snapshotState()
	et.frame()
	et.pressSpace()
	et.frame()
	waitFor(t, "space reached the transport action again", func() bool { return togglesOf() == 2 })
}
