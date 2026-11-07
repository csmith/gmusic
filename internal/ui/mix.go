package ui

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"

	"chameth.com/gmusic/internal/mix"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

const (
	// mixLookahead is how many generated tracks wait after the current one,
	// enough for the player's prefetch to always have something to buffer.
	mixLookahead = 3

	libraryRefreshInterval = time.Hour
	libraryRetryInterval   = time.Minute
	libraryFetchTimeout    = 10 * time.Minute

	// Slider moves take effect, and persist, once the slider has settled.
	mixWeightDelay = time.Second

	// The bottom of each weight slider is a dead zone meaning "excluded"; the
	// rest is a log scale from 0.1 to 10, with neutral (1) in the middle.
	mixSliderOffZone = 0.04
	// An arrow key moves a slider by a twelfth of a decade, on a grid that
	// lands exactly on Off, neutral and both ends.
	mixSliderStep = mixSliderOffZone
)

// mixSlider is one adjustable weight in the mix config overlay.
type mixSlider struct {
	group, label string
	field        func(*mix.Weights) *float64
}

// mixColumnBreak is the index of the first slider in the overlay's second column.
const mixColumnBreak = 9

var mixSliders = []mixSlider{
	{"Rating", "Loved", func(w *mix.Weights) *float64 { return &w.Starred }},
	{"Rating", "5 stars", func(w *mix.Weights) *float64 { return &w.Rated[4] }},
	{"Rating", "4 stars", func(w *mix.Weights) *float64 { return &w.Rated[3] }},
	{"Rating", "3 stars", func(w *mix.Weights) *float64 { return &w.Rated[2] }},
	{"Rating", "2 stars", func(w *mix.Weights) *float64 { return &w.Rated[1] }},
	{"Rating", "1 star", func(w *mix.Weights) *float64 { return &w.Rated[0] }},
	{"Plays", "Never", func(w *mix.Weights) *float64 { return &w.NeverPlayed }},
	{"Plays", "Rarely", func(w *mix.Weights) *float64 { return &w.RarelyPlayed }},
	{"Plays", "Often", func(w *mix.Weights) *float64 { return &w.FrequentlyPlayed }},
	{"Following the last track", "Same album", func(w *mix.Weights) *float64 { return &w.SameAlbum }},
	{"Following the last track", "Same artist", func(w *mix.Weights) *float64 { return &w.SameArtist }},
	{"Following the last track", "Same genre", func(w *mix.Weights) *float64 { return &w.SameGenre }},
	{"Album position", "Tracks 1–3", func(w *mix.Weights) *float64 { return &w.EarlyTrack }},
	{"Album position", "Tracks 4–6", func(w *mix.Weights) *float64 { return &w.MiddleTrack }},
	{"Album position", "Tracks 7–10", func(w *mix.Weights) *float64 { return &w.LateTrack }},
	{"Album position", "Tracks 11+", func(w *mix.Weights) *float64 { return &w.ExtendedTrack }},
}

// mixHistoryRows is how many already-played tracks the mix view keeps on show.
const mixHistoryRows = 3

// mixQueue is the mix view's tracks around the cursor. Pending play-next tracks
// aren't generated, and the sidebar already lists them, so they're left out.
type mixQueue struct {
	previous []player.Track
	current  *player.Track
	upcoming []player.Track
}

// newMixQueue splits a player state around its cursor. While a play-next track
// is loaded the source cursor hasn't played yet, so it's still to come.
func newMixQueue(ps player.State) mixQueue {
	var q mixQueue
	if t, ok := currentOrParkedTrack(ps); ok {
		q.current = &t
	}
	cursor := max(min(ps.Index, len(ps.Queue)), 0)
	next := min(cursor+1, len(ps.Queue))
	if ps.PlayNextActive {
		next = cursor
	}
	played := ps.Played()
	q.previous = played[max(len(played)-mixHistoryRows, 0):]
	q.upcoming = ps.Queue[next:]
	return q
}

