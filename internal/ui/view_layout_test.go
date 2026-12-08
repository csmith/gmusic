package ui

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"reflect"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
		{ID: "t1", Title: "Slow Tide", Artist: "Mock Artist A", Album: "Wavetable", Duration: 300, TrackNum: 3},
		{ID: "t2", Title: "Glass Harbour", Artist: "Mock Artist B", Album: "Wavetable", Duration: 310, TrackNum: 4},
		{ID: "t3", Title: "Northern Lights", Artist: "Mock Artist C", Album: "Long Play", Duration: 290, TrackNum: 1},
	}
	a.st.tracksPlaylist = "Chill Mix"
	a.st.selected = 0
	a.st.playerReady = true
	a.st.ps = player.State{
		Queue: []player.Track{
			{ID: "t1", Title: "Slow Tide", Artist: "Mock Artist A", Album: "Wavetable", Duration: 300},
		},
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
	a.ensureRowEditWidgets()
}

// rigidSlotContext mimics a vertical Flex's Rigid slot: zero minimum, and the
// whole window as maximum since Rigid children are laid out first.
func rigidSlotContext(ops *op.Ops, w, h int) layout.Context {
	gtx := headlessContext(ops, w, h)
	gtx.Constraints = layout.Constraints{Max: image.Pt(w, h)}
	return gtx
}

func TestTransportBoundedHeightAsRigidChild(t *testing.T) {
	// A background fill returning Constraints.Max from a Stack Expanded child
	// once inflated the transport to the whole window, starving the main area.
	a := newTestApp(t, config.Config{})
	goOnline(a)

	d := a.layoutTransport(rigidSlotContext(&op.Ops{}, windowWidthDp, windowHeightDp))

	assert.Equal(t, windowWidthDp, d.Size.X, "transport width")
	require.Positive(t, d.Size.Y, "transport height")
	require.LessOrEqual(
		t,
		d.Size.Y,
		windowHeightDp/2,
		"transport height must be a bounded bar; expanded fill consumed the window",
	)
}

func TestMainPositiveDimensions(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	mainH := windowHeightDp - 100
	var ops op.Ops
	gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
	gtx.Constraints = layout.Exact(image.Pt(windowWidthDp, mainH))
	d := a.layoutMain(gtx)

	assert.Equal(t, windowWidthDp, d.Size.X, "main width (sidebar %d + flexed tracks)", sidebarWidthDp)
	assert.Equal(t, mainH, d.Size.Y, "main height")
}

func TestSidebarFixedWidth(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	var ops op.Ops
	gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
	gtx.Constraints = layout.Constraints{Max: image.Pt(windowWidthDp, windowHeightDp)}
	d := a.layoutSidebar(gtx)

	assert.Equal(t, sidebarWidthDp, d.Size.X, "sidebar width")
	assert.LessOrEqual(t, d.Size.Y, windowHeightDp, "sidebar height exceeds offered")
}

func TestTableMetadataColumnsRender(t *testing.T) {
	for name, trs := range map[string][]navidrome.Track{
		"with-metadata": {
			{
				ID:        "t1",
				Title:     "Slow Tide",
				Artist:    "A",
				Album:     "Wavetable",
				Duration:  300,
				TrackNum:  3,
				PlayCount: 12,
				Rating:    4,
				Starred:   "2024-05-01T10:00:00Z",
			},
			{
				ID:       "t2",
				Title:    "Glass Harbour",
				Artist:   "B",
				Album:    "Wavetable",
				Duration: 310,
				TrackNum: 4,
			},
		},
		"zero-metadata": {
			{ID: "t1", Title: "Slow Tide", Artist: "A", Album: "Wavetable", Duration: 300},
		},
	} {
		t.Run(
			name,
			func(t *testing.T) {
				a := newTestApp(t, config.Config{})
				goOnline(a)
				a.mu.Lock()
				a.st.tracks = trs
				a.mu.Unlock()
				a.snapshotState()

				// The whole window still renders and fills exactly.
				d := frameApp(a, windowWidthDp, windowHeightDp)
				assert.Equal(t, image.Pt(windowWidthDp, windowHeightDp), d.Size, "root")

				// Each row is laid out in the table's width and stays a row.
				var ops op.Ops
				gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
				gtx.Constraints = layout.Constraints{
					Min: image.Point{},
					Max: image.Pt(windowWidthDp-sidebarWidthDp, layoutListInf),
				}
				for i := range trs {
					rd := a.layoutTrackRow(gtx, i)
					assert.Equal(t, windowWidthDp-sidebarWidthDp, rd.Size.X, "row %d width", i)
					assert.Positive(t, rd.Size.Y, "row %d height must be a bounded positive row", i)
					assert.LessOrEqual(t, rd.Size.Y, 200, "row %d height must be a bounded positive row", i)
				}
			},
		)
	}
}

