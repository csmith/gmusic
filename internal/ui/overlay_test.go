package ui

import (
	"fmt"
	"image"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/op"
	"gioui.org/widget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
)

// overlayHarness drives an online app with the mix selected and playing through
// a real input router.
type overlayHarness struct {
	*eventTest
	t        *testing.T
	cfgStore *config.Store
	tick     time.Duration
}

func newOverlayHarness(t *testing.T) *overlayHarness {
	t.Helper()
	cfgStore := testStore(t)
	a := newTestAppAt(t, config.Config{}, cfgStore)
	goOnline(a)
	liveMixApp(a, abcdeQueue(1))
	h := &overlayHarness{eventTest: newEventTest(t, a), t: t, cfgStore: cfgStore}
	h.frame()
	return h
}

func (h *overlayHarness) pointer(kind pointer.Kind, p f32.Point, buttons pointer.Buttons) {
	h.tick += 50 * time.Millisecond
	h.r.Queue(pointer.Event{Kind: kind, Source: pointer.Mouse, Buttons: buttons, Position: p, Time: h.tick})
	h.frame()
}

func (h *overlayHarness) press(p f32.Point) {
	h.pointer(pointer.Move, p, 0)
	h.pointer(pointer.Press, p, pointer.ButtonPrimary)
}

func (h *overlayHarness) release(p f32.Point) {
	h.pointer(pointer.Release, p, 0)
}

func (h *overlayHarness) click(p f32.Point) {
	h.press(p)
	h.release(p)
	// Double-click detection: keep successive clicks apart.
	h.tick += time.Second
}

func (h *overlayHarness) key(name key.Name, mod key.Modifiers) {
	h.r.Queue(
		key.Event{Name: name, Modifiers: mod, State: key.Press},
		key.Event{Name: name, Modifiers: mod, State: key.Release},
	)
	h.frame()
}

// locate moves the pointer over the window until cl reports a hover.
func (h *overlayHarness) locate(cl *widget.Clickable) f32.Point {
	h.t.Helper()
	for y := 2; y < windowHeightDp; y += 6 {
		for x := 2; x < windowWidthDp; x += 6 {
			p := f32.Pt(float32(x), float32(y))
			h.pointer(pointer.Move, p, 0)
			if cl.Hovered() {
				return p
			}
		}
	}
	require.FailNow(h.t, "widget not found under the pointer")
	return f32.Point{}
}

func (h *overlayHarness) openMixConfig() {
	h.t.Helper()
	h.click(h.locate(&h.a.w.mixConfigBtn))
	require.True(h.t, h.a.mixConfigOpen, "the header button did not open the mix config")
	h.frame()
}

func panelOrigin(w, h int) f32.Point {
	return f32.Pt(float32(windowWidthDp-w)/2, float32(windowHeightDp-h)/2)
}

// locateFirstSlider presses down the panel until the first weight slider moves,
// and returns the point it was pressed at, still held down.
func (h *overlayHarness) locateFirstSlider() f32.Point {
	h.t.Helper()
	origin := panelOrigin(mixConfigPanelWidthDp, mixConfigPanelHeightDp)
	start := h.a.w.mixSliders[0].Value
	for dy := float32(0); dy < mixConfigPanelHeightDp; dy += 2 {
		p := origin.Add(f32.Pt(180, dy))
		h.press(p)
		if h.a.w.mixSliders[0].Value != start {
			return p
		}
		h.release(p)
	}
	require.FailNow(h.t, "first weight slider not found")
	return f32.Point{}
}

func (h *overlayHarness) starredWeight() float64 {
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	return h.a.st.mixWeights.Starred
}

var overlayKinds = []struct {
	name         string
	open         func(*overlayHarness)
	isOpen       func(*App) bool
	panelW, panH int
}{
	{
		name:   "mix config",
		open:   (*overlayHarness).openMixConfig,
		isOpen: func(a *App) bool { return a.mixConfigOpen },
		panelW: mixConfigPanelWidthDp,
		panH:   mixConfigPanelHeightDp,
	},
	{
		name: "search",
		open: func(h *overlayHarness) {
			h.key("K", key.ModCtrl)
			h.frame()
		},
		isOpen: func(a *App) bool { return a.searchOpen },
		panelW: searchPanelWidthDp,
		panH:   searchPanelHeightDp,
	},
}

