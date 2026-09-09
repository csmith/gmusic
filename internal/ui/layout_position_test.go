// Position and constraint regression tests for the sidebar's section
// rules, the centred album art and the centred search dialog. These go
// beyond reporting dimensions: the art tests pin the actual constraints
// layout.Center receives (its centring bounds — Direction.Center centres
// within the minimum constraints, so the bounds decide the position), the
// sidebar tests record every section slot's constraints and geometry
// through the layoutSidebarContent seam, and the search-dialog test
// hit-tests a result button's real position through a Gio input router.
package ui

import (
	"fmt"
	"image"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/unit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// queuePendingRun arms a temporary play-next run of n tracks, the way the
// play-next pump's appends leave the state.
func queuePendingRun(a *App, n int) {
	tracks := make([]player.Track, n)
	for i := range tracks {
		tracks[i] = player.Track{ID: fmt.Sprintf("x%d", i), Title: fmt.Sprintf("Temp %d", i), Artist: "Guest"}
	}
	a.mu.Lock()
	a.st.ps.PlayNext = tracks
	a.st.ps.PlayNextPos = 0
	a.mu.Unlock()
	a.snapshotState()
}

// sidebarRecorder records, per named slot of the sidebar's section stack,
// the constraints the vertical flex handed it and the dimensions it
// reported, in call order (rigid slots first, the flexed list last).
type sidebarRecorder struct {
	order []string
	cons  map[string]layout.Constraints
	dims  map[string]layout.Dimensions
}

func newSidebarRecorder() *sidebarRecorder {
	return &sidebarRecorder{
		cons: make(map[string]layout.Constraints),
		dims: make(map[string]layout.Dimensions),
	}
}

func (r *sidebarRecorder) wrap(name string, w layout.Widget) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		r.order = append(r.order, name)
		r.cons[name] = gtx.Constraints
		d := w(gtx)
		r.dims[name] = d
		return d
	}
}

// laySidebarContent runs the sidebar's section stack at sidebar width and
// the given height, with every slot recorded.
func laySidebarContent(a *App, h int) (*sidebarRecorder, layout.Dimensions) {
	rec := newSidebarRecorder()
	var ops op.Ops
	gtx := headlessContext(&ops, sidebarWidthDp, h)
	gtx.Constraints = layout.Constraints{
		Min: image.Pt(sidebarWidthDp, 0),
		Max: image.Pt(sidebarWidthDp, h),
	}
	return rec, a.layoutSidebarContent(gtx, rec.wrap)
}

// TestAlbumArtCenteredWithinSidebar pins the actual constraints behind the
// art's horizontal centring. Direction.Center centres a child within its
// *minimum* constraints; the old code clamped minimum and maximum both to
// the art square, so the centring bounds equalled the art itself and it
// stayed pinned at the left edge despite the layout.Center call.
func TestAlbumArtCenteredWithinSidebar(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a) // placeholder art (no cover fetched)

	var m unit.Metric
	side := m.Dp(artDisplayDp)
	innerW := sidebarWidthDp - 2*m.Dp(12) // inset area width

	// In the live layout, Direction.Center's child sees the minimum zeroed
	// and the maximum passed through — probe layoutArtSquare under exactly
	// those constraints. It must report the exact square, and the offered
	// width must be the full inset area, strictly wider than the square:
	// that is what makes Center's (bounds-art)/2 x offset positive.
	var ops op.Ops
	gtx := headlessContext(&ops, sidebarWidthDp, windowHeightDp)
	gtx.Constraints = layout.Constraints{Max: image.Pt(innerW, side)} // minimum zeroed, as Center does
	sq := a.layoutArtSquare(gtx, side)
	require.Equal(t, image.Pt(side, side), sq.Size, "placeholder must fill its exact square")
	assert.Greater(t, innerW, side, "inset area must be wider than the art square")

	// The section must span the whole sidebar — the lifted minimum that
	// gives Center its bounds. The clamping old code reported only
	// side+24 and sat off-centre by the inset slack it swallowed.
	var fullOps op.Ops
	gtx = headlessContext(&fullOps, sidebarWidthDp, windowHeightDp)
	gtx.Constraints = layout.Constraints{
		Min: image.Pt(sidebarWidthDp, 0),
		Max: image.Pt(sidebarWidthDp, windowHeightDp),
	}
	d := a.layoutNowPlayingArt(gtx)
	assert.Equal(t, image.Pt(sidebarWidthDp, side+12), d.Size)

	// With a decoded cover the square and bounds hold unchanged: ScaleDown
	// inside the exact square reports the square itself.
	a.snap.curArt = paint.NewImageOp(image.NewNRGBA(image.Rect(0, 0, 8, 8)))
	var imgOps op.Ops
	gtx = headlessContext(&imgOps, sidebarWidthDp, windowHeightDp)
	gtx.Constraints = layout.Constraints{Max: image.Pt(innerW, side)}
	assert.Equal(t, image.Pt(side, side), a.layoutArtSquare(gtx, side).Size,
		"decoded cover must fill the same square")
}

