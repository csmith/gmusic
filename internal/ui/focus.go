package ui

import (
	"slices"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/widget"
)

// tableCols is the number of focusable cells per track row: the row itself,
// the loved heart, five rating stars and the queue action.
const tableCols = 8

// listFocus is where focus last sat in one of the browser's lists. Its address
// stands for the whole list in the browser's Tab order.
type listFocus struct {
	row, col int
	id       string    // the track focused in the table, followed as rows shift
	tag      event.Tag // the widget focused, to notice its list being rebuilt
}

// handleFocus runs once per frame after every widget has drained its events.
// The app claims Tab in the browser and overlays: Gio's own traversal walks
// every clickable in paint order and only reaches rows that are laid out.
func (a *App) handleFocus(gtx layout.Context) {
	a.handleModalFocus(gtx)
	if !a.overlayOpen() {
		a.w.overlayStop = nil
	}
	switch {
	case a.overlayOpen():
		a.handleOverlayFocus(gtx)
	case !a.showForm():
		a.followListFocus(gtx)
		a.handleBrowserFocus(gtx)
		a.handleListKeys(gtx)
	}
}

// handleModalFocus focuses the connection form's first empty field when the
// form appears, and returns focus to wherever it was in the browser once the
// overlay or settings form opened over it has gone.
func (a *App) handleModalFocus(gtx layout.Context) {
	form := a.showForm()
	if form && !a.w.formUp {
		gtx.Execute(key.FocusCmd{Tag: a.firstFormField()})
	}
	a.w.formUp = form
	modal := form || a.overlayOpen()
	if !modal && a.w.modalUp && a.w.returnFocus != nil {
		a.enterStop(gtx, a.w.returnFocus, true)
	}
	if !modal {
		a.w.returnFocus = nil
	}
	a.w.modalUp = modal
}

func (a *App) firstFormField() *widget.Editor {
	for _, ed := range []*widget.Editor{&a.w.urlEd, &a.w.userEd, &a.w.passEd} {
		if ed.Len() == 0 {
			return ed
		}
	}
	return &a.w.urlEd
}

// rememberFocus records the browser stop holding focus as an overlay or the
// settings form opens over it, for handleModalFocus to restore.
func (a *App) rememberFocus(gtx layout.Context) {
	if a.w.modalUp {
		return
	}
	a.w.returnFocus = nil
	for _, stop := range a.browserTabOrder() {
		if a.focusedInStop(gtx, stop) {
			a.w.returnFocus = stop
			return
		}
	}
}

// markStop records that tag was laid out enabled this frame, making it a Tab
// stop for the next one.
func (a *App) markStop(gtx layout.Context, tag event.Tag) {
	if gtx.Enabled() {
		a.w.shownStops[tag] = true
	}
}

// browserTabOrder lists the browser's Tab stops in screen order. Only those
// the last frame laid out enabled take part.
func (a *App) browserTabOrder() []event.Tag {
	order := make([]event.Tag, 0, 12+len(a.w.ratingBtns))
	order = append(
		order,
		&a.w.searchBtn,
		&a.w.refreshBtn,
		&a.w.settingsBtn,
		&a.w.sidebarAt,
		&a.w.mixConfigBtn,
		&a.w.playBtn,
		&a.w.tableAt,
		&a.w.prevBtn,
		&a.w.pauseBtn,
		&a.w.nextBtn,
		&a.w.loveBtn,
	)
	for k := range a.w.ratingBtns {
		order = append(order, &a.w.ratingBtns[k])
	}
	order = append(order, &a.w.volume)
	return slices.DeleteFunc(order, func(tag event.Tag) bool { return !a.w.shownStops[tag] })
}

// focusedInStop reports whether focus belongs to stop: the stop itself, or for
// a list, the row or row control last focused in it. Only the lists' own key
// handling focuses their rows, so that is the only cell to check.
func (a *App) focusedInStop(gtx layout.Context, stop event.Tag) bool {
	var tag event.Tag
	switch stop {
	case &a.w.tableAt:
		tag = a.w.tableAt.tag
	case &a.w.sidebarAt:
		tag = a.w.sidebarAt.tag
	default:
		tag = stop
	}
	return tag != nil && gtx.Focused(tag)
}