func TestOverlayClosing(t *testing.T) {
	for _, kind := range overlayKinds {
		t.Run(
			kind.name,
			func(t *testing.T) {
				h := newOverlayHarness(t)
				kind.open(h)
				require.True(t, kind.isOpen(h.a))

				h.key(key.NameEscape, 0)
				assert.False(t, kind.isOpen(h.a), "Escape must close it")
				h.frame()

				kind.open(h)
				h.click(panelOrigin(kind.panelW, kind.panH).Add(f32.Pt(float32(kind.panelW)-30, 20)))
				assert.True(t, kind.isOpen(h.a), "a click inside the panel must not close it")

				h.click(f32.Pt(5, 5))
				assert.False(t, kind.isOpen(h.a), "a click on the backdrop must close it")
			},
		)
	}
}

func TestOverlayBlocksPointerFromBrowser(t *testing.T) {
	for _, kind := range overlayKinds {
		t.Run(
			kind.name,
			func(t *testing.T) {
				h := newOverlayHarness(t)
				a := h.a
				settings := h.locate(&a.w.settingsBtn)
				play := h.locate(&a.w.playBtn)
				row := h.locate(&a.w.trackRows[0])
				h.pointer(pointer.Move, f32.Pt(5, 5), 0)
				kind.open(h)

				var hovered []string
				check := func(name string, cl *widget.Clickable) {
					if cl.Hovered() {
						hovered = append(hovered, name)
					}
				}
				for y := 2; y < windowHeightDp; y += 20 {
					for x := 2; x < windowWidthDp; x += 20 {
						h.pointer(pointer.Move, f32.Pt(float32(x), float32(y)), 0)
						check("settings", &a.w.settingsBtn)
						check("search", &a.w.searchBtn)
						check("mix row", &a.w.mixRow)
						check("play", &a.w.playBtn)
						check("config", &a.w.mixConfigBtn)
						check("track row", &a.w.trackRows[0])
					}
				}
				assert.Empty(t, hovered, "browser widgets reacted beneath the overlay")

				a.mu.Lock()
				playSeq := a.playSeq
				a.mu.Unlock()
				for _, p := range []f32.Point{settings, play, row} {
					// A click outside the panel closes the overlay; it must still
					// act on nothing beneath.
					if !kind.isOpen(a) {
						kind.open(h)
					}
					h.click(p)
				}
				a.mu.Lock()
				settingsOpen, playSeqAfter := a.settingsOpen, a.playSeq
				a.mu.Unlock()
				assert.False(t, settingsOpen, "a click reached the settings button")
				assert.Equal(t, playSeq, playSeqAfter, "a click started playback")
			},
		)
	}
}

func TestOverlayShortcuts(t *testing.T) {
	for _, kind := range overlayKinds {
		t.Run(
			kind.name,
			func(t *testing.T) {
				h := newOverlayHarness(t)
				var toggles atomic.Int32
				h.a.transportPlayPause = func() { toggles.Add(1) }
				kind.open(h)

				h.pressSpace()
				h.frame()
				assert.Zero(t, toggles.Load(), "Space toggled playback beneath the overlay")

				h.key(key.NameEscape, 0)
				h.frame()
				h.pressSpace()
				h.frame()
				assert.EqualValues(t, 1, toggles.Load(), "Space must work again once closed")
			},
		)
	}
}

func TestOnlyOneOverlayAtATime(t *testing.T) {
	h := newOverlayHarness(t)
	h.openMixConfig()
	for _, chord := range []struct {
		name key.Name
		mod  key.Modifiers
	}{
		{"K", key.ModCtrl},
		{"F", key.ModCtrl},
		{"/", 0},
	} {
		h.key(chord.name, chord.mod)
		assert.False(t, h.a.searchOpen, "%s opened search over the mix config", chord.name)
		assert.True(t, h.a.mixConfigOpen)
	}
	h.key(key.NameEscape, 0)

	h.key("K", key.ModCtrl)
	require.True(t, h.a.searchOpen)
	h.a.openMixConfig(h.gtx)
	assert.False(t, h.a.mixConfigOpen, "the mix config opened over search")
}