// TestSidebarSectionRulesPositionAndDoNotDouble pins the sidebar's faint
// section dividers through the recorded slot geometry: a rule under the
// heading, one between the playlist list and the queue area, and — only
// while a queue section is actually shown — one between the queue section
// and the album art. With the queue idle the collapsed slot must not leave
// two rules stacked. Each rule is one pixel thin and spans the full
// sidebar width, and the recorded geometry puts every rule exactly on the
// boundary it separates.
func TestSidebarSectionRulesPositionAndDoNotDouble(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	// Queue idle: exactly two rules. A queue/art rule here would double up
	// across the collapsed queue slot, drawing two separators between the
	// list and the art. (Recorded call order: gio lays a flex's rigid
	// children before its flexed ones, so the playlist list is recorded
	// last even though it renders between the error line and rule-queue —
	// the fill and origin checks below pin its visual position.)
	rec, d := laySidebarContent(a, windowHeightDp)
	assert.Equal(t, sidebarWidthDp, d.Size.X)
	assert.Equal(t, []string{
		"header", "rule-heading", "playlists-error", "rule-queue", "art", "playlists",
	}, rec.order, "idle sidebar: queue slot and its closing rule must be absent")
	for _, name := range []string{"rule-heading", "rule-queue"} {
		require.Equal(t, image.Pt(sidebarWidthDp, 1), rec.dims[name].Size,
			"%s must span the sidebar, one pixel thin", name)
	}

	headerH := rec.dims["header"].Size.Y
	errH := rec.dims["playlists-error"].Size.Y
	artH := rec.dims["art"].Size.Y

	// The flex hands the flexed list an exact main-axis size and the list
	// must fill it: no gap may open between the sections, so the recorded
	// heights fully determine every section's on-screen y origin.
	flexSize := rec.cons["playlists"].Max.Y
	require.Equal(t, flexSize, rec.cons["playlists"].Min.Y, "flexed slot has an exact main-axis size")
	assert.Equal(t, flexSize, rec.dims["playlists"].Size.Y, "playlist list must fill its flexed slot")
	assert.Equal(t, windowHeightDp, headerH+1+errH+flexSize+1+artH,
		"sections must stack without gaps to exactly the offered height")

	// Gio-derived ordering: every rigid slot is offered exactly the space
	// still remaining after the rigid slots laid out before it, so the
	// recorded maxima pin each rule and the art to their boundaries.
	assert.Equal(t, windowHeightDp-headerH, rec.cons["rule-heading"].Max.Y,
		"rule-heading directly follows the heading")
	assert.Equal(t, windowHeightDp-headerH-1-errH, rec.cons["rule-queue"].Max.Y,
		"rule-queue follows heading, its rule and the error line")
	assert.Equal(t, windowHeightDp-headerH-1-errH-1, rec.cons["art"].Max.Y,
		"art is the last rigid slot of the idle sidebar")
	// On-screen origins: the flexed list renders between the error line
	// and rule-queue, so rule-queue sits exactly one rule above the art's
	// top edge.
	assert.Equal(t, windowHeightDp-artH, headerH+1+errH+flexSize+1,
		"rule-queue origin is exactly one rule above the art")

	// With a run pending, the queue section appears and its closing rule
	// separates it from the album art.
	queuePendingRun(a, 2)
	rec, _ = laySidebarContent(a, windowHeightDp)
	assert.Equal(t, []string{
		"header", "rule-heading", "playlists-error", "rule-queue", "queue", "rule-art", "art", "playlists",
	}, rec.order, "queued sidebar: three rules around the three sections")
	for _, name := range []string{"rule-heading", "rule-queue", "rule-art"} {
		require.Equal(t, image.Pt(sidebarWidthDp, 1), rec.dims[name].Size,
			"%s must span the sidebar, one pixel thin", name)
	}

	queueH := rec.dims["queue"].Size.Y
	require.Greater(t, queueH, 0)
	headerH = rec.dims["header"].Size.Y
	errH = rec.dims["playlists-error"].Size.Y
	artH = rec.dims["art"].Size.Y
	flexSize = rec.cons["playlists"].Max.Y
	assert.Equal(t, flexSize, rec.dims["playlists"].Size.Y,
		"playlist list must still fill its flexed slot")
	assert.Equal(t, windowHeightDp, headerH+1+errH+flexSize+1+queueH+1+artH,
		"queued sections must stack without gaps to exactly the offered height")
	// Boundaries: the queue section is the rigid slot between rule-queue
	// and rule-art, which sits exactly one rule above the art.
	assert.Equal(t, windowHeightDp-headerH-1-errH-1, rec.cons["queue"].Max.Y,
		"queue section directly follows rule-queue")
	assert.Equal(t, windowHeightDp-headerH-1-errH-1-queueH-1, rec.cons["art"].Max.Y,
		"art directly follows rule-art")
	assert.Equal(t, windowHeightDp-artH, headerH+1+errH+flexSize+1+queueH+1,
		"rule-art origin is exactly one rule above the art")
}