// handleBrowserFocus cycles Tab through the browser's stops. Gio drops focus
// from a widget a frame doesn't lay out, such as a row scrolled away, so Tab
// then carries on from the last stop focused.
func (a *App) handleBrowserFocus(gtx layout.Context) {
	stops := a.browserTabOrder()
	cur := slices.IndexFunc(stops, func(stop event.Tag) bool { return a.focusedInStop(gtx, stop) })
	if cur < 0 {
		cur = slices.Index(stops, a.w.browserStop)
	}
	cur = tabCycle(gtx, stops, cur, func(stop event.Tag) { a.enterStop(gtx, stop, false) })
	if cur >= 0 {
		a.w.browserStop = stops[cur]
	}
}

// enterStop focuses a browser stop: for a list, its entry row, at the control
// last focused there when keepCol is set and the row itself otherwise.
func (a *App) enterStop(gtx layout.Context, stop event.Tag, keepCol bool) {
	switch stop {
	case &a.w.tableAt:
		col := 0
		if keepCol {
			col = a.w.tableAt.col
		}
		a.focusTableCell(gtx, a.tableEntryRow(), col)
	case &a.w.sidebarAt:
		a.focusSidebarRow(gtx, a.sidebarEntryRow())
	default:
		gtx.Execute(key.FocusCmd{Tag: stop})
	}
}

// followListFocus keeps focus on the same row when its list changes under it:
// rows are rebuilt whenever their count changes, and the mix's shift as it
// advances, so the focused track moves to its new row.
func (a *App) followListFocus(gtx layout.Context) {
	if t := a.w.tableAt; t.tag != nil && gtx.Focused(t.tag) {
		if row := a.trackRow(t.id, t.row); a.tableTag(row, t.col) != t.tag {
			a.focusTableCell(gtx, row, t.col)
		}
	}
	if s := a.w.sidebarAt; s.tag != nil && gtx.Focused(s.tag) && a.sidebarTag(s.row) != s.tag {
		a.focusSidebarRow(gtx, s.row)
	}
}

// trackRow is the row nearest row showing track id, or row itself when no row
// does.
func (a *App) trackRow(id string, row int) int {
	tracks := a.snap.tracks
	for d := 0; row-d >= 0 || row+d < len(tracks); d++ {
		for _, i := range []int{row - d, row + d} {
			if i >= 0 && i < len(tracks) && tracks[i].ID == id {
				return i
			}
		}
	}
	return row
}

// tabCycle steps cur through stops once per Tab press (Shift+Tab backwards),
// wrapping at either end, enters each stop it lands on, and returns where it
// ended. A cur of -1 starts from the first stop, or the last going backwards.
func tabCycle(gtx layout.Context, stops []event.Tag, cur int, enter func(event.Tag)) int {
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameTab, Optional: key.ModShift})
		if !ok {
			return cur
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press || len(stops) == 0 {
			continue
		}
		back := e.Modifiers.Contain(key.ModShift)
		switch {
		case cur < 0 && back:
			cur = len(stops) - 1
		case cur < 0:
			cur = 0
		case back:
			cur = (cur + len(stops) - 1) % len(stops)
		default:
			cur = (cur + 1) % len(stops)
		}
		enter(stops[cur])
	}
}

// tableEntryRow is the row Tab lands on in the track table: the row last
// focused, else the playing row, else the first row in view.
func (a *App) tableEntryRow() int {
	n := len(a.snap.tracks)
	if t := a.w.tableAt; t.row >= 0 {
		if r := a.trackRow(t.id, t.row); r < n {
			return r
		}
	}
	for i := range n {
		if a.rowIsCurrent(i) {
			return i
		}
	}
	pos := a.tableList().Position
	if pos.Offset > 0 && pos.First+1 < n {
		return pos.First + 1
	}
	return pos.First
}

// sidebarEntryRow is the sidebar row Tab lands on: the selected one. Row 0 is
// the mix, row i the playlist i-1.
func (a *App) sidebarEntryRow() int {
	switch {
	case a.snap.mixSelected:
		return 0
	case a.snap.selected >= 0:
		return a.snap.selected + 1
	default:
		return 0
	}
}