func TestOverlaysCloseWhenTheFormShows(t *testing.T) {
	cases := []struct {
		name  string
		leave func(*App)
		back  func(*App)
	}{
		{
			name: "settings form",
			leave: func(a *App) {
				a.mu.Lock()
				a.settingsOpen = true
				a.mu.Unlock()
			},
			back: func(a *App) {
				a.mu.Lock()
				a.settingsOpen = false
				a.mu.Unlock()
			},
		},
		{
			name:  "connection lost",
			leave: func(a *App) { a.update(func(s *state) { s.conn = connForm }) },
			back:  func(a *App) { a.update(func(s *state) { s.conn = connOnline }) },
		},
	}
	for _, kind := range overlayKinds {
		for _, tc := range cases {
			t.Run(
				kind.name+"/"+tc.name,
				func(t *testing.T) {
					h := newOverlayHarness(t)
					kind.open(h)
					require.True(t, kind.isOpen(h.a))
					tc.leave(h.a)
					h.frame()
					assert.False(t, kind.isOpen(h.a))
					tc.back(h.a)
					h.frame()
					assert.False(t, kind.isOpen(h.a), "the overlay came back")
				},
			)
		}
	}
}

func TestEscapeClosesSettingsOpenedOverAnOverlay(t *testing.T) {
	for _, kind := range overlayKinds {
		t.Run(
			kind.name,
			func(t *testing.T) {
				h := newOverlayHarness(t)
				kind.open(h)
				h.a.mu.Lock()
				h.a.settingsOpen = true
				h.a.mu.Unlock()
				h.frame()

				h.key(key.NameEscape, 0)
				assert.False(t, h.a.showForm(), "Escape must close the settings form")
				assert.False(t, kind.isOpen(h.a))
			},
		)
	}
}

func TestMixConfigClosesWhenTheMixIsDeselected(t *testing.T) {
	h := newOverlayHarness(t)
	h.openMixConfig()
	h.a.update(func(s *state) { s.mixSelected = false })
	h.frame()
	assert.False(t, h.a.mixConfigOpen)
	h.a.update(func(s *state) { s.mixSelected = true })
	h.frame()
	assert.False(t, h.a.mixConfigOpen, "the overlay came back")
}

func TestMixSlidersOnlyInTheOverlay(t *testing.T) {
	h := newOverlayHarness(t)
	h.a.update(func(s *state) { s.playMix = false })
	h.frame()
	before := h.a.w.mixSliders[0].Value
	for dy := 0; dy < windowHeightDp; dy += 12 {
		p := f32.Pt(sidebarWidthDp+200, float32(dy))
		h.press(p)
		h.release(p)
	}
	assert.InDelta(t, before, h.a.w.mixSliders[0].Value, 0, "the mix view must not lay the sliders out")
}

func TestMixWeightEditSurvivesClosingMidDebounce(t *testing.T) {
	h := newOverlayHarness(t)
	h.openMixConfig()

	p := h.locateFirstSlider()
	h.pointer(pointer.Move, p.Add(f32.Pt(30, 0)), pointer.ButtonPrimary)
	h.release(p.Add(f32.Pt(30, 0)))
	dragged := h.a.w.mixSliders[0].Value
	want := sliderToWeight(dragged)
	assert.InDelta(t, want, h.starredWeight(), 1e-9, "the drag must apply")

	h.key(key.NameEscape, 0)
	require.False(t, h.a.mixConfigOpen)

	// The save happens while closed, once the debounce runs out.
	waitFor(
		t,
		"the weight to settle and persist",
		func() bool {
			cfg, err := h.cfgStore.Load()
			return err == nil && cfg.Mix != nil && cfg.Mix.Starred == want
		},
	)
	h.a.mu.Lock()
	regen := h.a.mixRegen
	h.a.mu.Unlock()
	assert.True(t, regen, "settling must ask for the mix's tail to be regenerated")

	h.frame()
	h.openMixConfig()
	assert.InDelta(t, dragged, h.a.w.mixSliders[0].Value, 0, "the slider must keep its position on reopening")
}

func TestMixSliderDragEndingOnBackdropKeepsOverlayOpen(t *testing.T) {
	h := newOverlayHarness(t)
	h.openMixConfig()

	h.locateFirstSlider()
	backdrop := f32.Pt(5, 5)
	h.pointer(pointer.Move, backdrop, pointer.ButtonPrimary)
	h.release(backdrop)

	assert.True(t, h.a.mixConfigOpen, "finishing a drag over the backdrop is not a click on it")
	assert.Zero(t, h.a.w.mixSliders[0].Value, "the drag clamps at the slider's start")
	assert.Zero(t, h.starredWeight())
}