func TestTransportShowsCurrentTrackMeta(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a) // queue plays t1

	// No metadata yet: the widget renders nothing and the transport keeps
	// its bounded shape.
	require.Equal(
		t,
		image.Point{},
		a.layoutTransportMeta(headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp)).Size,
		"meta widget without metadata must be empty",
	)
	d := a.layoutTransport(rigidSlotContext(&op.Ops{}, windowWidthDp, windowHeightDp))
	require.Positive(t, d.Size.Y, "transport height must be bounded")
	require.LessOrEqual(t, d.Size.Y, windowHeightDp/4, "transport height must be bounded")

	// Metadata known: loved + 4 stars render.
	a.mu.Lock()
	a.metaByID = map[string]navidrome.Track{
		"t1": {ID: "t1", Rating: 4, Starred: "2024-05-01T10:00:00Z", CoverArt: "cv-1"},
	}
	a.mu.Unlock()
	a.snapshotState()
	require.True(t, a.snap.curMetaOK, "snapshot meta must be known")
	require.Equal(t, 4, a.snap.curMeta.Rating, "snapshot meta rating")
	require.True(t, a.snap.curMeta.IsStarred(), "snapshot meta must be loved")
	md := a.layoutTransportMeta(headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp))
	require.Positive(t, md.Size.X, "meta widget with metadata width")
	require.Positive(t, md.Size.Y, "meta widget with metadata height")

	// Unloved, unrated metadata still renders (placeholder heart, dim stars).
	a.mu.Lock()
	a.metaByID["t1"] = navidrome.Track{ID: "t1"}
	a.mu.Unlock()
	a.snapshotState()
	require.Positive(
		t,
		a.layoutTransportMeta(headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp)).Size.X,
		"meta widget with unrated metadata collapsed",
	)

	// The full frame still fills the window with the widget present.
	assert.Equal(
		t,
		image.Pt(windowWidthDp, windowHeightDp),
		frameApp(a, windowWidthDp, windowHeightDp).Size,
		"frame with meta",
	)
}

func TestFillRowListElementSize(t *testing.T) {
	// material.List gives each element an unbounded main axis; a fill reporting
	// Constraints.Max would make every row enormous.
	a := New(config.Config{}, config.DefaultState(), testStore(t), testLogger())

	var ops op.Ops
	gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
	gtx.Constraints = layout.Constraints{
		Min: image.Point{},
		Max: image.Pt(836, layoutListInf), // tracks area width, list main axis
	}
	for _, focused := range []bool{false, true} {
		d := a.fillRow(
			gtx,
			a.cols.selectedBg,
			focused,
			func(gtx layout.Context) layout.Dimensions {
				return layout.Dimensions{Size: image.Pt(500, 40)}
			},
		)

		assert.Equal(t, 40, d.Size.Y, "fillRow height must be the content height (focused=%v)", focused)
		assert.Equal(t, 836, d.Size.X, "fillRow width must be the full offered width (focused=%v)", focused)
	}
}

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
		t.Run(
			name,
			func(t *testing.T) {
				a := newTestApp(t, config.Config{})
				setup(a)
				d := frameApp(a, windowWidthDp, windowHeightDp)
				assert.Equal(t, image.Pt(windowWidthDp, windowHeightDp), d.Size, "root must fill the window")
			},
		)
	}
}

