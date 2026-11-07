package ui

import (
	"image"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// newBrowserHarness is an online app showing a playlist of n tracks, the
// second of which is playing.
func newBrowserHarness(t *testing.T, cfg config.Config, n int) *overlayHarness {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a := newTestAppAt(t, cfg, cfgPath)
	goOnline(a)
	seedTracks(a, n)
	a.update(func(s *state) { s.ps.Queue[0].ID = "t1" })
	h := &overlayHarness{eventTest: newEventTest(t, a), t: t, cfgPath: cfgPath}
	h.frame()
	h.frame()
	return h
}

func (h *overlayHarness) focusedOn(tag event.Tag) bool {
	return h.r.Source().Focused(tag)
}

// rowInView reports whether track row i lies wholly inside the table as last
// laid out.
func rowInView(a *App, i int) bool {
	pos := a.w.trackList.Position
	first, last := pos.First, pos.First+pos.Count-1
	if pos.Offset > 0 {
		first++
	}
	if pos.OffsetLast < 0 {
		last--
	}
	return first <= i && i <= last
}

func TestBrowserTabOrder(t *testing.T) {
	h := newBrowserHarness(t, config.Config{}, 40)
	a := h.a
	want := []event.Tag{
		&a.w.searchBtn, &a.w.refreshBtn, &a.w.settingsBtn,
		&a.w.plRows[0], // the selected playlist
		&a.w.playBtn,
		&a.w.trackRows[1], // the playing row
		&a.w.prevBtn, &a.w.pauseBtn, &a.w.nextBtn, &a.w.volume,
	}
	for round := range 2 {
		for i, tag := range want {
			h.tab(false)
			assert.True(t, h.focusedOn(tag), "Tab %d (round %d) missed its stop", i, round)
		}
	}
	for _, tag := range slices.Backward(want[:len(want)-1]) {
		h.tab(true)
		assert.True(t, h.focusedOn(tag), "Shift+Tab must retrace the same stops")
	}
}

func TestArrowKeysMoveThroughTheTable(t *testing.T) {
	h := newBrowserHarness(t, config.Config{}, 40)
	a := h.a
	for range 6 {
		h.tab(false)
	}
	require.True(t, h.focusedOn(&a.w.trackRows[1]))

	h.key(key.NameDownArrow, 0)
	h.key(key.NameDownArrow, 0)
	assert.True(t, h.focusedOn(&a.w.trackRows[3]))
	h.key(key.NameRightArrow, 0)
	assert.True(t, h.focusedOn(&a.w.rowLoveBtns[3]))
	h.key(key.NameRightArrow, 0)
	assert.True(t, h.focusedOn(&a.w.rowStarsBtns[3][0]))
	h.key(key.NameUpArrow, 0)
	assert.True(t, h.focusedOn(&a.w.rowStarsBtns[2][0]), "Up keeps the column")
	for range tableCols {
		h.key(key.NameRightArrow, 0)
	}
	assert.True(t, h.focusedOn(&a.w.rowQueueBtns[2]), "Right stops at the row's last control")

	h.key(key.NameEnd, 0)
	h.frame()
	assert.True(t, h.focusedOn(&a.w.rowQueueBtns[39]), "End reaches the last row")
	assert.True(t, rowInView(a, 39), "the table scrolls to the focused row")

	h.key(key.NamePageUp, 0)
	h.frame()
	row := a.w.tableAt.row
	assert.Less(t, row, 39)
	assert.True(t, h.focusedOn(&a.w.rowQueueBtns[row]))
	assert.True(t, rowInView(a, row))

	h.key(key.NameHome, 0)
	h.frame()
	assert.True(t, h.focusedOn(&a.w.rowQueueBtns[0]), "Home reaches the first row")
	assert.True(t, rowInView(a, 0))
	h.key(key.NameUpArrow, 0)
	assert.True(t, h.focusedOn(&a.w.rowQueueBtns[0]), "Up stops at the first row")

	h.key(key.NameLeftArrow, 0)
	assert.True(t, h.focusedOn(&a.w.rowStarsBtns[0][4]))
}

func TestShiftTabReturnsToTheLastTableRow(t *testing.T) {
	h := newBrowserHarness(t, config.Config{}, 40)
	a := h.a
	for range 6 {
		h.tab(false)
	}
	h.key(key.NameEnd, 0)
	h.tab(false)
	require.True(t, h.focusedOn(&a.w.prevBtn))

	h.tab(true)
	h.frame()
	assert.True(t, h.focusedOn(&a.w.trackRows[39]), "Shift+Tab lands on the row last focused")
	assert.True(t, rowInView(a, 39))
}

func TestTabCarriesOnAfterTheFocusedTableRowScrollsAway(t *testing.T) {
	h := newBrowserHarness(t, config.Config{}, 40)
	a := h.a
	for range 6 {
		h.tab(false)
	}
	require.True(t, h.focusedOn(&a.w.trackRows[1]))
	a.w.trackList.Position.First = 30
	h.frame()
	h.frame()
	require.False(t, h.focusedOn(&a.w.trackRows[1]), "Gio drops focus from a row it no longer lays out")

	h.tab(false)
	assert.True(t, h.focusedOn(&a.w.prevBtn))
}

func TestArrowKeysMoveThroughTheSidebar(t *testing.T) {
	h := newBrowserHarness(t, config.Config{}, 3)
	a := h.a
	for range 4 {
		h.tab(false)
	}
	require.True(t, h.focusedOn(&a.w.plRows[0]))

	h.key(key.NameDownArrow, 0)
	assert.True(t, h.focusedOn(&a.w.plRows[1]))
	h.key(key.NameDownArrow, 0)
	assert.True(t, h.focusedOn(&a.w.plRows[1]), "Down stops at the last playlist")
	h.key(key.NameHome, 0)
	assert.True(t, h.focusedOn(&a.w.mixRow))

	h.key(key.NameReturn, 0)
	h.frame()
	assert.True(t, h.a.snap.mixSelected, "Enter selects the focused row")
}

func TestArrowKeysAdjustTheFocusedVolume(t *testing.T) {
	h := newBrowserHarness(t, config.Config{Volume: 70}, 3)
	h.a.w.volume.Value = 0.7
	h.tab(true)
	require.True(t, h.focusedOn(&h.a.w.volume))

	h.key(key.NameRightArrow, 0)
	h.key(key.NameUpArrow, 0)
	h.a.mu.Lock()
	assert.InDelta(t, 80, h.a.st.creds.Volume, 1e-9)
	h.a.mu.Unlock()
	h.key(key.NameDownArrow, 0)
	h.a.mu.Lock()
	assert.InDelta(t, 75, h.a.st.creds.Volume, 1e-9)
	h.a.mu.Unlock()
	assert.True(t, h.focusedOn(&h.a.w.volume), "the arrows stay with the slider")
}

func TestSpaceInTheBrowserTogglesPlaybackOverAFocusedButton(t *testing.T) {
	h := newBrowserHarness(t, config.Config{}, 3)
	cl, err := navidrome.New("https://music.example.com", "alice", "")
	require.NoError(t, err)
	var toggles, plays atomic.Int32
	h.a.update(func(s *state) { s.client = cl })
	h.a.transportPlayPause = func() { toggles.Add(1) }
	h.a.playQueue = func(*player.Player, []player.Track, int) error {
		plays.Add(1)
		return nil
	}
	for range 5 {
		h.tab(false)
	}
	require.True(t, h.focusedOn(&h.a.w.playBtn))

	h.pressSpace()
	h.frame()
	h.key(key.NameReturn, 0)
	waitFor(t, "Enter to press Play", func() bool { return plays.Load() > 0 })
	time.Sleep(20 * time.Millisecond)
	assert.EqualValues(t, 1, toggles.Load(), "Space toggles playback")
	assert.EqualValues(t, 1, plays.Load(), "only Enter pressed Play")
}

func TestSpaceActivatesTheFocusedOverlayButton(t *testing.T) {
	h := newOverlayHarness(t)
	h.key("K", key.ModCtrl)
	h.a.update(func(s *state) { s.searchResults = []navidrome.Track{{ID: "r1"}} })
	h.frame()
	h.frame()
	h.tab(false)
	require.True(t, h.focusedOn(&h.a.w.searchPlayBtns[0]))

	h.pressSpace()
	h.frame()
	assert.False(t, h.a.searchOpen, "Space pressed the focused Play button")
}

func TestTheFormFocusesItsFirstEmptyField(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a := newTestAppAt(t, config.Config{}, cfgPath)
	h := &overlayHarness{eventTest: newEventTest(t, a), t: t, cfgPath: cfgPath}
	h.frame()
	h.frame()
	assert.True(t, h.focusedOn(&a.w.urlEd), "first run starts on the server URL")

	h = newBrowserHarness(t, config.Config{ServerURL: "https://music.example.com", Username: "alice"}, 3)
	h.a.w.urlEd.SetText("https://music.example.com")
	h.a.w.userEd.SetText("alice")
	h.a.w.passEd.SetText("")
	h.a.update(func(*state) { h.a.settingsOpen = true })
	h.frame()
	h.frame()
	assert.True(t, h.focusedOn(&h.a.w.passEd))
}

func TestClosingAnOverlayRestoresBrowserFocus(t *testing.T) {
	h := newBrowserHarness(t, config.Config{}, 40)
	a := h.a
	for range 6 {
		h.tab(false)
	}
	h.key(key.NameDownArrow, 0)
	require.True(t, h.focusedOn(&a.w.trackRows[2]))

	h.key("K", key.ModCtrl)
	h.frame()
	require.True(t, h.focusedOn(&a.w.searchEd))
	h.key(key.NameEscape, 0)
	h.frame()
	assert.True(t, h.focusedOn(&a.w.trackRows[2]))
	h.key(key.NameDownArrow, 0)
	assert.True(t, h.focusedOn(&a.w.trackRows[3]), "the table keeps its keys after the overlay")
}

func TestClosingSettingsRestoresBrowserFocus(t *testing.T) {
	h := newBrowserHarness(t, config.Config{}, 3)
	a := h.a
	for range 3 {
		h.tab(false)
	}
	require.True(t, h.focusedOn(&a.w.settingsBtn))

	h.key(key.NameReturn, 0)
	h.frame()
	require.True(t, a.showForm())
	assert.True(t, h.focusedOn(&a.w.urlEd))
	h.key(key.NameEscape, 0)
	h.frame()
	require.False(t, a.showForm())
	assert.True(t, h.focusedOn(&a.w.settingsBtn))
}

func TestKeysInOneFrameEachMoveTheTableFocus(t *testing.T) {
	h := newBrowserHarness(t, config.Config{}, 40)
	for range 6 {
		h.tab(false)
	}
	h.r.Queue(
		key.Event{Name: key.NameDownArrow, State: key.Press},
		key.Event{Name: key.NameDownArrow, State: key.Release},
		key.Event{Name: key.NameDownArrow, State: key.Press},
		key.Event{Name: key.NameDownArrow, State: key.Release},
	)
	h.frame()
	h.frame()
	assert.True(t, h.focusedOn(&h.a.w.trackRows[3]))
}

func TestTabAndArrowsInTheMixView(t *testing.T) {
	h := newOverlayHarness(t)
	a := h.a
	h.size = image.Pt(windowWidthDp, 300) // too short for every mix row
	h.frame()
	cur := a.snap.mixCurrent
	require.GreaterOrEqual(t, cur, 0)
	want := []event.Tag{
		&a.w.searchBtn, &a.w.refreshBtn, &a.w.settingsBtn, &a.w.mixRow, &a.w.mixConfigBtn,
		&a.w.trackRows[cur], &a.w.prevBtn, &a.w.pauseBtn, &a.w.nextBtn, &a.w.volume,
	}
	for i, tag := range want {
		h.tab(false)
		require.True(t, h.focusedOn(tag), "Tab %d missed its stop", i)
	}

	h.tab(true)
	h.tab(true)
	h.tab(true)
	h.tab(true)
	last := len(a.snap.tracks) - 1
	h.key(key.NameEnd, 0)
	h.frame()
	assert.True(t, h.focusedOn(&a.w.trackRows[last]), "End reaches the mix's last row")
	pos := a.w.mixList.Position
	assert.Equal(t, last, pos.First+pos.Count-1, "the mix list scrolls to the focused row")
	h.key(key.NameHome, 0)
	h.frame()
	assert.True(t, h.focusedOn(&a.w.trackRows[0]))
	assert.Zero(t, a.w.mixList.Position.First)
}

func TestTableFocusFollowsItsTrackAsTheMixChanges(t *testing.T) {
	h := newOverlayHarness(t)
	a := h.a
	for range 6 {
		h.tab(false)
	}
	row := a.snap.mixCurrent
	require.True(t, h.focusedOn(&a.w.trackRows[row]))
	id := a.snap.tracks[row].ID

	advance := func(f func(s *state)) {
		a.update(f)
		h.frame()
		h.frame()
		i := slices.IndexFunc(a.snap.tracks, func(tr navidrome.Track) bool { return tr.ID == id })
		require.GreaterOrEqual(t, i, 0)
		assert.True(t, h.focusedOn(&a.w.trackRows[i]), "focus stays on the track")
		h.key(key.NameDownArrow, 0)
		assert.True(t, h.focusedOn(&a.w.trackRows[i+1]), "the arrows keep working")
		h.key(key.NameUpArrow, 0)
	}
	// A longer queue rebuilds the rows; moving the cursor on shifts them.
	advance(func(s *state) { s.ps.Queue = append(s.ps.Queue, player.Track{ID: "f", Title: "F"}) })
	advance(func(s *state) { s.ps.Index = 4 })
}