func TestMixSliderWorksAfterClosingMidDrag(t *testing.T) {
	h := newOverlayHarness(t)
	h.openMixConfig()

	p := h.locateFirstSlider()
	h.key(key.NameEscape, 0)
	require.False(t, h.a.mixConfigOpen)
	h.frame()
	h.release(p)
	h.frame()
	assert.False(t, h.a.w.mixSliders[0].Dragging())
	held := h.a.w.mixSliders[0].Value

	h.openMixConfig()
	target := p.Add(f32.Pt(-40, 0))
	h.press(target)
	h.release(target)
	assert.Less(t, h.a.w.mixSliders[0].Value, held, "the slider must respond after being reopened")
	assert.InDelta(t, sliderToWeight(h.a.w.mixSliders[0].Value), h.starredWeight(), 1e-9)
}

func TestMixConfigPanelFits(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)
	a.selectMix()
	a.snapshotState()

	lay := func(w, h int) image.Point {
		var ops op.Ops
		gtx := headlessContext(&ops, w, h)
		gtx.Constraints.Min = image.Point{}
		return a.layoutMixConfigPanel(gtx).Size
	}

	assert.Equal(t, image.Pt(mixConfigPanelWidthDp, mixConfigPanelHeightDp), lay(windowWidthDp, windowHeightDp))
	assert.GreaterOrEqual(
		t,
		a.w.mixConfigList.Position.OffsetLast,
		0,
		"every slider must show without scrolling in the default window",
	)

	assert.Equal(t, image.Pt(300, 250), lay(300, 250), "the panel must clamp to a small window")
	assert.Negative(t, a.w.mixConfigList.Position.OffsetLast, "what doesn't fit must scroll")
}

func TestMixSlidersStackWhenNarrow(t *testing.T) {
	a := newTestApp(t, config.Config{})
	goOnline(a)
	a.snapshotState()

	height := func(w int) int {
		var ops op.Ops
		return a.layoutMixSliders(rigidSlotContext(&ops, w, layoutListInf)).Size.Y
	}
	wide := height(2*mixColumnMinWidthDp + mixColumnGapDp)
	narrow := height(2*mixColumnMinWidthDp + mixColumnGapDp - 1)
	assert.Greater(t, narrow, wide, "one column holds every slider")
}

func TestOverlaysSurviveTinyWindows(t *testing.T) {
	for _, kind := range overlayKinds {
		t.Run(
			kind.name,
			func(t *testing.T) {
				h := newOverlayHarness(t)
				kind.open(h)
				for _, sz := range []image.Point{
					{X: 700, Y: 300},
					{X: 300, Y: 160},
					{X: 40, Y: 40},
				} {
					assert.Equal(t, sz, frameApp(h.a, sz.X, sz.Y).Size)
				}
			},
		)
	}
}

// tab presses Tab the way the window does: a system event that, unless the app
// claims it, moves focus with Gio's own traversal.
func (h *overlayHarness) tab(back bool) {
	var mod key.Modifiers
	dir := key.FocusForward
	if back {
		mod, dir = key.ModShift, key.FocusBackward
	}
	h.r.WakeupTime() // a redraw the window would already have made
	h.r.Queue(input.SystemEvent{
		Event: key.Event{Name: key.NameTab, Modifiers: mod, State: key.Press},
	})
	if _, handled := h.r.WakeupTime(); !handled {
		h.r.MoveFocus(dir)
	}
	h.frame()
}

func (h *overlayHarness) focused(tags []event.Tag) (event.Tag, bool) {
	for _, tag := range tags {
		if h.r.Source().Focused(tag) {
			return tag, true
		}
	}
	return nil, false
}