func TestTransportBoundedWithAndWithoutQueue(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)
	withQueue := a.layoutTransport(rigidSlotContext(&op.Ops{}, windowWidthDp, windowHeightDp))

	a.mu.Lock()
	a.st.ps = player.State{Volume: 70}
	a.mu.Unlock()
	a.snapshotState()
	empty := a.layoutTransport(rigidSlotContext(&op.Ops{}, windowWidthDp, windowHeightDp))

	assert.GreaterOrEqual(t, withQueue.Size.Y, empty.Size.Y, "transport with queue must be at least the empty height")
	for _, d := range []struct {
		name string
		h    int
	}{
		{"empty", empty.Size.Y},
		{"with queue", withQueue.Size.Y},
	} {
		assert.Positive(t, d.h, "%s transport height must be a bounded bar", d.name)
		assert.LessOrEqual(t, d.h, windowHeightDp/4, "%s transport height must be a bounded bar", d.name)
	}
}

// columnProbe records the constraints each wrapped widget received and the
// dimensions it reported. Entries are tagged with the column index because
// Flex invokes rigid children before flexed ones — recorded order is call
// order, not visual order — and reorders them by column for comparison.
type columnProbe struct {
	cons  []layout.Constraints
	dims  []layout.Dimensions
	byCol map[int]int // column index -> recorded position
}

func (p *columnProbe) wrap(col int, w layout.Widget) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		if p.byCol == nil {
			p.byCol = make(map[int]int)
		}
		p.byCol[col] = len(p.dims)
		p.cons = append(p.cons, gtx.Constraints)
		d := w(gtx)
		p.dims = append(p.dims, d)
		return d
	}
}

// at returns the recorded facts for visual column col.
func (p *columnProbe) at(col int) (layout.Constraints, layout.Dimensions) {
	i := p.byCol[col]
	return p.cons[i], p.dims[i]
}

// tableAreaContext hands out what the header (a Rigid child of the tracks
// Flex) and the rows (material.List elements) both see: the full tracks-area
// width on the cross axis and an effectively unbounded main axis.
func tableAreaContext(ops *op.Ops, tableW int) layout.Context {
	gtx := headlessContext(ops, tableW, windowHeightDp)
	gtx.Constraints = layout.Constraints{
		Min: image.Pt(tableW, 0),
		Max: image.Pt(tableW, layoutListInf),
	}
	return gtx
}

func TestTableHeaderAlignsWithRows(t *testing.T) {
	// The header once missed the rows' 16 dp gutter and cell padding, so labels
	// sat left of their columns.
	a := newTestApp(t, config.Config{})
	goOnline(a)

	tableW := windowWidthDp - sidebarWidthDp
	lay := func(cells []layout.Widget, p *columnProbe) layout.Dimensions {
		wrapped := make([]layout.Widget, len(cells))
		for k, c := range cells {
			wrapped[k] = p.wrap(k, c)
		}
		var ops op.Ops
		gtx := tableAreaContext(&ops, tableW)
		return tableInset.Layout(
			gtx,
			func(gtx layout.Context) layout.Dimensions {
				return tableColumns(gtx, wrapped...)
			},
		)
	}

	var hp, rp columnProbe
	hd := lay(a.tableHeaderCells(), &hp)
	rd := lay(a.tableRowCells(0), &rp)

	assert.Equal(t, tableW, hd.Size.X, "header width")
	assert.Equal(t, tableW, rd.Size.X, "row width")
	require.NotEmpty(t, hp.dims, "probed no header cells")
	require.Len(t, rp.dims, len(hp.dims), "header and row cell counts differ")

	// Columns in visual order: title, artist, album, loved, rating, plays,
	// duration.
	hx, rx := 0, 0
	for col := range hp.dims {
		hc, hd2 := hp.at(col)
		rc, rd2 := rp.at(col)
		assert.Equal(t, hc, rc, "column %d constraints differ", col)
		assert.Positive(t, hd2.Size.X, "header column %d width", col)
		assert.Positive(t, hd2.Size.Y, "header column %d height", col)
		assert.Positive(t, rd2.Size.X, "row column %d width", col)
		assert.Positive(t, rd2.Size.Y, "row column %d height", col)
		assert.Equal(t, hd2.Size.X, rd2.Size.X, "column %d width: header vs row", col)
		assert.Equal(t, hx, rx, "column %d x-origin: header vs row — layers misaligned", col)
		hx += hd2.Size.X
		rx += rd2.Size.X
	}

	// The album-position column is gone: eight cells, led by the three
	// wide text columns — not a narrow "#" gutter touching the title —
	// and ending with the narrow queue action.
	require.Len(t, hp.dims, 8, "table columns")
	_, title := hp.at(0)
	assert.GreaterOrEqual(t, title.Size.X, tableW/4, "title column must be a wide flexed text column")
}