// mixRowsLocked derives the track table's rows from the player state. Their
// server metadata comes from the session index, so edits show up without the
// rows being touched. Call with a.mu held.
func (a *App) mixRowsLocked() (rows []navidrome.Track, played, current int) {
	q := newMixQueue(a.st.ps)
	played, current = len(q.previous), -1
	queue := slices.Clone(q.previous)
	if q.current != nil {
		current = played
		queue = append(queue, *q.current)
	}
	queue = append(queue, q.upcoming...)
	rows = make([]navidrome.Track, len(queue))
	for i, t := range queue {
		rows[i] = a.mixTrackLocked(t)
	}
	return rows, played, current
}

func (a *App) mixTrackLocked(t player.Track) navidrome.Track {
	if meta, ok := a.metaByID[t.ID]; ok {
		return meta
	}
	return navidrome.Track{ID: t.ID, Title: t.Title, Artist: t.Artist, Album: t.Album, Duration: t.Duration}
}

// playMixRow plays a row's track now and lets the mix carry on from it. What
// already played stays behind it, keeping the history and Previous; what was
// still to come is dropped, and the refill pump generates a new tail. s is the
// frame the row was clicked in.
func (a *App) playMixRow(s *snapshot, i int) {
	if i >= len(s.tracks) {
		return
	}
	played := s.ps.Played()
	if cur, ok := currentOrParkedTrack(s.ps); ok && i != s.mixCurrent {
		played = append(played, cur)
	}
	a.mu.Lock()
	tracks := make([]navidrome.Track, 0, len(played)+1)
	for _, t := range played {
		tracks = append(tracks, a.mixTrackLocked(t))
	}
	tracks = append(tracks, s.tracks[i])
	a.mixRegen, a.mixDry = false, false
	a.mu.Unlock()
	a.handOverQueue(tracks, "", true, len(tracks)-1, 0, s.gen)
}

// selectMix shows the mix view in place of a playlist.
func (a *App) selectMix() {
	a.mu.Lock()
	a.selectMixLocked()
	a.mu.Unlock()
	a.invalidate()
}

// selectMixLocked also bumps tracksSeq, so a playlist fetch still in flight
// cannot land its tracks behind the mix view.
func (a *App) selectMixLocked() {
	a.tracksSeq++
	a.st.mixSelected = true
	a.st.selected, a.st.selectedID = -1, ""
	a.st.tracks, a.st.tracksPlaylist = nil, ""
	a.st.tracksErr = ""
	a.st.tracksLoading = false
}

// startMix replaces the programme with a freshly generated mix that follows
// whatever played last.
func (a *App) startMix() {
	a.mu.Lock()
	if a.mixGen == nil || a.mixGen.Size() == 0 {
		a.mu.Unlock()
		return
	}
	a.mixGen.Reshuffle()
	picks := a.mixGen.Generate(a.st.mixWeights, lastPlayedID(a.st.ps), nil, 0, mixLookahead+1)
	gen := a.st.gen
	a.mixRegen, a.mixDry = false, false
	a.mu.Unlock()
	if len(picks) == 0 {
		a.setOpErr("mix: no tracks match the weights")
		return
	}
	a.handOverQueue(picks, "", true, 0, 0, gen)
}

// startLibraryRefresh keeps the generator's library snapshot fresh for the
// session that was just established; the next connect cancels it.
func (a *App) startLibraryRefresh(client *navidrome.Client, gen int) {
	ctx, cancel := context.WithCancel(a.ctx)
	a.mu.Lock()
	if gen != a.st.gen {
		a.mu.Unlock()
		cancel()
		return
	}
	a.libraryCancel = cancel
	a.mu.Unlock()
	go a.refreshLibraryLoop(ctx, client, gen)
}