// tableList is the list the track table's rows scroll in.
func (a *App) tableList() *widget.List {
	if a.snap.mixSelected {
		return &a.w.mixList
	}
	return &a.w.trackList
}

func (a *App) tableTag(row, col int) event.Tag {
	if row < 0 || row >= len(a.w.trackRows) || row >= len(a.w.rowLoveBtns) || row >= len(a.w.rowQueueBtns) {
		return nil
	}
	switch {
	case col <= 0:
		return &a.w.trackRows[row]
	case col == 1:
		return &a.w.rowLoveBtns[row]
	case col < tableCols-1:
		return &a.w.rowStarsBtns[row][col-2]
	default:
		return &a.w.rowQueueBtns[row]
	}
}

func (a *App) sidebarTag(row int) event.Tag {
	switch {
	case row == 0:
		return &a.w.mixRow
	case row > 0 && row <= len(a.w.plRows):
		return &a.w.plRows[row-1]
	default:
		return nil
	}
}

// focusTableCell scrolls row into view and focuses its cell col.
func (a *App) focusTableCell(gtx layout.Context, row, col int) {
	n := min(len(a.snap.tracks), len(a.w.trackRows))
	if n == 0 {
		return
	}
	row = min(max(row, 0), n-1)
	col = min(max(col, 0), tableCols-1)
	revealListItem(&a.tableList().Position, row)
	tag := a.tableTag(row, col)
	a.w.tableAt = listFocus{row: row, col: col, id: a.snap.tracks[row].ID, tag: tag}
	gtx.Execute(key.FocusCmd{Tag: tag})
}

// focusSidebarRow scrolls the sidebar to row and focuses it.
func (a *App) focusSidebarRow(gtx layout.Context, row int) {
	row = min(max(row, 0), len(a.w.plRows))
	if row > 0 {
		revealListItem(&a.w.plList.Position, row-1)
	}
	tag := a.sidebarTag(row)
	a.w.sidebarAt = listFocus{row: row, tag: tag}
	gtx.Execute(key.FocusCmd{Tag: tag})
}