func TestAlbumCell(t *testing.T) {
	// Every variant must fill the album column's exact width; the shared column
	// grid depends on it.
	a := newTestApp(t, config.Config{})
	goOnline(a)

	// Capture the constraints tableColumns actually hands the album cell.
	tableW := windowWidthDp - sidebarWidthDp
	var rp columnProbe
	wrapped := make([]layout.Widget, 8)
	for k, c := range a.tableRowCells(0) {
		wrapped[k] = rp.wrap(k, c)
	}
	var ops op.Ops
	gtx := tableAreaContext(&ops, tableW)
	tableInset.Layout(
		gtx,
		func(gtx layout.Context) layout.Dimensions {
			return tableColumns(gtx, wrapped...)
		},
	)
	ac, _ := rp.at(2)
	share := ac.Min.X
	require.Positive(t, share, "album column share")
	require.Less(t, share, tableW, "album column share must be a bounded flexed share")

	for name, cell := range map[string]layout.Widget{
		"album+position": a.albumCell("Wavetable", 3, a.cols.secondary),
		"album-only":     a.albumCell("Wavetable", 0, a.cols.secondary),
		"position-only":  a.albumCell("", 7, a.cols.secondary),
		"empty":          a.albumCell("", 0, a.cols.secondary),
	} {
		var ops op.Ops
		gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
		gtx.Constraints = ac
		d := cell(gtx)
		assert.Equal(t, share, d.Size.X, "%s: album cell width must be the full column share", name)
		assert.Positive(t, d.Size.Y, "%s: album cell height must be a bounded positive row cell", name)
		assert.LessOrEqual(t, d.Size.Y, 60, "%s: album cell height must be a bounded positive row cell", name)
	}

	// A long album name truncates without pushing the cell wider than the
	// column share.
	var longOps op.Ops
	gtx = headlessContext(&longOps, windowWidthDp, windowHeightDp)
	gtx.Constraints = ac
	long := strings.Repeat("Wavetable ", 40)
	assert.Equal(t, share, a.albumCell(long, 3, a.cols.secondary)(gtx).Size.X, "long album width")
}

func TestAlbumArtSquareWithoutBorder(t *testing.T) {
	// The section spans the whole sidebar width so layout.Center has room to
	// centre the art.
	a := newTestApp(t, config.Config{})
	goOnline(a)

	var m unit.Metric
	want := image.Pt(sidebarWidthDp, m.Dp(artDisplayDp)+12) // square + T 8 B 4, full sidebar width
	lay := func() layout.Dimensions {
		var ops op.Ops
		gtx := headlessContext(&ops, sidebarWidthDp, windowHeightDp)
		gtx.Constraints = layout.Constraints{
			Min: image.Pt(sidebarWidthDp, 0),
			Max: image.Pt(sidebarWidthDp, windowHeightDp),
		}
		return a.layoutNowPlayingArt(gtx)
	}

	// Placeholder (no art fetched).
	a.snap.curArt = paint.ImageOp{}
	assert.Equal(t, want, lay().Size, "placeholder art must be the full-width square section")

	// A small decoded cover must not shrink the footprint.
	a.snap.curArt = paint.NewImageOp(image.NewNRGBA(image.Rect(0, 0, 8, 8)))
	assert.Equal(t, want, lay().Size, "small cover must keep the fixed section")
}

