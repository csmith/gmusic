package ui

import (
	"fmt"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"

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

	if d.Size.X != windowWidthDp {
		t.Errorf("transport width = %d, want %d", d.Size.X, windowWidthDp)
	}
	if d.Size.Y <= 0 {
		t.Fatalf("transport height = %d, want positive", d.Size.Y)
	}
	if d.Size.Y > windowHeightDp/2 {
		t.Fatalf(
			"transport height = %d, want a bounded bar (<= %d); expanded fill consumed the window",
			d.Size.Y,
			windowHeightDp/2,
		)
	}
}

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

func TestTableMetadataColumnsRender(t *testing.T) {
	for name, trs := range map[string][]navidrome.Track{
		"with-metadata": {
			{ID: "t1", Title: "Slow Tide", Artist: "A", Album: "Wavetable", Duration: 300,
				TrackNum: 3, PlayCount: 12, Rating: 4, Starred: "2024-05-01T10:00:00Z"},
			{ID: "t2", Title: "Glass Harbour", Artist: "B", Album: "Wavetable", Duration: 310,
				TrackNum: 4},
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
				if want := image.Pt(windowWidthDp, windowHeightDp); d.Size != want {
					t.Errorf("root = %v, want %v", d.Size, want)
				}

				// Each row is laid out in the table's width and stays a row.
				var ops op.Ops
				gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
				gtx.Constraints = layout.Constraints{
					Min: image.Point{},
					Max: image.Pt(windowWidthDp-sidebarWidthDp, layoutListInf),
				}
				for i := range trs {
					rd := a.layoutTrackRow(gtx, i)
					if rd.Size.X != windowWidthDp-sidebarWidthDp {
						t.Errorf("row %d width = %d, want %d", i, rd.Size.X, windowWidthDp-sidebarWidthDp)
					}
					if rd.Size.Y <= 0 || rd.Size.Y > 200 {
						t.Errorf("row %d height = %d, want a bounded positive row", i, rd.Size.Y)
					}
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
	if d := a.layoutTransportMeta(headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp)); d.Size != (image.Point{}) {
		t.Fatalf("meta widget without metadata = %v, want empty", d.Size)
	}
	d := a.layoutTransport(rigidSlotContext(&op.Ops{}, windowWidthDp, windowHeightDp))
	if d.Size.Y <= 0 || d.Size.Y > windowHeightDp/4 {
		t.Fatalf("transport height = %d, want bounded", d.Size.Y)
	}

	// Metadata known: loved + 4 stars render.
	a.mu.Lock()
	a.metaByID = map[string]navidrome.Track{
		"t1": {ID: "t1", Rating: 4, Starred: "2024-05-01T10:00:00Z", CoverArt: "cv-1"},
	}
	a.mu.Unlock()
	a.snapshotState()
	if !a.snap.curMetaOK || a.snap.curMeta.Rating != 4 || !a.snap.curMeta.IsStarred() {
		t.Fatalf("snapshot meta = %+v ok=%v, want loved 4-star track", a.snap.curMeta, a.snap.curMetaOK)
	}
	md := a.layoutTransportMeta(headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp))
	if md.Size.X <= 0 || md.Size.Y <= 0 {
		t.Fatalf("meta widget with metadata = %v, want positive", md.Size)
	}

	// Unloved, unrated metadata still renders (placeholder heart, dim stars).
	a.mu.Lock()
	a.metaByID["t1"] = navidrome.Track{ID: "t1"}
	a.mu.Unlock()
	a.snapshotState()
	if md := a.layoutTransportMeta(headlessContext(&op.Ops{}, windowWidthDp, windowHeightDp)); md.Size.X <= 0 {
		t.Fatal("meta widget with unrated metadata collapsed")
	}

	// The full frame still fills the window with the widget present.
	if d := frameApp(a, windowWidthDp, windowHeightDp); d.Size != (image.Pt(windowWidthDp, windowHeightDp)) {
		t.Errorf("frame with meta = %v", d.Size)
	}
}

func TestFillRowListElementSize(t *testing.T) {
	// material.List gives each element an unbounded main axis; a fill reporting
	// Constraints.Max would make every row enormous.
	a := New(config.Config{}, "unused.json", testLogger())

	var ops op.Ops
	gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
	gtx.Constraints = layout.Constraints{
		Min: image.Point{},
		Max: image.Pt(836, layoutListInf), // tracks area width, list main axis
	}
	d := fillRow(
		gtx,
		a.cols.selectedBg,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Dimensions{Size: image.Pt(500, 40)}
		},
	)

	if d.Size.Y != 40 {
		t.Errorf("fillRow height = %d, want the content height 40", d.Size.Y)
	}
	if d.Size.X != 836 {
		t.Errorf("fillRow width = %d, want the full offered width 836", d.Size.X)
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
				want := image.Pt(windowWidthDp, windowHeightDp)
				if d.Size != want {
					t.Errorf("root = %v, want %v (window filled)", d.Size, want)
				}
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

	if withQueue.Size.Y < empty.Size.Y {
		t.Errorf(
			"transport with queue = %d, want at least the empty height %d",
			withQueue.Size.Y,
			empty.Size.Y,
		)
	}
	for _, d := range []struct {
		name string
		h    int
	}{{"empty", empty.Size.Y}, {"with queue", withQueue.Size.Y}} {
		if d.h <= 0 || d.h > windowHeightDp/4 {
			t.Errorf(
				"%s transport height = %d, want a bounded bar in (0, %d]",
				d.name,
				d.h,
				windowHeightDp/4,
			)
		}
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

	if hd.Size.X != tableW || rd.Size.X != tableW {
		t.Errorf("header/row width = %d/%d, want %d", hd.Size.X, rd.Size.X, tableW)
	}
	if len(hp.dims) == 0 || len(hp.dims) != len(rp.dims) {
		t.Fatalf("probed %d header cells vs %d row cells", len(hp.dims), len(rp.dims))
	}

	// Columns in visual order: title, artist, album, loved, rating, plays,
	// duration.
	hx, rx := 0, 0
	for col := range hp.dims {
		hc, hd2 := hp.at(col)
		rc, rd2 := rp.at(col)
		if hc != rc {
			t.Errorf("column %d constraints differ: header %+v, row %+v", col, hc, rc)
		}
		if hd2.Size.X <= 0 || hd2.Size.Y <= 0 {
			t.Errorf("header column %d = %v, want nonzero geometry", col, hd2.Size)
		}
		if rd2.Size.X <= 0 || rd2.Size.Y <= 0 {
			t.Errorf("row column %d = %v, want nonzero geometry", col, rd2.Size)
		}
		if hd2.Size.X != rd2.Size.X {
			t.Errorf("column %d width: header %d, row %d", col, hd2.Size.X, rd2.Size.X)
		}
		if hx != rx {
			t.Errorf("column %d x-origin: header %d, row %d — layers misaligned", col, hx, rx)
		}
		hx += hd2.Size.X
		rx += rd2.Size.X
	}

	// The album-position column is gone: eight cells, led by the three
	// wide text columns — not a narrow "#" gutter touching the title —
	// and ending with the narrow queue action.
	if len(hp.dims) != 8 {
		t.Fatalf("table has %d columns, want 8", len(hp.dims))
	}
	if _, d := hp.at(0); d.Size.X < tableW/4 {
		t.Errorf("title column width %d, want a wide flexed text column", d.Size.X)
	}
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
	if share <= 0 || share >= tableW {
		t.Fatalf("album column share = %d, want a bounded flexed share of %d", share, tableW)
	}

	for name, cell := range map[string]layout.Widget{
		"album+position": a.albumCell("Wavetable", 3),
		"album-only":     a.albumCell("Wavetable", 0),
		"position-only":  a.albumCell("", 7),
		"empty":          a.albumCell("", 0),
	} {
		var ops op.Ops
		gtx := headlessContext(&ops, windowWidthDp, windowHeightDp)
		gtx.Constraints = ac
		d := cell(gtx)
		if d.Size.X != share {
			t.Errorf("%s: album cell width = %d, want the full column share %d", name, d.Size.X, share)
		}
		if d.Size.Y <= 0 || d.Size.Y > 60 {
			t.Errorf("%s: album cell height = %d, want a bounded positive row cell", name, d.Size.Y)
		}
	}

	// A long album name truncates without pushing the cell wider than the
	// column share.
	var longOps op.Ops
	gtx = headlessContext(&longOps, windowWidthDp, windowHeightDp)
	gtx.Constraints = ac
	long := strings.Repeat("Wavetable ", 40)
	if d := a.albumCell(long, 3)(gtx); d.Size.X != share {
		t.Errorf("long album width = %d, want %d", d.Size.X, share)
	}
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
	if d := lay(); d.Size != want {
		t.Errorf("placeholder art = %v, want the full-width square section %v", d.Size, want)
	}

	// A small decoded cover must not shrink the footprint.
	a.snap.curArt = paint.NewImageOp(image.NewNRGBA(image.Rect(0, 0, 8, 8)))
	if d := lay(); d.Size != want {
		t.Errorf("small cover = %v, want the fixed section %v", d.Size, want)
	}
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
	if s := hit(&a.w.loveBtn, iconHeart, editHeartDp); s != image.Pt(sq, sq) {
		t.Errorf("love control = %v, want %dx%d square", s, sq, sq)
	}
	for k := range a.w.ratingBtns {
		if s := hit(&a.w.ratingBtns[k], iconStar, editStarDp); s != image.Pt(sq, sq) {
			t.Errorf("star control %d = %v, want %dx%d square", k, s, sq, sq)
		}
	}

	// The assembled widget: heart + 5 stars, all full squares, plus gaps.
	md := a.layoutTransportMeta(rigidSlotContext(&op.Ops{}, windowWidthDp, windowHeightDp))
	minX := 6*sq + m.Dp(4) + 4*m.Dp(2) // heart + spacer + 5 stars + 4 star gaps
	if md.Size.X < minX {
		t.Errorf("meta widget width = %d, want at least %d (6 full targets + gaps)", md.Size.X, minX)
	}
	if md.Size.Y != sq {
		t.Errorf("meta widget height = %d, want the %d dp target", md.Size.Y, sq)
	}
}

func TestPaintIconRendersEveryShape(t *testing.T) {
	// A kind missing from paintIcon's switch would render an empty box. Gio
	// exposes no recorded ops to tests, so the pixel check is the Xvfb smoke
	// test.
	for kind := iconPlay; kind <= iconDisc; kind++ {
		var ops op.Ops
		d := paintIcon(headlessContext(&ops, 64, 64), color.NRGBA{A: 0xff}, unit.Dp(20), kind)
		if d.Size != (image.Pt(20, 20)) {
			t.Errorf("icon %d size = %v, want 20x20", kind, d.Size)
		}
	}
}

func TestSidebarHeaderActionsRender(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)

	actions := a.sidebarHeaderActions()
	if len(actions) != 2 {
		t.Fatalf("sidebar header has %d actions, want 2 (refresh + settings)", len(actions))
	}
	var m unit.Metric
	want := image.Pt(m.Dp(iconButtonSizeDp), m.Dp(iconButtonSizeDp))
	for k, action := range actions {
		var ops op.Ops
		gtx := rigidSlotContext(&ops, sidebarWidthDp, windowHeightDp)
		if d := action(gtx); d.Size != want {
			t.Errorf("action %d = %v, want the %v icon-button square", k, d.Size, want)
		}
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
	if d := actions[0](gtx); d.Size.X <= 0 || d.Size.Y <= 0 {
		t.Errorf("loading slot = %v, want a rendered loader", d.Size)
	}
	if d := actions[1](gtx); d.Size != want {
		t.Errorf("settings cog while loading = %v, want %v", d.Size, want)
	}
}

func TestRootFrameNarrowLayouts(t *testing.T) {
	// At 360x640 the flexed text columns collapse to nothing. That is tolerated,
	// but the layout must stay stable and aligned.
	for _, sz := range []image.Point{{X: 700, Y: 500}, {X: 360, Y: 640}} {
		name := fmt.Sprintf("%dx%d", sz.X, sz.Y)
		t.Run(
			name,
			func(t *testing.T) {
				a := newTestApp(t, config.Config{})
				goOnline(a)

				d := frameApp(a, sz.X, sz.Y)
				if d.Size != sz {
					t.Errorf("root = %v, want %v", d.Size, sz)
				}
				td := a.layoutTransport(rigidSlotContext(&op.Ops{}, sz.X, sz.Y))
				if td.Size.Y <= 0 || td.Size.Y > sz.Y/2 {
					t.Errorf("transport height = %d at %s, want a bounded bar", td.Size.Y, name)
				}

				// Header and row still agree at the narrower width.
				tableW := sz.X - sidebarWidthDp
				if tableW <= 0 {
					t.Fatalf("no tracks area at %s", name)
				}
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
				if hd.Size.X != tableW || rd.Size.X != tableW {
					t.Errorf("%s: header/row width = %d/%d, want %d", name, hd.Size.X, rd.Size.X, tableW)
				}
				hx, rx := 0, 0
				for col := range hp.dims {
					_, hd2 := hp.at(col)
					_, rd2 := rp.at(col)
					if hd2.Size.X != rd2.Size.X {
						t.Errorf(
							"%s: column %d width header %d != row %d",
							name,
							col,
							hd2.Size.X,
							rd2.Size.X,
						)
					}
					if hx != rx {
						t.Errorf("%s: column %d origins diverge (header %d, row %d)", name, col, hx, rx)
					}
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
	if d := a.layoutPlayNext(rigidSlotContext(&ops, sidebarWidthDp, windowHeightDp)); d.Size != (image.Point{}) {
		t.Fatalf("play-next section without a run = %v, want zero", d.Size)
	}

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
	if d.Size.X <= 0 || d.Size.Y <= 0 {
		t.Fatalf("play-next section with a run = %v, want a rendered block", d.Size)
	}
	short := d.Size.Y

	// More pending than playNextShowLimit: the section stays bounded —
	// taller than the short one (the overflow line) but capped, so a long
	// run can never push the album art out of the sidebar.
	pending(20)
	ops = op.Ops{}
	long := a.layoutPlayNext(rigidSlotContext(&ops, sidebarWidthDp, windowHeightDp))
	if long.Size.Y <= short {
		t.Errorf("truncated section height %d, want more than the %d of a short run (overflow line)", long.Size.Y, short)
	}
	if limit := playNextShowLimit*40 + 60; long.Size.Y > limit {
		t.Errorf("truncated section height %d, want a cap near %d", long.Size.Y, limit)
	}
}

func TestPlayNextSectionSitsAboveArt(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)
	a.mu.Lock()
	a.st.ps.PlayNext = []player.Track{{ID: "x1", Title: "Temp One", Artist: "Guest"}}
	a.st.ps.PlayNextPos = 0
	a.mu.Unlock()
	a.snapshotState()

	var ops op.Ops
	d := a.layoutSidebar(headlessContext(&ops, sidebarWidthDp, windowHeightDp))
	if d.Size.Y <= 0 {
		t.Fatal("sidebar did not render")
	}
	// The sidebar must stay within its width and not overflow the window
	// height with the extra section present.
	if d.Size.X != sidebarWidthDp {
		t.Errorf("sidebar width = %d, want %d", d.Size.X, sidebarWidthDp)
	}
	if d.Size.Y > windowHeightDp {
		t.Errorf("sidebar height = %d, want within the window", d.Size.Y)
	}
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
	if d.Size != (image.Point{X: windowWidthDp, Y: windowHeightDp}) {
		t.Errorf("overlay root = %v, want the full window", d.Size)
	}

	// The panel's body renders standalone too, status line included.
	ops = op.Ops{}
	gtx = headlessContext(&ops, searchPanelWidthDp, searchPanelHeightDp)
	if d := a.layoutSearchBody(gtx); d.Size.X != searchPanelWidthDp {
		t.Errorf("search body width = %d, want the panel width", d.Size.X)
	}
}

func TestTransportProgrammeGates(t *testing.T) {
	if hasProgramme(player.State{}) {
		t.Error("empty state gated on")
	}
	run := player.State{PlayNext: []player.Track{{ID: "x1"}}, PlayNextPos: 0}
	if !hasProgramme(run) {
		t.Error("armed run must arm the transport")
	}
}