func (a *App) refreshLibraryLoop(ctx context.Context, client *navidrome.Client, gen int) {
	for {
		delay := a.refreshLibrary(ctx, client, gen)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// refreshLibrary fetches one snapshot and returns how long to wait before the
// next. A failed refresh keeps the previous snapshot, and is only reported
// when there is none to fall back on.
func (a *App) refreshLibrary(ctx context.Context, client *navidrome.Client, gen int) time.Duration {
	a.mu.Lock()
	if gen != a.st.gen {
		a.mu.Unlock()
		return a.libraryInterval
	}
	a.st.libraryLoading = a.st.librarySongs == 0
	a.scanEdits = make(map[editKey]bool, len(a.editInFlight))
	for key := range a.editInFlight {
		a.scanEdits[key] = true
	}
	a.mu.Unlock()
	a.invalidate()

	fetchCtx, cancel := context.WithTimeout(ctx, libraryFetchTimeout)
	songs, err := client.LibrarySongs(fetchCtx)
	cancel()
	positions := make(map[string]int, len(songs))
	for i, s := range songs {
		positions[s.ID] = i
	}

	a.mu.Lock()
	if gen != a.st.gen || ctx.Err() != nil {
		a.mu.Unlock()
		return a.libraryInterval
	}
	edits := a.scanEdits
	a.scanEdits = nil
	a.st.libraryLoading = false
	delay := a.libraryInterval
	if err != nil {
		if a.st.librarySongs == 0 {
			a.st.libraryErr = sanitizeErr(err)
			delay = a.libraryRetry
		}
		a.mu.Unlock()
		a.log.Warn("loading library failed", "err", sanitizeErr(err))
		a.invalidate()
		return delay
	}
	a.mergeLibraryLocked(songs, positions, edits)
	a.mixGen.SetLibrary(songs)
	a.st.librarySongs = len(songs)
	a.st.librarySeconds = sumDurations(songs)
	a.st.libraryErr = ""
	a.mixDry = false
	a.mu.Unlock()
	a.log.Info("library loaded", "tracks", len(songs))
	a.invalidate()
	a.signalMix()
	return delay
}

// mergeLibraryLocked refreshes what the session already knows from a scan, and
// feeds the merged tracks back into songs so the generator agrees. Tracks the
// session doesn't use stay out of the index, which is copied on every edit.
// Edited fields keep the session's value, so metaRevision stays put: an edit
// rejected later can still roll back. Call with a.mu held.
func (a *App) mergeLibraryLocked(songs []navidrome.Track, positions map[string]int, edits map[editKey]bool) {
	next := maps.Clone(a.metaByID)
	for id, known := range a.metaByID {
		i, ok := positions[id]
		if !ok {
			continue
		}
		merged := mergeScannedTrack(known, songs[i])
		if edits[editKey{id: id, kind: editRating}] {
			merged.Rating = known.Rating
		}
		if edits[editKey{id: id, kind: editStarred}] {
			merged.Starred = known.Starred
		}
		next[id], songs[i] = merged, merged
	}
	a.metaByID = next

	rows := slices.Clone(a.st.tracks)
	for i, row := range rows {
		if j, ok := positions[row.ID]; ok {
			rows[i] = songs[j]
		}
	}
	a.st.tracks = rows
}

// mergeScannedTrack takes the listener's fields from the scan even when empty,
// as the server omits them when unset, but keeps known descriptive fields a
// scan leaves blank.
func mergeScannedTrack(known, scanned navidrome.Track) navidrome.Track {
	scanned.Title = cmp.Or(scanned.Title, known.Title)
	scanned.Artist = cmp.Or(scanned.Artist, known.Artist)
	scanned.Album = cmp.Or(scanned.Album, known.Album)
	scanned.Duration = cmp.Or(scanned.Duration, known.Duration)
	scanned.TrackNum = cmp.Or(scanned.TrackNum, known.TrackNum)
	scanned.CoverArt = cmp.Or(scanned.CoverArt, known.CoverArt)
	scanned.AlbumID = cmp.Or(scanned.AlbumID, known.AlbumID)
	scanned.ArtistID = cmp.Or(scanned.ArtistID, known.ArtistID)
	scanned.Genre = cmp.Or(scanned.Genre, known.Genre)
	return scanned
}

// mixTick starts the cooldown of whatever is playing, whichever programme it
// came from, and wakes the refill pump while a mix runs.
func (a *App) mixTick(ps player.State) {
	a.mu.Lock()
	if t, _, ok := ps.Current(); ok && a.mixGen != nil {
		a.mixGen.MarkPlayed(t.ID)
	}
	running := a.st.playMix
	a.mu.Unlock()
	if running {
		a.signalMix()
	}
}

func (a *App) signalMix() {
	select {
	case a.mixCh <- struct{}{}:
	default:
	}
}

func (a *App) pumpMix() {
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-a.mixCh:
			a.refillMix()
		}
	}
}