func TestTransportEditControlsGeometry(t *testing.T) {
	// The controls once derived their clip from inherited Constraints.Min, which
	// inset parents do not zero. The clip collapsed and the controls shrank to
	// bare icons.
	a := newTestApp(t, config.Config{})
	goOnline(a) // queue plays t1
	a.mu.Lock()
	a.metaByID = map[string]navidrome.Track{
		"t1": {ID: "t1", Rating: 3, Starred: "2024-05-01T10:00:00Z"},
	}
	a.mu.Unlock()
	a.snapshotState()

	var m unit.Metric
	sq := m.Dp(editTargetDp)

	// Each control alone: an exact square, in a context that does not
	// constrain it.
	hit := func(cl *widget.Clickable, kind iconKind, iconDp int) image.Point {
		var ops op.Ops
		return a.editControl(
			rigidSlotContext(&ops, windowWidthDp, windowHeightDp),
			cl,
			kind,
			iconDp,
			a.cols.accent,
			"test",
		).Size
	}
	assert.Equal(t, image.Pt(sq, sq), hit(&a.w.loveBtn, iconHeart, editHeartDp), "love control must be square")
	for k := range a.w.ratingBtns {
		assert.Equal(
			t,
			image.Pt(sq, sq),
			hit(&a.w.ratingBtns[k], iconStar, editStarDp),
			"star control %d must be square",
			k,
		)
	}

	// The assembled widget: heart + 5 stars, all full squares, plus gaps.
	md := a.layoutTransportMeta(rigidSlotContext(&op.Ops{}, windowWidthDp, windowHeightDp))
	minX := 6*sq + m.Dp(4) + 4*m.Dp(2) // heart + spacer + 5 stars + 4 star gaps
	assert.GreaterOrEqual(t, md.Size.X, minX, "meta widget width (6 full targets + gaps)")
	assert.Equal(t, sq, md.Size.Y, "meta widget height must be the dp target")
}

func TestPaintIconRendersEveryShape(t *testing.T) {
	// A kind missing from paintIcon's switch would render an empty box. Gio
	// exposes no recorded ops to tests, so the pixel check is the Xvfb smoke
	// test.
	for kind := iconPlay; kind <= iconSearch; kind++ {
		var ops op.Ops
		d := paintIcon(headlessContext(&ops, 64, 64), color.NRGBA{A: 0xff}, unit.Dp(20), kind)
		assert.Equal(t, image.Pt(20, 20), d.Size, "icon %d size", kind)
	}
}

func TestSidebarHeaderActionsRender(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	actions := a.sidebarHeaderActions()
	require.Len(t, actions, 3, "sidebar header actions (search + refresh + settings)")
	var m unit.Metric
	want := image.Pt(m.Dp(iconButtonSizeDp), m.Dp(iconButtonSizeDp))
	for k, action := range actions {
		var ops op.Ops
		gtx := rigidSlotContext(&ops, sidebarWidthDp, windowHeightDp)
		assert.Equal(t, want, action(gtx).Size, "action %d must be the icon-button square", k)
	}

	// While playlists reload, the refresh slot shows the loader; the
	// settings cog stays a steady square beside it.
	a.mu.Lock()
	a.st.playlistsLoading = true
	a.mu.Unlock()
	a.snapshotState()
	actions = a.sidebarHeaderActions()
	var ops op.Ops
	gtx := rigidSlotContext(&ops, sidebarWidthDp, windowHeightDp)
	loader := actions[1](gtx)
	assert.Positive(t, loader.Size.X, "loading slot must render a loader")
	assert.Positive(t, loader.Size.Y, "loading slot must render a loader")
	assert.Equal(t, want, actions[2](gtx).Size, "settings cog while loading")
}