func TestTabStaysInTheSearchPanel(t *testing.T) {
	for _, back := range []bool{false, true} {
		h := newOverlayHarness(t)
		h.key("K", key.ModCtrl)
		h.a.update(func(s *state) {
			s.searchResults = []navidrome.Track{
				{ID: "r1"},
				{ID: "r2"},
			}
		})
		h.frame()
		h.frame()
		stops := []event.Tag{
			&h.a.w.searchEd,
			&h.a.w.searchPlayBtns[0], &h.a.w.searchQueueBtns[0],
			&h.a.w.searchPlayBtns[1], &h.a.w.searchQueueBtns[1],
		}
		_, ok := h.focused(stops[:1])
		require.True(t, ok, "opening search focuses its field")

		visited := map[event.Tag]bool{}
		for range 2 * len(stops) {
			h.tab(back)
			tag, ok := h.focused(stops)
			require.True(t, ok, "Tab left the search panel (back=%v)", back)
			visited[tag] = true
		}
		assert.Len(t, visited, len(stops), "Tab must reach every stop in the panel (back=%v)", back)
	}
}

func TestTabStaysInTheMixConfig(t *testing.T) {
	for _, back := range []bool{false, true} {
		h := newOverlayHarness(t)
		h.openMixConfig()
		stops := h.a.mixSliderTags()
		visited := map[event.Tag]bool{}
		for range 2 * len(stops) {
			h.tab(back)
			tag, ok := h.focused(stops)
			require.True(t, ok, "Tab left the mix config (back=%v)", back)
			visited[tag] = true
		}
		assert.Len(t, visited, len(stops), "Tab must reach every slider (back=%v)", back)
	}
}

func TestArrowKeysAdjustTheFocusedSlider(t *testing.T) {
	h := newOverlayHarness(t)
	h.a.update(func(s *state) { s.mixWeights.Starred, s.mixWeights.Rated[4] = 1, 1 })
	h.a.w.mixSliders[0].Value = weightToSlider(1)
	h.a.w.mixSliders[1].Value = weightToSlider(1)
	h.openMixConfig()
	h.tab(false)
	require.True(t, h.r.Source().Focused(&h.a.w.mixSliders[0]))

	h.key(key.NameRightArrow, 0)
	h.key(key.NameUpArrow, 0)
	up := h.starredWeight()
	assert.Greater(t, up, 1.0, "Right and Up raise the weight")
	assert.InDelta(t, sliderToWeight(h.a.w.mixSliders[0].Value), up, 1e-9)

	for range 3 {
		h.key(key.NameLeftArrow, 0)
	}
	h.key(key.NameDownArrow, 0)
	down := h.starredWeight()
	assert.Less(t, down, 1.0, "Left and Down lower the weight")
	h.a.mu.Lock()
	assert.InDelta(t, 1, h.a.st.mixWeights.Rated[4], 0, "only the focused slider moves")
	h.a.mu.Unlock()

	waitFor(
		t,
		"the weight to settle and persist",
		func() bool {
			cfg, err := h.cfgStore.Load()
			return err == nil && cfg.Mix != nil && cfg.Mix.Starred == down
		},
	)
}

func TestPressingASliderFocusesIt(t *testing.T) {
	h := newOverlayHarness(t)
	h.openMixConfig()
	h.release(h.locateFirstSlider())
	require.True(t, h.r.Source().Focused(&h.a.w.mixSliders[0]))

	before := h.a.w.mixSliders[0].Value
	h.key(key.NameRightArrow, 0)
	assert.Greater(t, h.a.w.mixSliders[0].Value, before, "the keys act on the slider last pressed")
}

func TestOverlayDropsFocusFromTheBrowser(t *testing.T) {
	for _, kind := range overlayKinds {
		t.Run(
			kind.name,
			func(t *testing.T) {
				h := newOverlayHarness(t)
				h.r.Source().Execute(key.FocusCmd{Tag: &h.a.w.settingsBtn})
				h.frame()
				require.True(t, h.r.Source().Focused(&h.a.w.settingsBtn))

				kind.open(h)
				h.key(key.NameReturn, 0)
				h.pressSpace()
				h.frame()
				assert.False(t, h.r.Source().Focused(&h.a.w.settingsBtn))
				assert.False(t, h.a.showForm(), "a key press reached the settings button")
			},
		)
	}
}

func TestTabReachesTheBrowserOnceAnOverlayCloses(t *testing.T) {
	for _, kind := range overlayKinds {
		t.Run(
			kind.name,
			func(t *testing.T) {
				h := newOverlayHarness(t)
				kind.open(h)
				h.key(key.NameEscape, 0)
				h.frame()
				h.r.Source().Execute(key.FocusCmd{})
				h.frame()
				h.tab(false)
				assert.False(t, h.r.Source().Focused(nil), "Tab must move focus again")
			},
		)
	}
}