// refillMix keeps the mix's lookahead full. Like the other programme
// handovers, its checks and the handover share handoverMu, so a Play landing
// meanwhile can never be extended by mistake.
func (a *App) refillMix() {
	a.handoverMu.Lock()
	defer a.handoverMu.Unlock()

	a.mu.Lock()
	p, client := a.st.player, a.st.client
	if !a.st.playerReady || !a.st.playMix || a.st.playGen != a.st.gen ||
		a.mixGen == nil || a.mixDry || a.ctx.Err() != nil {
		a.mu.Unlock()
		return
	}
	// The handover mutex guarantees this reflects any programme committed
	// before we got here, which a watcher-delivered a.st.ps might not yet.
	ps := a.mixSnapshot(p)
	plan := a.planRefillLocked(ps)
	if plan.count == 0 {
		a.mu.Unlock()
		return
	}
	picks := a.mixGen.Generate(a.st.mixWeights, plan.seedID, plan.exclude, plan.from, plan.count)
	if len(picks) == 0 {
		a.mixDry = true
		a.st.opErr = "mix: no tracks match the weights"
		a.mu.Unlock()
		a.invalidate()
		return
	}
	queue, err := a.resolveQueueLocked(client, picks)
	if err == nil {
		a.indexSessionTracksLocked(picks)
	}
	a.mixRegen = false
	a.mu.Unlock()
	if err == nil {
		err = a.mixExtend(p, plan.from, queue)
	}

	a.mu.Lock()
	switch {
	case err == nil:
		if _, temp := ps.PlayNextCurrent(); temp {
			a.mixHeard = max(a.mixHeard, playNextOrdinal(ps)+1)
		}
	case plan.regen:
		a.mixRegen = true
	}
	a.mu.Unlock()
	// A moved queue means the player published a newer state, whose tick will
	// plan again from it.
	if err != nil && !errors.Is(err, player.ErrQueueMoved) && a.ctx.Err() == nil {
		a.setOpErr("mix: " + sanitizeErr(err))
	}
}

type mixRefillPlan struct {
	from    int
	seedID  string
	exclude []string
	count   int
	regen   bool
}

// planRefillLocked decides what the queue needs. Generated tracks normally
// chain from each other, but they are thrown away and regenerated when they no
// longer reflect the listener: a play-next track has started for the first
// time, so the next track should follow it, or the weights have changed.
// Previous walking back to a run's track changes nothing, as the tail holds the
// source tracks the listener stepped back from. Call with a.mu held.
func (a *App) planRefillLocked(ps player.State) mixRefillPlan {
	next := ps.Index + 1
	if ps.PlayNextActive {
		next = ps.Index
	}
	next = max(min(next, len(ps.Queue)), 0)
	lastPlayed := lastPlayedID(ps)

	_, isTemp := ps.PlayNextCurrent()
	if a.mixRegen || (isTemp && playNextOrdinal(ps) >= a.mixHeard) {
		return mixRefillPlan{from: next, seedID: lastPlayed, count: mixLookahead, regen: true}
	}
	tail := len(ps.Queue) - next
	if tail >= mixLookahead {
		return mixRefillPlan{}
	}
	plan := mixRefillPlan{
		from:    len(ps.Queue),
		seedID:  lastPlayed,
		exclude: []string{lastPlayed},
		count:   mixLookahead - tail,
	}
	for _, t := range ps.Queue[next:] {
		plan.exclude = append(plan.exclude, t.ID)
		plan.seedID = t.ID
	}
	return plan
}