func TestRootFrameNarrowLayouts(t *testing.T) {
	// At 360x640 the flexed text columns collapse to nothing. That is tolerated,
	// but the layout must stay stable and aligned.
	for _, sz := range []image.Point{
		{X: 700, Y: 500},
		{X: 360, Y: 640},
	} {
		name := fmt.Sprintf("%dx%d", sz.X, sz.Y)
		t.Run(
			name,
			func(t *testing.T) {
				a := newTestApp(t, config.Config{})
				goOnline(a)

				d := frameApp(a, sz.X, sz.Y)
				assert.Equal(t, sz, d.Size, "root")
				td := a.layoutTransport(rigidSlotContext(&op.Ops{}, sz.X, sz.Y))
				assert.Positive(t, td.Size.Y, "transport height at %s must be a bounded bar", name)
				assert.LessOrEqual(t, td.Size.Y, sz.Y/2, "transport height at %s must be a bounded bar", name)

				// Header and row still agree at the narrower width.
				tableW := sz.X - sidebarWidthDp
				require.Positive(t, tableW, "no tracks area at %s", name)
				lay := func(cells []layout.Widget, p *columnProbe) layout.Dimensions {
					wrapped := make([]layout.Widget, len(cells))
					for k, c := range cells {
						wrapped[k] = p.wrap(k, c)
					}
					var ops op.Ops
					gtx := tableAreaContext(&ops, tableW)
					return tableInset.Layout(
						gtx,
						func(gtx layout.Context) layout.Dimensions {
							return tableColumns(gtx, wrapped...)
						},
					)
				}
				var hp, rp columnProbe
				hd := lay(a.tableHeaderCells(), &hp)
				rd := lay(a.tableRowCells(0), &rp)
				assert.Equal(t, tableW, hd.Size.X, "%s: header width", name)
				assert.Equal(t, tableW, rd.Size.X, "%s: row width", name)
				hx, rx := 0, 0
				for col := range hp.dims {
					_, hd2 := hp.at(col)
					_, rd2 := rp.at(col)
					assert.Equal(t, hd2.Size.X, rd2.Size.X, "%s: column %d width header vs row", name, col)
					assert.Equal(t, hx, rx, "%s: column %d origins diverge (header vs row)", name, col)
					hx += hd2.Size.X
					rx += rd2.Size.X
				}
			},
		)
	}
}

func TestSidebarPlayNextSectionRenders(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	// No pending run: zero dimensions, the sidebar ends at the art. The
	// section is called here the way the sidebar's Flex calls it: a Rigid
	// slot with the minimum zeroed (an Exact context would force a fill).
	var ops op.Ops
	require.Equal(
		t,
		image.Point{},
		a.layoutPlayNext(rigidSlotContext(&ops, sidebarWidthDp, windowHeightDp)).Size,
		"play-next section without a run must be zero",
	)

	pending := func(n int) {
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

	pending(2)
	ops = op.Ops{}
	d := a.layoutPlayNext(rigidSlotContext(&ops, sidebarWidthDp, windowHeightDp))
	require.Positive(t, d.Size.X, "play-next section with a run must render a block")
	require.Positive(t, d.Size.Y, "play-next section with a run must render a block")
	short := d.Size.Y

	// More pending than playNextShowLimit: the section stays bounded —
	// taller than the short one (the overflow line) but capped, so a long
	// run can never push the album art out of the sidebar.
	pending(20)
	ops = op.Ops{}
	long := a.layoutPlayNext(rigidSlotContext(&ops, sidebarWidthDp, windowHeightDp))
	assert.Greater(t, long.Size.Y, short, "truncated section must be taller than a short run (overflow line)")
	assert.LessOrEqual(t, long.Size.Y, playNextShowLimit*40+60, "truncated section height must be capped")
}

func TestPlayNextSectionSitsAboveArt(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)
	a.mu.Lock()
	a.st.ps.PlayNext = []player.Track{
		{ID: "x1", Title: "Temp One", Artist: "Guest"},
	}
	a.st.ps.PlayNextPos = 0
	a.mu.Unlock()
	a.snapshotState()

	var ops op.Ops
	d := a.layoutSidebar(headlessContext(&ops, sidebarWidthDp, windowHeightDp))
	require.Positive(t, d.Size.Y, "sidebar did not render")
	// The sidebar must stay within its width and not overflow the window
	// height with the extra section present.
	assert.Equal(t, sidebarWidthDp, d.Size.X, "sidebar width")
	assert.LessOrEqual(t, d.Size.Y, windowHeightDp, "sidebar height must stay within the window")
}