// handleListKeys moves focus within the browser list holding it: Up and Down
// (Page Up and Page Down, Home and End) between rows, and Left and Right across
// a track row's controls. It runs after the volume slider has taken any arrows
// sent to it while focused.
func (a *App) handleListKeys(gtx layout.Context) {
	for {
		ev, ok := gtx.Event(
			key.Filter{Name: key.NameUpArrow},
			key.Filter{Name: key.NameDownArrow},
			key.Filter{Name: key.NameLeftArrow},
			key.Filter{Name: key.NameRightArrow},
			key.Filter{Name: key.NamePageUp},
			key.Filter{Name: key.NamePageDown},
			key.Filter{Name: key.NameHome},
			key.Filter{Name: key.NameEnd},
		)
		if !ok {
			return
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		switch a.focusedList(gtx) {
		case &a.w.tableAt:
			at := a.w.tableAt
			row, col := moveInList(e.Name, at.row, at.col, a.tableList().Position.Count)
			a.focusTableCell(gtx, row, col)
		case &a.w.sidebarAt:
			row, _ := moveInList(e.Name, a.w.sidebarAt.row, 0, a.w.plList.Position.Count)
			a.focusSidebarRow(gtx, row)
		}
	}
}

// focusedList is the list stop holding focus, if any.
func (a *App) focusedList(gtx layout.Context) event.Tag {
	for _, stop := range []event.Tag{&a.w.tableAt, &a.w.sidebarAt} {
		if a.focusedInStop(gtx, stop) {
			return stop
		}
	}
	return nil
}

// moveInList applies one navigation key to a list position. page is how many
// rows are in view; the callers clamp the result to the list.
func moveInList(name key.Name, row, col, page int) (int, int) {
	page = max(page-1, 1)
	switch name {
	case key.NameUpArrow:
		row--
	case key.NameDownArrow:
		row++
	case key.NameLeftArrow:
		col--
	case key.NameRightArrow:
		col++
	case key.NamePageUp:
		row -= page
	case key.NamePageDown:
		row += page
	case key.NameHome:
		row = 0
	case key.NameEnd:
		row = int(^uint(0) >> 1)
	}
	return row, col
}

// revealListItem scrolls a list of equal-height items so item i is fully on
// screen, as Gio drops focus from a widget the frame doesn't lay out.
func revealListItem(pos *layout.Position, i int) {
	if pos.Count == 0 {
		return
	}
	firstFull, lastFull := pos.First, pos.First+pos.Count-1
	if pos.Offset > 0 {
		firstFull++
	}
	if pos.OffsetLast < 0 {
		lastFull--
	}
	switch {
	case i < firstFull:
		pos.First, pos.Offset = i, 0
	case i > lastFull:
		// Items share a height, so this lines the item up with the bottom edge.
		pos.First += i - (pos.First + pos.Count - 1)
		pos.Offset -= min(pos.OffsetLast, 0)
	}
}

// updateFocusableSlider applies a slider's drags and, while it has focus, its
// arrow keys, each moving it one grid step. A press focuses the slider, so the
// keys act on the one last touched. It reports whether the value changed.
func updateFocusableSlider(gtx layout.Context, f *widget.Float, grid float32) bool {
	changed := f.Update(gtx)
	for {
		ev, ok := gtx.Event(
			key.FocusFilter{Target: f},
			key.Filter{Focus: f, Name: key.NameLeftArrow},
			key.Filter{Focus: f, Name: key.NameRightArrow},
			key.Filter{Focus: f, Name: key.NameDownArrow},
			key.Filter{Focus: f, Name: key.NameUpArrow},
			pointer.Filter{Target: f, Kinds: pointer.Press},
		)
		if !ok {
			return changed
		}
		switch e := ev.(type) {
		case pointer.Event:
			gtx.Execute(key.FocusCmd{Tag: f})
		case key.Event:
			if e.State != key.Press {
				continue
			}
			step := 1
			if e.Name == key.NameLeftArrow || e.Name == key.NameDownArrow {
				step = -1
			}
			f.Value = stepSlider(f.Value, step, grid)
			changed = true
		}
	}
}

// handleOverlayFocus cycles Tab within an open overlay's panel and drops focus
// outside it, so the keyboard never reaches the browser beneath. Tab carries on
// from the last stop the panel focused once scrolling has dropped focus.
func (a *App) handleOverlayFocus(gtx layout.Context) {
	stops := a.overlayTabStops()
	cur := slices.IndexFunc(stops, gtx.Focused)
	if cur < 0 {
		gtx.Execute(key.FocusCmd{})
		cur = slices.Index(stops, a.w.overlayStop)
	}
	cur = tabCycle(
		gtx,
		stops,
		cur,
		func(stop event.Tag) {
			a.revealOverlayStop(stop)
			gtx.Execute(key.FocusCmd{Tag: stop})
		},
	)
	if cur >= 0 {
		a.w.overlayStop = stops[cur]
	}
}

// overlayTabStops lists the open panel's focusable widgets in Tab order.
func (a *App) overlayTabStops() []event.Tag {
	if a.mixConfigOpen {
		return a.mixSliderTags()
	}
	if !a.searchOpen {
		return nil
	}
	stops := []event.Tag{&a.w.searchEd}
	for i := range a.w.searchPlayBtns {
		stops = append(stops, &a.w.searchPlayBtns[i], &a.w.searchQueueBtns[i])
	}
	return stops
}

// revealOverlayStop scrolls the open panel so the widget holding tag is fully
// on screen.
func (a *App) revealOverlayStop(tag event.Tag) {
	if i := slices.Index(a.mixSliderTags(), tag); i >= 0 {
		a.revealMixSlider(i)
		return
	}
	for i := range a.w.searchPlayBtns {
		if tag == &a.w.searchPlayBtns[i] || tag == &a.w.searchQueueBtns[i] {
			revealListItem(&a.w.searchList.Position, i)
			return
		}
	}
}

// revealMixSlider scrolls the mix config's single-item list by its pixel
// offset so slider i lies inside the visible height.
func (a *App) revealMixSlider(i int) {
	span, view := a.w.mixSliderSpans[i], a.w.mixConfigView
	pos := &a.w.mixConfigList.Position
	if view <= 0 || pos.First != 0 {
		return
	}
	switch {
	case span.X < pos.Offset:
		pos.Offset = span.X
	case span.Y > pos.Offset+view:
		pos.Offset = span.Y - view
	}
}