// The mix config overlay's state is frame-goroutine-only. Its sliders keep their
// values while it's closed, and a pending weight change settles on its own timer.
func (a *App) openMixConfig() {
	if !a.searchOpen {
		a.mixConfigOpen = true
	}
}

// handleMixSlider applies drags and, while the slider has focus, arrow keys.
// A press focuses the slider, so the keys act on the one last touched.
func (a *App) handleMixSlider(gtx layout.Context, i int) {
	f := &a.w.mixSliders[i]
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
			break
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
			f.Value = stepSlider(f.Value, step)
			changed = true
		}
	}
	if changed {
		a.applyMixWeight(i, sliderToWeight(f.Value))
	}
}

func (a *App) mixSliderTags() []event.Tag {
	tags := make([]event.Tag, len(a.w.mixSliders))
	for i := range a.w.mixSliders {
		tags[i] = &a.w.mixSliders[i]
	}
	return tags
}

// applyMixWeight records a slider change. Called on the frame goroutine.
func (a *App) applyMixWeight(i int, value float64) {
	a.mu.Lock()
	w := a.st.mixWeights
	*mixSliders[i].field(&w) = value
	a.st.mixWeights = w
	a.st.creds.Mix = &w
	if a.mixWeightTimer != nil {
		a.mixWeightTimer.Stop()
	}
	a.mixWeightTimer = time.AfterFunc(mixWeightDelay, a.mixWeightsSettled)
	a.mu.Unlock()
	a.invalidate()
}

func (a *App) mixWeightsSettled() {
	if a.ctx.Err() != nil {
		return
	}
	a.mu.Lock()
	a.mixRegen, a.mixDry = true, false
	a.mu.Unlock()
	a.saveConfig()
	a.signalMix()
}

// playNextOrdinal is the current run track's place among every play-next track
// of the programme. Previous moves drained runs back into the active one but
// never reorders them, so a track keeps its place however the listener walks.
func playNextOrdinal(ps player.State) int {
	ordinal := ps.PlayNextPos
	for _, run := range ps.PlayNextPlayed {
		ordinal += len(run)
	}
	return ordinal
}

func lastPlayedID(ps player.State) string {
	if t, ok := currentOrParkedTrack(ps); ok {
		return t.ID
	}
	return ""
}

func weightToSlider(v float64) float32 {
	if v <= 0 {
		return 0
	}
	return float32(mixSliderOffZone + clamp01((math.Log10(v)+1)/2)*(1-mixSliderOffZone))
}

// sliderToWeight rounds to two significant figures: more would be false
// precision, and the persisted values stay readable.
func sliderToWeight(pos float32) float64 {
	if pos < mixSliderOffZone {
		return 0
	}
	rounded, _ := strconv.ParseFloat(
		strconv.FormatFloat(
			math.Pow(10, 2*(float64(pos)-mixSliderOffZone)/(1-mixSliderOffZone)-1),
			'g',
			2,
			64,
		),
		64,
	)
	return rounded
}

// stepSlider moves pos by steps grid points, from the grid point nearest it,
// so a value left between points by a drag still moves the way it was pushed.
func stepSlider(pos float32, steps int) float32 {
	last := int(math.Round(1 / mixSliderStep))
	return float32(
		min(
			max(int(math.Round(float64(pos/mixSliderStep)))+steps, 0),
			last,
		),
	) / float32(last)
}

func weightLabel(v float64) string {
	if v <= 0 {
		return "Off"
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}