// TestSidebarDegradesGracefullyAtSmallHeights covers short windows with an
// idle and a populated queue: the sidebar never reports more than it is
// offered, the album art shrinks to the height actually left (vanishing
// entirely when even its insets no longer fit), the rules stay one-pixel
// separators, and full frames at small sizes still fill the window exactly.
func TestSidebarDegradesGracefullyAtSmallHeights(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)
	queuePendingRun(a, 2)

	// Per-slot behaviour at shrinking heights. The rigid prefix (header,
	// rules, error, queue) keeps its size; the art must never exceed what
	// is actually left for it.
	for _, h := range []int{windowHeightDp, 300, 200, 120, 24, 0} {
		rec, _ := laySidebarContent(a, h)
		for _, name := range []string{"rule-heading", "rule-queue"} {
			require.Equal(t, image.Pt(sidebarWidthDp, 1), rec.dims[name].Size,
				"%s at height %d", name, h)
		}
		rigidPrefix := rec.dims["header"].Size.Y + 1 + rec.dims["playlists-error"].Size.Y + 1 +
			rec.dims["queue"].Size.Y + 1
		avail := max(h-rigidPrefix, 0)
		art := rec.dims["art"]
		assert.LessOrEqual(t, art.Size.Y, avail,
			"art height %d at offered %d (rigid prefix %d)", art.Size.Y, h, rigidPrefix)
		if avail == 0 {
			assert.Equal(t, image.Point{}, art.Size, "art must vanish at height %d", h)
		}
	}

	// The sidebar as a whole stays within its slot at every height — the
	// sections may clip, but the reported size must not overflow.
	for _, h := range []int{windowHeightDp, 300, 120, 24, 0} {
		var ops op.Ops
		gtx := headlessContext(&ops, sidebarWidthDp, h)
		gtx.Constraints = layout.Constraints{
			Min: image.Pt(sidebarWidthDp, 0),
			Max: image.Pt(sidebarWidthDp, h),
		}
		d := a.layoutSidebar(gtx)
		assert.Equal(t, sidebarWidthDp, d.Size.X, "sidebar width at height %d", h)
		assert.LessOrEqual(t, d.Size.Y, h, "sidebar height at offered %d", h)
	}

	// Full frames at small sizes fill the window exactly, queue present…
	for _, sz := range []image.Point{{X: 700, Y: 500}, {X: 700, Y: 300}, {X: 700, Y: 160}} {
		assert.Equal(t, sz, frameApp(a, sz.X, sz.Y).Size, "frame with queue at %v", sz)
	}
	// …and idle.
	queuePendingRun(a, 0)
	for _, sz := range []image.Point{{X: 700, Y: 300}, {X: 700, Y: 160}} {
		assert.Equal(t, sz, frameApp(a, sz.X, sz.Y).Size, "frame without queue at %v", sz)
	}
}