// searchRowShown reports whether result row i is fully inside the list's
// viewport as last laid out.
func searchRowShown(a *App, i int) bool {
	pos := a.w.searchList.Position
	first, last := pos.First, pos.First+pos.Count-1
	if pos.Offset > 0 {
		first++
	}
	if pos.OffsetLast < 0 {
		last--
	}
	return i >= first && i <= last
}

func TestTabScrollsSearchResultsIntoView(t *testing.T) {
	for _, back := range []bool{false, true} {
		h := newOverlayHarness(t)
		h.key("K", key.ModCtrl)
		results := make([]navidrome.Track, 40)
		for i := range results {
			results[i] = navidrome.Track{ID: fmt.Sprintf("r%d", i)}
		}
		h.a.update(func(s *state) { s.searchResults = results })
		h.frame()
		h.frame()
		require.False(t, searchRowShown(h.a, len(results)-1), "the results must overflow the panel")

		stops := h.a.overlayTabStops()
		require.Len(t, stops, 1+2*len(results))
		for n := range stops {
			h.tab(back)
			want := (n + 1) % len(stops)
			if back {
				want = len(stops) - 1 - n
			}
			tag, ok := h.focused(stops)
			require.True(t, ok, "Tab lost focus (back=%v, step %d)", back, n)
			require.Equal(t, stops[want], tag, "Tab skipped a stop (back=%v)", back)
			if want > 0 {
				row := (want - 1) / 2
				assert.True(t, searchRowShown(h.a, row), "row %d is not on screen (back=%v)", row, back)
			}
		}
	}
}

func TestTabScrollsTheMixConfigToTheFocusedSlider(t *testing.T) {
	for _, back := range []bool{false, true} {
		h := newOverlayHarness(t)
		h.openMixConfig()
		h.size = image.Pt(700, 260)
		h.frame()
		h.frame()
		require.Negative(t, h.a.w.mixConfigList.Position.OffsetLast, "the sliders must overflow the panel")

		stops := h.a.mixSliderTags()
		for n := range 2 * len(stops) {
			h.tab(back)
			tag, ok := h.focused(stops)
			require.True(t, ok, "Tab lost focus (back=%v, step %d)", back, n)
			i := slices.Index(stops, tag)
			span, off := h.a.w.mixSliderSpans[i], h.a.w.mixConfigList.Position.Offset
			assert.True(
				t,
				span.X >= off && span.Y <= off+h.a.w.mixConfigView,
				"slider %d is not on screen (back=%v)",
				i,
				back,
			)
		}
	}
}

func TestTabCarriesOnAfterScrollingTheFocusedRowAway(t *testing.T) {
	h := newOverlayHarness(t)
	h.key("K", key.ModCtrl)
	results := make([]navidrome.Track, 40)
	for i := range results {
		results[i] = navidrome.Track{ID: fmt.Sprintf("r%d", i)}
	}
	h.a.update(func(s *state) { s.searchResults = results })
	h.frame()
	h.frame()
	stops := h.a.overlayTabStops()
	require.True(t, h.r.Source().Focused(stops[0]), "opening the search focuses its field")
	h.tab(false)
	require.True(t, h.r.Source().Focused(stops[1]), "the first row's Play is focused")

	over := panelOrigin(searchPanelWidthDp, searchPanelHeightDp).Add(f32.Pt(100, 300))
	for range 10 {
		h.tick += 50 * time.Millisecond
		h.r.Queue(
			pointer.Event{
				Kind:     pointer.Scroll,
				Source:   pointer.Mouse,
				Position: over,
				Scroll:   f32.Pt(0, 200),
				Time:     h.tick,
			},
		)
		h.frame()
	}
	require.False(t, searchRowShown(h.a, 0), "the wheel must scroll the first row away")
	_, ok := h.focused(stops)
	require.False(t, ok, "Gio drops focus from the scrolled-away row")

	h.tab(false)
	assert.True(t, h.r.Source().Focused(stops[2]), "Tab moves on to the first row's Queue")
	assert.True(t, searchRowShown(h.a, 0))
}