func TestSearchOverlayLayoutRenders(t *testing.T) {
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

	var ops op.Ops
	gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
	d := a.layoutRoot(gtx)
	assert.Equal(t, image.Point{X: windowWidthDp, Y: windowHeightDp}, d.Size, "overlay root must be the full window")

	// The panel's body renders standalone too, status line included.
	ops = op.Ops{}
	gtx = headlessContext(&ops, searchPanelWidthDp, searchPanelHeightDp)
	assert.Equal(t, searchPanelWidthDp, a.layoutSearchBody(gtx).Size.X, "search body width must be the panel width")
}

func TestTransportProgrammeGates(t *testing.T) {
	assert.False(t, hasProgramme(player.State{}), "empty state gated on")
	run := player.State{
		PlayNext: []player.Track{
			{ID: "x1"},
		},
		PlayNextPos: 0,
	}
	assert.True(t, hasProgramme(run), "armed run must arm the transport")
}

func TestTransportGatesAfterQueuedOnlyRunDrains(t *testing.T) {
	x := player.Track{ID: "x1"}
	cases := []struct {
		name              string
		ready             bool
		ps                player.State
		prev, pause, next bool
	}{
		{
			name:  "idle",
			ready: true,
			ps:    player.State{PlayNextPos: -1},
		},
		{
			name:  "drained queued-only run",
			ready: true,
			ps: player.State{
				PlayNextPos: -1,
				PlayNextPlayed: map[int][]player.Track{
					0: {x},
				},
			},
			prev: true,
		},
		{
			name:  "armed queued-only run",
			ready: true,
			ps: player.State{
				PlayNext:    []player.Track{x},
				PlayNextPos: 0,
			},
			pause: true,
			next:  true,
		},
		{
			name:  "stopped mid queued-only run",
			ready: true,
			ps: player.State{
				PlayNext:       []player.Track{x},
				PlayNextPos:    0,
				PlayNextActive: true,
			},
			prev:  true,
			pause: true,
			next:  true,
		},
		{
			name: "player not ready",
			ps: player.State{
				PlayNextPos: -1,
				PlayNextPlayed: map[int][]player.Track{
					0: {x},
				},
			},
		},
		{
			name:  "source queue",
			ready: true,
			ps: player.State{
				Queue:       []player.Track{x},
				PlayNextPos: -1,
			},
			prev:  true,
			pause: true,
			next:  true,
		},
	}
	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				a := newTestApp(t, config.Config{})
				setPS(a, tc.ready, tc.ps)
				a.snapshotState()

				prev, pause, next := transportButtonsEnabled(t, a)
				assert.Equal(t, tc.prev, prev, "previous button")
				assert.Equal(t, tc.pause, pause, "play/pause button")
				assert.Equal(t, tc.next, next, "next button")
				assert.Equal(t, tc.pause, a.spaceMayToggle(), "space shortcut")
				assert.Equal(t, tc.prev, (&mediaAdapter{app: a}).Status().CanPrevious, "MPRIS CanGoPrevious")
			},
		)
	}
}

func TestTransportPlayRestartsStoppedProgramme(t *testing.T) {
	cases := []struct {
		name string
		ps   player.State
	}{
		{
			name: "drained source queue",
			ps:   player.State{Queue: queue(), Index: 2, PlayNextPos: -1},
		},
		{
			name: "armed queued-only run",
			ps: player.State{
				PlayNext: []player.Track{
					{ID: "x1"},
				},
				PlayNextPos: 0,
			},
		},
	}
	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				a := newTestApp(t, config.Config{})
				goOnline(a)
				restarted := recordRestarts(t, a)
				setPS(a, true, tc.ps)
				et := newEventTest(t, a)
				et.frame()
				awaitRestart := func(how string) {
					t.Helper()
					select {
					case <-restarted:
					case <-time.After(3 * time.Second):
						require.FailNow(t, how+" did not restart the stopped programme")
					}
				}

				clickAt(et, locateWidget(t, et, &a.w.pauseBtn))
				awaitRestart("play button")

				et.pressSpace()
				et.frame()
				awaitRestart("space")
			},
		)
	}
}