// TestSearchDialogCentredOverWholeWindow pins the dialog's real position:
// the panel is centred horizontally and vertically across the full window,
// transport bar included. It hit-tests the first result's action button
// through a real input router: first with the panel laid out alone at the
// origin (learning the button's offset within the panel), then in a full
// app frame, where the same offset lands on the button only if the panel
// sits at ((W-w)/2, (H-h)/2) — the whole-window centre. The old code's
// Stacked-child constraints zeroed Direction.Center's centring bounds and
// pinned the panel to the window's top-left corner.
func TestSearchDialogCentredOverWholeWindow(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)
	a.searchOpen = true
	a.mu.Lock()
	a.st.searchResults = []navidrome.Track{
		{ID: "s1", Title: "Hit", Artist: "Stars", Album: "Alb", Duration: 200},
		{ID: "s2", Title: "Second"},
	}
	a.mu.Unlock()
	a.snapshotState()
	a.ensureSearchWidgets()

	et := newEventTest(t, a)
	gtx := &et.gtx
	hovered := func() bool {
		return a.w.searchQueueBtns[0].Hovered() || a.w.searchPlayBtns[0].Hovered()
	}

	// Pass 1: the panel alone at the window origin, scanned for a result
	// action button.
	var inPanel f32.Point
	panelPass := func() {
		gtx.Reset()
		gtx.Metric = unit.Metric{}
		gtx.Now = time.Now()
		gtx.Constraints = layout.Exact(image.Pt(searchPanelWidthDp, searchPanelHeightDp))
		a.layoutSearchPanel(*gtx)
		et.r.Frame(gtx.Ops)
	}
	panelPass()
	var m unit.Metric
	// The action buttons sit at the row's right edge, inside the border
	// and the 12 dp inset: queue rightmost, then a 2 dp gap, then play.
	bodyRight := float32(searchPanelWidthDp) - float32(m.Dp(12)) - 1
	queueX := bodyRight - float32(m.Dp(iconButtonSizeDp))/2
	playX := queueX - float32(m.Dp(iconButtonSizeDp)) - 2 - float32(m.Dp(iconButtonSizeDp))/2
scan:
	for y := 40; y <= 320; y += 2 {
		for _, x := range []float32{queueX, playX} {
			p := f32.Pt(x, float32(y))
			et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p})
			panelPass()
			if hovered() {
				inPanel = p
				break scan
			}
		}
	}
	require.NotEqual(t, f32.Point{}, inPanel,
		"first result's action button not found inside the panel")

	// Pass 2: the full frame. Hover is edge-triggered (gio fires Enter
	// only when the pointer moves into an area), so first park the pointer
	// on a neutral point, then move to the button's expected position:
	// the whole-window-centred panel origin plus its in-panel offset.
	origin := f32.Pt(
		float32(windowWidthDp-searchPanelWidthDp)/2,
		float32(windowHeightDp-searchPanelHeightDp)/2,
	)
	at := origin.Add(inPanel)
	et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(5, 5)})
	et.frame()
	et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: at})
	et.frame()
	assert.True(t, hovered(),
		"search dialog is not centred over the whole window: no result action under %v (expected panel origin %v)",
		at, origin)

	// The old top-left placement stays dead: at the bare in-panel offset
	// — where the button would sit with the panel pinned to the origin —
	// nothing may hover.
	et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: inPanel})
	et.frame()
	assert.False(t, hovered(),
		"a result action hovers at the un-centred panel offset %v", inPanel)
}