func TestTransportPlayPauseUsesDefiniteOps(t *testing.T) {
	a := newTestApp(t, config.Config{})
	var cmds []recordedCmd
	command := func(name string, op func(*player.Player, context.Context) error) {
		cmds = append(cmds, recordedCmd{name: name, op: op})
	}

	setPS(a, true, player.State{Queue: queue(), Playing: true})
	a.playPause(command)
	setPS(a, true, player.State{Queue: queue(), Playing: true, Paused: true})
	a.playPause(command)

	require.Len(t, cmds, 2, "commands = %v", cmdNames(cmds))
	assert.Equal(t, reflect.ValueOf(mediaPauseOp).Pointer(), reflect.ValueOf(cmds[0].op).Pointer(), "playing")
	assert.Equal(t, reflect.ValueOf(mediaResumeOp).Pointer(), reflect.ValueOf(cmds[1].op).Pointer(), "paused")
}

func TestTransportPlayPauseIconMatchesAction(t *testing.T) {
	cases := []struct {
		name   string
		ps     player.State
		pauses bool
	}{
		{
			"playing",
			player.State{Queue: queue(), Playing: true},
			true,
		},
		{
			"loading",
			player.State{Queue: queue(), Loading: true},
			true,
		},
		{
			"paused",
			player.State{Queue: queue(), Playing: true, Paused: true},
			false,
		},
		{
			"paused while loading",
			player.State{Queue: queue(), Loading: true, Paused: true},
			false,
		},
		{
			"stopped",
			player.State{Queue: queue()},
			false,
		},
	}
	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				a := newTestApp(t, config.Config{})
				var cmds []recordedCmd
				command := func(name string, op func(*player.Player, context.Context) error) {
					cmds = append(cmds, recordedCmd{name: name, op: op})
				}
				restarted := recordRestarts(t, a)
				setPS(a, true, tc.ps)
				a.playPause(command)
				if !tc.pauses && !tc.ps.Paused {
					select {
					case <-restarted:
					case <-time.After(5 * time.Second):
						require.Fail(t, "stopped programme did not restart")
					}
				}

				paused := len(cmds) == 1 &&
					reflect.ValueOf(cmds[0].op).Pointer() == reflect.ValueOf(mediaPauseOp).Pointer()
				assert.Equal(t, tc.pauses, paused, "commands = %v", cmdNames(cmds))
				assert.Equal(t, tc.pauses, toggleWouldPause(tc.ps), "icon")
			},
		)
	}
}

// locateWidget moves the pointer over the window, bottom row first, until cl
// reports a hover.
func locateWidget(t *testing.T, et *eventTest, cl *widget.Clickable) f32.Point {
	t.Helper()
	for y := windowHeightDp - 2; y > 0; y -= 4 {
		for x := 2; x < windowWidthDp; x += 4 {
			p := f32.Pt(float32(x), float32(y))
			et.r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p})
			et.frame()
			if cl.Hovered() {
				return p
			}
		}
	}
	require.FailNow(t, "widget not found under the pointer")
	return f32.Point{}
}

// transportButtonsEnabled hovers each transport button: a disabled one never
// sees the pointer.
func transportButtonsEnabled(t *testing.T, a *App) (prev, pause, next bool) {
	t.Helper()
	et := newEventTest(t, a)
	pass := func() {
		et.gtx.Reset()
		et.gtx.Metric = unit.Metric{}
		et.gtx.Now = time.Now()
		et.gtx.Constraints = layout.Constraints{Max: image.Pt(windowWidthDp, windowHeightDp)}
		a.layoutTransport(et.gtx)
		et.r.Frame(et.gtx.Ops)
	}
	pass()
	hovered := func(slot int, cl *widget.Clickable) bool {
		const inset, top, gap = 12, 8, 2
		et.r.Queue(
			pointer.Event{
				Kind:   pointer.Move,
				Source: pointer.Mouse,
				Position: f32.Pt(
					float32(inset+slot*(iconButtonSizeDp+gap)+iconButtonSizeDp/2),
					float32(top+iconButtonSizeDp/2),
				),
			},
		)
		pass()
		return cl.Hovered()
	}
	return hovered(0, &a.w.prevBtn), hovered(1, &a.w.pauseBtn), hovered(2, &a.w.nextBtn)
}
