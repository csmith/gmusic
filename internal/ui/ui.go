// Package ui implements the gmusic Gio window: a playlist sidebar, a track
// table and a transport bar, driven asynchronously against a Navidrome
// server and a local mpv-backed player.
//
// Threading follows the usual Gio contract: only the frame goroutine touches
// widgets. Background work (server calls, player operations) mutates the
// mutex-guarded state and invalidates the window; each frame copies the
// state out under the lock and renders the copy. Every asynchronous
// operation is sequenced so a stale result can never overwrite a newer one
// (connectSeq, playlistsSeq, tracksSeq, playSeq), and playback is also bound
// to the connection generation so a reconnect drops whatever an older
// client was still resolving.
//
// Scrobbling lives in scrobble.go: watchPlayer feeds each player snapshot
// into the scrobbler, which announces new plays (submission=false) and
// records them once actually listened to for min(50% duration, 4 minutes)
// (submission=true), with seeks and pauses earning nothing.
//
// Playback position persistence lives in resume.go: the same snapshots
// update a per-server/account record (playlist, track index + id, seconds)
// that the next startup uses to cue the restored queue paused at the saved
// spot — the saved track must still sit at its saved index, otherwise the
// restore resets to the playlist start; nothing ever auto-plays.
package ui

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"gioui.org/app"
	"gioui.org/io/key"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/media"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

const (
	windowWidthDp  = 1100
	windowHeightDp = 720
	sidebarWidthDp = 264

	// Timeouts bound every network and player round trip so a stuck server
	// can never wedge the UI's state machine.
	connectTimeout  = 20 * time.Second
	requestTimeout  = 20 * time.Second
	playerOpTimeout = 5 * time.Second
	playTimeout     = 60 * time.Second

	// Volume changes are debounced before reaching mpv, and persisted to
	// the config only after the slider has settled.
	volumeCmdDelay  = 150 * time.Millisecond
	volumeSaveDelay = time.Second

	// Search queries are debounced before reaching the server.
	searchDebounceDelay = 250 * time.Millisecond
)

type connState int

const (
	connForm   connState = iota // no session yet: the form is the app
	connOnline                  // a session is live; playlists and playback available
)

// state is everything the UI renders. It is owned by the mutex: background
// goroutines update it and invalidate the window; frames copy it out under
// the lock. Slices and player states are replaced, never mutated in place.
type state struct {
	conn       connState
	connecting bool          // a connect or reconnect attempt is in flight
	formErr    string        // connection form error
	creds      config.Config // working credential set (incl. live volume)

	client *navidrome.Client
	gen    int // connection generation; bumped on every successful connect
	// playGen is the generation whose client resolved the queue the player
	// is running. Scrobbling only happens while playGen == gen: a queue
	// resolved by an older session goes silent rather than posting track
	// ids the live client may not understand. It is committed only by
	// programme handovers (playTracks, cueResumeTry, and a play-next append
	// onto a truly empty programme), under handoverMu.
	playGen int
	// playPlaylist is the ID of the playlist whose tracks form the queue
	// the player is running; "" when the queue has no known playlist
	// origin. Resume recording keys off it: the transport's queue outlives
	// sidebar selections, so the playing playlist is captured at handover
	// time, not read from the current selection.
	playPlaylist string

	playlists        []navidrome.Playlist
	playlistsErr     string
	playlistsLoading bool

	selected       int    // selected playlist index, -1 when none
	selectedID     string // ID of the selected playlist; "" when none
	tracks         []navidrome.Track
	tracksPlaylist string // name of the playlist the tracks belong to
	tracksErr      string
	tracksLoading  bool

	resolving bool // a StreamURL resolution + Play handover is in flight

	player      *player.Player
	playerReady bool
	playerErr   string // mpv missing etc; browsing still works
	ps          player.State

	searchResults []navidrome.Track // newest query's results, relevance order
	searchErr     string
	searchLoading bool

	opErr string // most recent transient operation error
}

// snapshot is the per-frame copy the layout functions read freely.
type snapshot struct {
	conn             connState
	connecting       bool
	settingsOpen     bool
	formErr          string
	creds            config.Config
	gen              int
	playlists        []navidrome.Playlist
	playlistsErr     string
	playlistsLoading bool
	selected         int
	tracks           []navidrome.Track
	tracksPlaylist   string
	tracksErr        string
	tracksLoading    bool
	resolving        bool
	playerReady      bool
	playerErr        string
	ps               player.State
	opErr            string
	curCover         string          // cover id of the playing track, "" if unknown
	curArt           paint.ImageOp   // decoded cover for curCover, zero if not fetched
	curMeta          navidrome.Track // playing track's server metadata, valid when curMetaOK
	curMetaOK        bool            // the playing track's metadata is known this session
	searchResults    []navidrome.Track
	searchErr        string
	searchLoading    bool
}

// widgets holds every Gio widget. Only the frame goroutine touches it.
type widgets struct {
	urlEd, userEd, passEd widget.Editor
	connectBtn            widget.Clickable
	cancelBtn             widget.Clickable
	refreshBtn            widget.Clickable
	playBtn               widget.Clickable
	prevBtn               widget.Clickable
	pauseBtn              widget.Clickable
	nextBtn               widget.Clickable
	settingsBtn           widget.Clickable
	loveBtn               widget.Clickable
	ratingBtns            [5]widget.Clickable
	volume                widget.Float
	plList                widget.List
	trackList             widget.List
	plRows                []widget.Clickable
	trackRows             []widget.Clickable
	rowQueueBtns          []widget.Clickable // per-row queue-to-play-next
	// Track table row edit controls and the wheel-scroll interceptor; all
	// frame-goroutine-only. See input.go for how they are driven.
	rowLoveBtns  []widget.Clickable
	rowStarsBtns [][5]widget.Clickable
	tableWheel   tableScrollState
	// Search overlay widgets: the query editor, its result list and the
	// per-result Play and Queue buttons; all frame-goroutine-only.
	searchEd        widget.Editor
	searchList      widget.List
	searchPlayBtns  []widget.Clickable
	searchQueueBtns []widget.Clickable
}

// App is the whole gmusic window.
type App struct {
	log      *slog.Logger
	cfgPath  string
	cacheDir string

	window *app.Window
	// pendingRaise records an activation request (a second launch asking
	// this instance to raise its window) that arrived before the window
	// existed; applied once Run creates it (a.mu-guarded).
	pendingRaise bool
	theme        *material.Theme
	cols         colors
	w            widgets

	ctx      context.Context
	cancel   context.CancelFunc
	stopOnce sync.Once

	mu           sync.Mutex
	saveMu       sync.Mutex // serializes config saves; each takes its snapshot under it
	st           state
	snap         snapshot
	connectSeq   int
	playlistsSeq int
	tracksSeq    int
	playSeq      int
	ensuring     bool // a player.New attempt is in flight
	urlCache     map[string]string
	scr          scrobbler   // play tracking for Navidrome scrobbling (a.mu-guarded)
	plog         playTracker // playback event logging (a.mu-guarded)
	// Session metadata index and cover-art state (a.mu-guarded). metaByID
	// is keyed by track id and only ever replaced wholesale; artCache maps
	// cover ids to decoded, frame-ready images with FIFO eviction.
	metaByID     map[string]navidrome.Track
	metaRevision uint64 // increments whenever server metadata is refetched
	artCache     map[string]paint.ImageOp
	artOrder     []string
	artSeq       int
	artInflight  string
	artFailAfter map[string]time.Time
	editSeq      map[editKey]int // optimistic token per track/field

	// playQueue hands a resolved queue to the player under the play timeout.
	// New installs the real player.Play call; both handovers — the
	// transport's playFrom and the media-key queue restart — go through it,
	// and tests replace it so they can be observed without spawning mpv.
	playQueue func(p *player.Player, queue []player.Track, index int) error

	// cueQueue hands a resolved queue to the player cued paused at a saved
	// position — the startup restore handover (player.Cue). Same seam
	// pattern as playQueue: tests replace it to observe the handover.
	cueQueue func(p *player.Player, queue []player.Track, index int, position float64) error

	// Resume persistence and restore (all mu-guarded). resumePending is
	// the startup restore request loaded from the config (nil when the
	// config had none); resumeSaveTimer throttles position-only record
	// saves; resumeSaveInterval bounds that throttle and is shrunk by
	// tests.
	resumePending      *config.Resume
	resumeSaveTimer    *time.Timer
	resumeSavePending  bool
	resumeSaveInterval time.Duration

	// Search overlay and window title. searchOpen is frame-goroutine-only
	// bookkeeping; the search sequence, debounce timer, in-flight request
	// cancellation and title record are a.mu-guarded because debounce timer
	// and shutdown goroutines touch them. searchDebounce is shrunk by tests.
	searchOpen     bool           // the overlay is up over the browser
	searchSeq      int            // only the newest query stores results
	searchTimer    *time.Timer    // pending debounced dispatch
	searchCancel   *searchRequest // in-flight request's cancellation handle
	searchDebounce time.Duration
	windowTitle    string // last title applied via applyTitle

	// transportPause toggles transport pause/resume. New installs the real
	// playerOp call; the Space shortcut goes through it, and tests replace
	// it so keyboard dispatch is observable without spawning mpv.
	transportPause func()

	// playNextHandover appends resolved tracks to the player's temporary
	// play-next run. New installs the real player.PlayNext call (bounded by
	// the player-op timeout); the queue actions hand their appends to a
	// single pump goroutine (pnCh) which calls it, and tests replace it so
	// queue actions are observable without spawning mpv.
	playNextHandover func(p *player.Player, tracks []player.Track) error
	// pnCh serializes play-next handovers onto the pump goroutine in click
	// order; pnAppendQueue bounds how many may pile up while the player is
	// stuck (a full channel surfaces an error instead of blocking frames).
	pnCh chan pnAppend

	// handoverMu serializes the programme handovers that reach the player
	// (playTracks, cueResumeTry, the media-key queue restart and the
	// play-next pump) together with the staleness checks that gate them, so
	// a check that passed cannot be invalidated by a handover landing first:
	// whichever handover takes the mutex installs its programme, and the
	// loser's re-check — taken inside the same critical section — drops it.
	// It must never be held while holding a.mu (the state lock is only ever
	// taken inside it, briefly), and the blocking player IPC runs under it
	// but outside a.mu. Frame goroutines never wait on it: the handovers
	// run on their own goroutines.
	handoverMu sync.Mutex

	// Debounce timers fire on timer goroutines; they only read
	// mutex-guarded fields and are stopped during shutdown so no stale
	// save outlives the window.
	volumeCmdTimer  *time.Timer
	volumeSaveTimer *time.Timer

	// settingsOpen survives across goroutines (connect clears it) and is
	// mu-guarded; lastSelected is frame-goroutine-only bookkeeping.
	settingsOpen bool // the connection form is open over an online session
	lastSelected int  // detects selection changes to reset table scroll

	// MPRIS media keys (Linux); inert without a session bus and in tests
	// because only Run starts it.
	media *media.Server
}

// New creates the app. cfg holds the persisted settings; cfgPath is where
// they were loaded from and where they will be saved again.
func New(cfg config.Config, cfgPath string, log *slog.Logger) *App {
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{
		log:            log,
		cfgPath:        cfgPath,
		cacheDir:       userCacheDir(log),
		ctx:            ctx,
		cancel:         cancel,
		urlCache:       make(map[string]string),
		editSeq:        make(map[editKey]int),
		artCache:       make(map[string]paint.ImageOp),
		artFailAfter:   make(map[string]time.Time),
		theme:          newTheme(defaultColors()),
		cols:           defaultColors(),
		lastSelected:   -1,
		scr:            newScrobbler(),
		searchDebounce: searchDebounceDelay,
		pnCh:           make(chan pnAppend, pnAppendQueue),
	}
	a.st.creds = cfg
	a.st.conn = connForm
	a.st.selected = -1
	a.w.plList.Axis = layout.Vertical
	a.w.trackList.Axis = layout.Vertical
	a.w.searchList.Axis = layout.Vertical
	a.w.urlEd.SingleLine = true
	a.w.urlEd.Submit = true
	a.w.userEd.SingleLine = true
	a.w.userEd.Submit = true
	a.w.passEd.SingleLine = true
	a.w.passEd.Submit = true
	a.w.passEd.Mask = '•'
	// The search field is single-line: Enter must dispatch the query
	// immediately (SubmitEvent), never insert a newline into it.
	a.w.searchEd.SingleLine = true
	a.w.searchEd.Submit = true
	// Prefill the form so a saved connection comes back editable.
	a.w.urlEd.SetText(cfg.ServerURL)
	a.w.userEd.SetText(cfg.Username)
	a.w.passEd.SetText(cfg.Password)
	a.w.volume.Value = float32(clamp01(cfg.Volume / 100))
	a.media = media.New("gmusic", &mediaAdapter{app: a}, log)
	a.transportPause = func() {
		a.playerOp("pause", (*player.Player).Pause)
	}
	a.playQueue = func(p *player.Player, queue []player.Track, index int) error {
		ctx, cancel := context.WithTimeout(a.ctx, playTimeout)
		defer cancel()
		return p.Play(ctx, queue, index)
	}
	a.playNextHandover = func(p *player.Player, tracks []player.Track) error {
		ctx, cancel := context.WithTimeout(a.ctx, playerOpTimeout)
		defer cancel()
		return p.PlayNext(ctx, tracks)
	}
	// One pump goroutine serializes play-next appends so rapid queue
	// actions reach the player in click order.
	go a.pumpPlayNext()
	a.cueQueue = func(p *player.Player, queue []player.Track, index int, position float64) error {
		ctx, cancel := context.WithTimeout(a.ctx, playTimeout)
		defer cancel()
		return p.Cue(ctx, queue, index, position)
	}
	a.resumeSaveInterval = defaultResumeSaveInterval
	if cfg.Resume != nil {
		r := *cfg.Resume
		a.resumePending = &r
	}
	return a
}

// userCacheDir resolves the player cache directory; a failure only means
// player.New will report the problem later — browsing must still work.
func userCacheDir(log *slog.Logger) string {
	base, err := os.UserCacheDir()
	if err != nil {
		log.Warn("resolving cache dir; player caching disabled", "err", err)
		return ""
	}
	return filepath.Join(base, "gmusic")
}

// Raise asks the window to come to the foreground. Single-instance
// activation (a second launch) forwards its request here, from a goroutine.
// Best effort: a request arriving before the window exists is remembered
// and applied when Run creates it; on Wayland, Gio cannot raise or focus a
// window, so desktop shells may ignore the request entirely.
func (a *App) Raise() {
	a.mu.Lock()
	w := a.window
	if w == nil {
		a.pendingRaise = true
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	// Perform dispatches to the window's own event loop and queues the
	// action when the driver is not up yet.
	w.Perform(system.ActionRaise)
}

// takePendingRaise reports and clears an activation request queued before
// the window existed. Called from Run's goroutine when creating the window.
func (a *App) takePendingRaise() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	pending := a.pendingRaise
	a.pendingRaise = false
	return pending
}

// Run opens the window and serves it until it closes. app.Main must run on
// the process' main thread; the window loop itself runs on this goroutine.
func (a *App) Run() {
	go func() {
		w := &app.Window{}
		w.Option(
			app.Size(unit.Dp(windowWidthDp), unit.Dp(windowHeightDp)),
			app.Title("gmusic"),
		)
		// Publish the window under the lock so Raise (called from other
		// goroutines) can never race this write, then apply any activation
		// request that arrived while the window did not exist yet.
		a.mu.Lock()
		a.window = w
		a.mu.Unlock()
		if a.takePendingRaise() {
			w.Perform(system.ActionRaise)
		}
		// Media keys are best effort: an unavailable session bus only logs.
		a.media.Start()
		a.start()
		err := a.loop()
		a.shutdown()
		if err != nil {
			a.log.Error("window loop failed", "err", err)
			os.Exit(1)
		}
		os.Exit(0)
	}()
	app.Main()
}

func (a *App) loop() error {
	var ops op.Ops
	for {
		switch e := a.window.Event().(type) {
		case app.DestroyEvent:
			return e.Err
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			a.frame(gtx)
			e.Frame(gtx.Ops)
		}
	}
}

// start kicks off the automatic first connection when the config already
// holds credentials; on failure the (prefilled) form appears with the error.
func (a *App) start() {
	a.mu.Lock()
	creds, conn := a.st.creds, a.st.conn
	a.mu.Unlock()
	if conn == connForm && creds.ServerURL != "" && creds.Username != "" {
		a.connect(creds.ServerURL, creds.Username, creds.Password)
	}
}

func (a *App) frame(gtx layout.Context) {
	a.snapshotState()
	a.handleEvents(gtx)
	a.maybeFetchArt()
	paint.Fill(gtx.Ops, a.cols.background)
	a.layoutRoot(gtx)
}

func (a *App) snapshotState() {
	a.mu.Lock()
	defer a.mu.Unlock()
	meta, metaOK, cover, art := a.currentArtLocked()
	a.snap = snapshot{
		conn:             a.st.conn,
		connecting:       a.st.connecting,
		settingsOpen:     a.settingsOpen,
		formErr:          a.st.formErr,
		creds:            a.st.creds,
		gen:              a.st.gen,
		playlists:        a.st.playlists,
		playlistsErr:     a.st.playlistsErr,
		playlistsLoading: a.st.playlistsLoading,
		selected:         a.st.selected,
		tracks:           a.st.tracks,
		tracksPlaylist:   a.st.tracksPlaylist,
		tracksErr:        a.st.tracksErr,
		tracksLoading:    a.st.tracksLoading,
		resolving:        a.st.resolving,
		playerReady:      a.st.playerReady,
		playerErr:        a.st.playerErr,
		ps:               a.st.ps,
		opErr:            a.st.opErr,
		curCover:         cover,
		curArt:           art,
		curMeta:          meta,
		curMetaOK:        metaOK,
		searchResults:    a.st.searchResults,
		searchErr:        a.st.searchErr,
		searchLoading:    a.st.searchLoading,
	}
}

// ---------------------------------------------------------------------------
// Events and actions (frame goroutine unless noted)
// ---------------------------------------------------------------------------

func (a *App) handleEvents(gtx layout.Context) {
	// Escape closes the search overlay when it is up, else the settings
	// overlay (abandoning any reconnect it started); when there is no
	// connection the form is the app, so there is nothing to close back to.
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			if a.searchOpen {
				a.closeSearch()
			} else {
				a.closeSettings()
			}
		}
	}

	// Ctrl+K opens the search overlay over the online browser and focuses
	// its text field.
	a.handleSearchKeys(gtx)

	// Space toggles transport play/pause unless text is being entered or
	// the connection form covers the app.
	a.handleSpaceKey(gtx)

	for {
		ev, ok := a.w.urlEd.Update(gtx)
		if !ok {
			break
		}
		if _, isSubmit := ev.(widget.SubmitEvent); isSubmit {
			a.submitConnect()
		}
	}
	for {
		ev, ok := a.w.userEd.Update(gtx)
		if !ok {
			break
		}
		if _, isSubmit := ev.(widget.SubmitEvent); isSubmit {
			a.submitConnect()
		}
	}
	for {
		ev, ok := a.w.passEd.Update(gtx)
		if !ok {
			break
		}
		if _, isSubmit := ev.(widget.SubmitEvent); isSubmit {
			a.submitConnect()
		}
	}

	// Search overlay: typing (re)arms the debounced query, Enter dispatches
	// immediately, and each result row's buttons play or queue that track.
	for {
		ev, ok := a.w.searchEd.Update(gtx)
		if !ok {
			break
		}
		switch ev.(type) {
		case widget.ChangeEvent:
			a.scheduleSearch()
		case widget.SubmitEvent:
			a.searchSubmit()
		}
	}
	a.ensureSearchWidgets()
	for i := range a.w.searchPlayBtns {
		for a.w.searchPlayBtns[i].Clicked(gtx) {
			a.playSearchResult(i)
		}
	}
	for i := range a.w.searchQueueBtns {
		for a.w.searchQueueBtns[i].Clicked(gtx) {
			a.queueSearchResult(i)
		}
	}

	for a.w.connectBtn.Clicked(gtx) {
		a.submitConnect()
	}
	for a.w.cancelBtn.Clicked(gtx) {
		a.closeSettings()
	}
	for a.w.settingsBtn.Clicked(gtx) {
		a.mu.Lock()
		a.settingsOpen = true
		a.mu.Unlock()
		a.invalidate()
	}

	for a.w.refreshBtn.Clicked(gtx) {
		a.fetchPlaylists()
	}
	for a.w.playBtn.Clicked(gtx) {
		a.playFrom(0)
	}
	for a.w.prevBtn.Clicked(gtx) {
		a.playerOp("previous", (*player.Player).Previous)
	}
	for a.w.pauseBtn.Clicked(gtx) {
		a.playerOp("pause", (*player.Player).Pause)
	}
	for a.w.nextBtn.Clicked(gtx) {
		a.playerOp("next", (*player.Player).Next)
	}

	// Loved heart toggles; clicking a star sets that rating, clicking the
	// star matching the current rating clears it. Both drain every click
	// event the frame was handed, as all clickables here do.
	for a.w.loveBtn.Clicked(gtx) {
		a.editCurrentTrack(editStarred, map[bool]int{true: 0, false: 1}[a.snap.curMeta.IsStarred()])
	}
	for k := range a.w.ratingBtns {
		if a.w.ratingBtns[k].Clicked(gtx) {
			v := k + 1
			if a.snap.curMeta.Rating == v {
				v = 0
			}
			a.editCurrentTrack(editRating, v)
		}
	}

	a.ensureRowWidgets()
	for i := range a.w.plRows {
		if a.w.plRows[i].Clicked(gtx) {
			a.selectPlaylist(i)
		}
	}
	// Row clicks and the table's accelerated wheel scrolling; the row
	// handler routes play clicks around the rows' edit controls.
	a.handleTableRowEvents(gtx)
	a.handleTableWheel(gtx)

	// The slider is the source of truth while it moves; the debounced
	// timers carry the value out to mpv and the config file.
	if a.w.volume.Update(gtx) {
		a.applyVolume(sliderToVolume(a.w.volume.Value))
	}

	// Reset the table scroll when the selection changed since last frame.
	if a.snap.selected != a.lastSelected {
		a.lastSelected = a.snap.selected
		a.w.trackList.Position.First = 0
		a.w.trackList.Position.Offset = 0
	}
}

// ensureRowWidgets keeps the per-row clickables in sync with list lengths.
// Rows only ever grow or shrink wholesale with their lists, and only the
// frame goroutine calls this.
func (a *App) ensureRowWidgets() {
	if n := len(a.snap.playlists); len(a.w.plRows) != n {
		a.w.plRows = make([]widget.Clickable, n)
	}
	if n := len(a.snap.tracks); len(a.w.trackRows) != n {
		a.w.trackRows = make([]widget.Clickable, n)
	}
	if n := len(a.snap.tracks); len(a.w.rowQueueBtns) != n {
		a.w.rowQueueBtns = make([]widget.Clickable, n)
	}
}

// ensureSearchWidgets keeps the per-result Play and Queue buttons in sync
// with the search results, mirroring ensureRowWidgets.
func (a *App) ensureSearchWidgets() {
	if n := len(a.snap.searchResults); len(a.w.searchPlayBtns) != n {
		a.w.searchPlayBtns = make([]widget.Clickable, n)
		a.w.searchQueueBtns = make([]widget.Clickable, n)
	}
}

func (a *App) showForm() bool {
	a.mu.Lock()
	so := a.settingsOpen
	a.mu.Unlock()
	return so || a.snap.conn != connOnline
}

func (a *App) submitConnect() {
	a.connect(a.w.urlEd.Text(), a.w.userEd.Text(), a.w.passEd.Text())
}

// connect validates the form input, pings the server and — only after a
// successful Ping — persists the credentials and brings the session online.
// Attempts are sequenced: only the newest one may store a result, and a
// failed or superseded attempt leaves an existing session untouched — the
// browser stays available behind the open settings form, whose Cancel and
// Escape always lead back to it.
func (a *App) connect(serverURL, username, password string) {
	if msg := validateConnectInput(serverURL, username); msg != "" {
		a.update(func(s *state) { s.formErr = msg })
		a.invalidate()
		return
	}
	a.mu.Lock()
	a.connectSeq++
	seq := a.connectSeq
	a.st.connecting = true
	a.st.formErr = ""
	a.mu.Unlock()
	a.invalidate()

	go func() {
		cl, err := navidrome.New(serverURL, username, password)
		if err == nil {
			ctx, cancel := context.WithTimeout(a.ctx, connectTimeout)
			err = cl.Ping(ctx)
			cancel()
		}
		a.mu.Lock()
		if seq != a.connectSeq {
			a.mu.Unlock()
			return
		}
		if err != nil {
			a.st.connecting = false
			a.st.formErr = sanitizeErr(err)
			a.mu.Unlock()
			a.log.Error("connecting failed", "err", err)
			a.invalidate()
			return
		}
		// Everything that belongs to the new session happens under this one
		// lock — client, generation, credentials, the settings overlay and
		// the session reset — so a newer attempt can never interleave in a
		// gap and have this stale one overwrite its credentials afterwards.
		cfg := a.st.creds
		cfg.ServerURL, cfg.Username, cfg.Password = serverURL, username, password
		a.st.creds = cfg
		a.st.client = cl
		a.st.gen++
		a.st.conn = connOnline
		a.st.connecting = false
		a.st.formErr = ""
		a.settingsOpen = false
		a.resetSessionLocked()
		a.mu.Unlock()
		a.invalidate()

		a.log.Info("connected to server", "server", hostForLog(serverURL))
		a.saveConfig()
		a.fetchPlaylists()
		a.ensurePlayer()
	}()
}

// closeSettings leaves the settings form (a no-op when it is not open over
// an online session) and abandons any reconnect attempt it started: the
// attempt's sequence is invalidated so a late Ping can never commit, and
// the previous session keeps running untouched.
func (a *App) closeSettings() {
	a.mu.Lock()
	open := a.settingsOpen
	if open {
		a.settingsOpen = false
		a.connectSeq++
		a.st.connecting = false
		a.st.formErr = ""
	}
	a.mu.Unlock()
	if open {
		a.invalidate()
	}
}

// resetSessionLocked drops every piece of per-session data: stream URLs
// cached under the previous server/account (they embed that server's auth
// tokens), the old playlist list, selection and track list. Call with a.mu
// held right after a successful (re)connect.
func (a *App) resetSessionLocked() {
	a.urlCache = make(map[string]string)
	a.st.playGen = 0
	// The queue loses its playlist identity with the session that resolved
	// it; the persisted resume record survives on purpose — it is scoped
	// by server/account and only ever restored for a matching session.
	a.st.playPlaylist = ""
	a.metaByID = nil
	a.artCache = make(map[string]paint.ImageOp)
	a.artOrder = nil
	a.artFailAfter = make(map[string]time.Time)
	a.artInflight = ""
	a.st.playlists = nil
	a.st.playlistsErr = ""
	a.st.playlistsLoading = false
	a.st.selected = -1
	a.st.selectedID = ""
	a.st.tracks = nil
	a.st.tracksPlaylist = ""
	a.st.tracksErr = ""
	a.st.tracksLoading = false
	a.st.resolving = false
	// Search state came from the old session's client and belongs to its
	// server/account just as much as the playlists do: stop its pending
	// debounce timer, cancel its in-flight request, and drop its results.
	a.stopSearchLocked()
	a.st.searchResults = nil
	a.st.searchErr = ""
	a.st.searchLoading = false
}

// fetchPlaylists refreshes the sidebar. Only the newest fetch stores its
// result, and a reconnect (gen bump) invalidates whatever an older client
// was still returning.
func (a *App) fetchPlaylists() {
	a.mu.Lock()
	client, gen := a.st.client, a.st.gen
	if client == nil {
		a.mu.Unlock()
		return
	}
	a.playlistsSeq++
	seq := a.playlistsSeq
	a.st.playlistsLoading = true
	a.st.playlistsErr = ""
	a.mu.Unlock()
	a.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, requestTimeout)
		defer cancel()
		pl, err := client.Playlists(ctx)
		a.mu.Lock()
		if seq != a.playlistsSeq || gen != a.st.gen {
			a.mu.Unlock()
			return
		}
		a.st.playlistsLoading = false
		if err != nil {
			a.st.playlistsErr = sanitizeErr(err)
			a.mu.Unlock()
			a.invalidate()
			return
		}
		a.st.playlists = pl
		a.st.playlistsErr = ""
		// Re-resolve the selection by playlist ID: a refresh may reorder
		// the list (silently repointing a stored index) or drop the
		// selected playlist entirely.
		idx := -1
		if a.st.selectedID != "" {
			for i, p := range pl {
				if p.ID == a.st.selectedID {
					idx = i
					break
				}
			}
		}
		var action func()
		switch {
		case idx >= 0:
			// Still there: keep it selected and reload its tracks so
			// server-side edits and reorders (even same-length ones) are
			// picked up.
			a.st.selected = idx
			action = func() { a.selectPlaylist(idx) }
		case a.st.selectedID != "":
			// The selected playlist vanished: drop the stale track list.
			a.st.selected, a.st.selectedID = -1, ""
			a.st.tracks, a.st.tracksPlaylist = nil, ""
			if len(pl) > 0 {
				action = func() { a.selectPlaylist(0) }
			}
		case len(pl) > 0:
			// First selection of a fresh session: restore the saved playback
			// position when the config holds one for this server/account,
			// otherwise start at the first playlist.
			if ri, ok := a.resumeSelectionLocked(pl); ok {
				action = func() { a.selectPlaylist(ri) }
			} else {
				action = func() { a.selectPlaylist(0) }
			}
		}
		a.mu.Unlock()
		a.invalidate()
		a.log.Debug("playlists loaded", "count", len(pl))
		if action != nil {
			action()
		}
	}()
}

// selectPlaylist loads the tracks of playlist i. The fetch is sequenced, so
// rapidly clicking through playlists leaves only the last selection's tracks.
func (a *App) selectPlaylist(i int) {
	a.mu.Lock()
	client, gen := a.st.client, a.st.gen
	if client == nil || i < 0 || i >= len(a.st.playlists) {
		a.mu.Unlock()
		return
	}
	pl := a.st.playlists[i]
	a.tracksSeq++
	seq := a.tracksSeq
	a.st.selected = i
	a.st.selectedID = pl.ID
	// Drop the previous playlist's tracks immediately: while the new list
	// is loading (or if loading fails) nothing stale may remain visible or
	// playable in the table.
	a.st.tracks = nil
	a.st.tracksPlaylist = ""
	a.st.tracksErr = ""
	a.st.tracksLoading = true
	a.mu.Unlock()
	a.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, requestTimeout)
		defer cancel()
		tr, err := client.Playlist(ctx, pl.ID)
		a.mu.Lock()
		if seq != a.tracksSeq || gen != a.st.gen {
			a.mu.Unlock()
			return
		}
		a.st.tracksLoading = false
		if err != nil {
			a.st.tracksErr = sanitizeErr(err)
			a.mu.Unlock()
			a.invalidate()
			return
		}
		a.st.tracks = tr
		a.st.tracksPlaylist = pl.Name
		a.st.tracksErr = ""
		a.indexTracksLocked(tr)
		a.mu.Unlock()
		a.log.Info("playlist loaded", "playlist", pl.Name, "playlist_id", pl.ID, "tracks", len(tr))
		a.invalidate()
		// The resume playlist's tracks may have just become restorable.
		a.cueResumeTry()
	}()
}

// indexTracksLocked merges a freshly loaded track list into the session's
// track-id → metadata index, which feeds the current track's album art (and
// the transport bar's rating/loved display) and bumps the metadata
// revision, marking a server refetch for in-flight edit rollbacks. The map
// is replaced wholesale so frames never observe an in-place mutation, and
// the merge carries existing entries over — including metadata indexed for
// temporary play-next tracks, which therefore survives playlist refetches.
// Call with a.mu held.
func (a *App) indexTracksLocked(tracks []navidrome.Track) {
	a.mergeTracksLocked(tracks, true)
	a.metaRevision++
}

// indexSessionTracksLocked merges ad-hoc session tracks — search results
// about to play or queued as temporary play-next tracks — into the
// metadata index without bumping the metadata revision: no server refetch
// happened, so an in-flight edit must still be allowed to roll back.
// Entries the session already knows win over the ad-hoc copies: the index
// may hold fresher server-authoritative metadata or an optimistic edit
// that a stale search result must not overwrite. Call with a.mu held.
func (a *App) indexSessionTracksLocked(tracks []navidrome.Track) {
	a.mergeTracksLocked(tracks, false)
}

// mergeTracksLocked rebuilds the metadata index with the given tracks
// merged over the existing entries; overwrite selects whether known
// entries are replaced (a server refetch) or preserved (an ad-hoc insert).
// Call with a.mu held.
func (a *App) mergeTracksLocked(tracks []navidrome.Track, overwrite bool) {
	if len(tracks) == 0 {
		return
	}
	next := make(map[string]navidrome.Track, len(a.metaByID)+len(tracks))
	for id, tr := range a.metaByID {
		next[id] = tr
	}
	for _, tr := range tracks {
		if !overwrite {
			if _, known := next[tr.ID]; known {
				continue
			}
		}
		next[tr.ID] = tr
	}
	a.metaByID = next
}

// playFrom plays the selected playlist from row i: the queue replaces
// whatever the player ran before, and the resume record gains the
// playlist's identity. The handover is dropped when a newer play started,
// the selection changed or the connection was re-established.
func (a *App) playFrom(i int) {
	a.mu.Lock()
	if len(a.st.tracks) == 0 || i < 0 || i >= len(a.st.tracks) {
		a.mu.Unlock()
		return
	}
	tracks := a.st.tracks
	plID := a.st.selectedID // the playlist whose tracks are being queued
	tableSeq, gen := a.tracksSeq, a.st.gen
	a.mu.Unlock()
	a.playTracks(tracks, plID, i, tableSeq, gen)
}

// playTracks resolves the stream URL of every given track (once per track,
// cached) and hands the queue to the player with start index index,
// replacing whatever it ran before. plID is the playlist identity committed
// with the handover for resume recording; "" when the queue has no playlist
// origin (a direct search-result play), which leaves the existing record —
// keyed to its own playlist — alone. tableSeq, when positive, drops the
// handover when the track table changed since the click (the playlist the
// user saw is gone); 0 marks a queue that did not come from the table.
// Resolution is cheap (a local URL build), so resolving all tracks in one
// pass keeps replays instant.
func (a *App) playTracks(tracks []navidrome.Track, plID string, index, tableSeq, expectedGen int) {
	if len(tracks) == 0 || index < 0 || index >= len(tracks) {
		return
	}
	a.mu.Lock()
	if expectedGen != a.st.gen {
		a.mu.Unlock()
		return
	}
	if plID == "" {
		// Ad-hoc metadata belongs to the same session as the displayed
		// result. Commit it only after validating that session under this lock.
		a.indexSessionTracksLocked(tracks)
	}
	gen := a.st.gen
	p, ready := a.st.player, a.st.playerReady
	a.playSeq++
	seq := a.playSeq
	// An explicit play supersedes any pending startup restore: once the
	// user acts, the saved position is moot — a slow-starting player must
	// not let the stale cue fire afterwards and pause over their play.
	a.resumePending = nil
	a.st.resolving = true
	a.st.opErr = ""
	playerErr := a.st.playerErr
	a.mu.Unlock()
	a.invalidate()

	if !ready {
		// mpv never showed up (or the cache dir is unusable). Retry the
		// constructor once per press — the user may have installed it —
		// and explain why nothing will play yet.
		a.mu.Lock()
		if seq == a.playSeq {
			a.st.resolving = false
		}
		retry := !a.ensuring
		a.mu.Unlock()
		if retry {
			a.ensurePlayer()
		}
		if playerErr != "" {
			a.setOpErr(playerErr)
		}
		return
	}

	go func() {
		defer func() {
			a.mu.Lock()
			if seq == a.playSeq {
				a.st.resolving = false
			}
			a.mu.Unlock()
			a.invalidate()
		}()

		a.mu.Lock()
		queue, resErr := a.resolveQueueLocked(a.st.client, tracks)
		a.mu.Unlock()
		if resErr != nil {
			a.setOpErr("stream: " + sanitizeErr(resErr))
			return
		}

		// The handover is serialized against the play-next pump, the cued
		// restore and the media-key restart, and the staleness check is
		// repeated inside the same critical section: a check that passed
		// before the resolving window must not hand a queue over behind a
		// newer programme's back. The state lock is held only for the
		// check and commit, never across the blocking player IPC.
		a.handoverMu.Lock()
		a.mu.Lock()
		stale := seq != a.playSeq ||
			(tableSeq > 0 && tableSeq != a.tracksSeq) ||
			gen != a.st.gen
		if !stale {
			// The handover will go ahead: this queue belongs to this
			// session, so scrobbling may proceed for it, and the resume
			// record gains its playlist identity (if any).
			a.st.playGen = gen
			a.st.playPlaylist = plID
		}
		a.mu.Unlock()
		if stale {
			a.handoverMu.Unlock()
			return
		}
		err := a.playQueue(p, queue, index)
		a.handoverMu.Unlock()
		if err != nil {
			a.log.Warn("play handover failed", "err", sanitizeErr(err))
			a.setOpErr("play: " + sanitizeErr(err))
		}
	}()
}

// resolveQueueLocked maps tracks onto the player queue, reusing cached
// stream URLs and resolving (and caching) the rest. Call with a.mu held;
// StreamURL only builds a URL locally, so no network happens under the lock.
func (a *App) resolveQueueLocked(client *navidrome.Client, tracks []navidrome.Track) ([]player.Track, error) {
	if client == nil {
		return nil, errors.New("not connected")
	}
	queue := make([]player.Track, len(tracks))
	for k, t := range tracks {
		url, ok := a.urlCache[t.ID]
		if !ok {
			u, err := client.StreamURL(t.ID)
			if err != nil {
				return nil, err
			}
			a.urlCache[t.ID] = u
			url = u
		}
		queue[k] = player.Track{
			ID: t.ID, Title: t.Title, Artist: t.Artist,
			Album: t.Album, Duration: t.Duration, URL: url,
		}
	}
	return queue, nil
}

// ensurePlayer creates the mpv player at most once at a time. Failure is
// not fatal: browsing keeps working and the error is shown until the user
// tries again.
func (a *App) ensurePlayer() {
	a.mu.Lock()
	if a.st.playerReady || a.ensuring {
		a.mu.Unlock()
		return
	}
	a.ensuring = true
	vol := a.st.creds.Volume
	a.mu.Unlock()

	go func() {
		opts := player.Options{CacheDir: a.cacheDir, Volume: vol}
		p, err := player.New(a.ctx, opts)
		a.mu.Lock()
		a.ensuring = false
		if a.ctx.Err() != nil {
			// shutdown() already ran and read a.st.player, so this player
			// must never be stored — it would leak, unclosed. Drop it.
			a.mu.Unlock()
			if p != nil {
				if cerr := p.Close(); cerr != nil {
					a.log.Error("closing player after shutdown", "err", cerr)
				}
			}
			return
		}
		if err != nil {
			a.st.playerErr = friendlyPlayerError(err)
			a.mu.Unlock()
			a.log.Error("creating player", "err", err)
			a.invalidate()
			return
		}
		a.st.player = p
		a.st.playerReady = true
		a.st.playerErr = ""
		a.mu.Unlock()
		a.invalidate()
		a.media.Update() // capabilities just changed: the player exists now
		go a.watchPlayer(p)
		// The player may have been the last missing piece of a pending
		// startup restore.
		a.cueResumeTry()
	}()
}

// watchPlayer folds player updates into the UI state. It exits when the
// player closes its updates channel during shutdown.
func (a *App) watchPlayer(p *player.Player) {
	// A fresh player instance starts its PlaySeq from zero, so reset the
	// scrobbler: a sequence number left over from a previous player must
	// never be mistaken for this one's plays.
	a.mu.Lock()
	a.scr = newScrobbler()
	a.plog = playTracker{}
	a.mu.Unlock()
	for range p.Updates() {
		ps := p.Snapshot()
		a.update(func(s *state) { s.ps = ps })
		a.scrobbleTick(ps)
		a.resumeTick(ps)
		a.playlogTick(ps)
		a.applyTitle(ps)
		// Publish status/metadata/capabilities to the desktop (MPRIS).
		a.media.Update()
		a.invalidate()
	}
}

// playerOp runs a transport command (previous/pause/next) off the UI thread.
func (a *App) playerOp(name string, fn func(*player.Player, context.Context) error) {
	a.mu.Lock()
	p, ready := a.st.player, a.st.playerReady
	a.mu.Unlock()
	if !ready {
		a.setOpErr("player is not available")
		return
	}
	a.update(func(s *state) { s.opErr = "" })
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, playerOpTimeout)
		defer cancel()
		if err := fn(p, ctx); err != nil {
			a.setOpErr(name + ": " + sanitizeErr(err))
		}
	}()
}

// applyVolume records a slider change (0..100), schedules the debounced
// mpv update and the debounced config save. Called on the frame goroutine.
func (a *App) applyVolume(v float64) {
	a.mu.Lock()
	a.st.creds.Volume = v
	if a.volumeCmdTimer != nil {
		a.volumeCmdTimer.Stop()
	}
	a.volumeCmdTimer = time.AfterFunc(volumeCmdDelay, a.pushVolume)
	if a.volumeSaveTimer != nil {
		a.volumeSaveTimer.Stop()
	}
	a.volumeSaveTimer = time.AfterFunc(volumeSaveDelay, a.saveConfig)
	a.mu.Unlock()
	a.invalidate()
}

// pushVolume runs on a timer goroutine after the slider settles briefly.
func (a *App) pushVolume() {
	if a.ctx.Err() != nil {
		return
	}
	a.mu.Lock()
	vol, p, ready := a.st.creds.Volume, a.st.player, a.st.playerReady
	a.mu.Unlock()
	if !ready {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, playerOpTimeout)
	defer cancel()
	if err := p.SetVolume(ctx, vol); err != nil {
		a.setOpErr("volume: " + sanitizeErr(err))
	}
}

// saveConfig persists the current settings from a debounce timer goroutine.
// It is a no-op once shutdown has begun — shutdown flushes the config
// itself — so no timer-fired save outlives the window.
func (a *App) saveConfig() {
	if a.ctx.Err() != nil {
		return
	}
	a.saveNow()
}

// saveNow persists the newest settings. Every save funnels through one lock
// and snapshots the state while holding it, so the last save to complete
// always observed the newest credentials and volume: an earlier, slower
// save can never overwrite newer values with a stale snapshot, even though
// config.Save itself replaces the file atomically. Failures are surfaced in
// the transport bar, not just the log.
func (a *App) saveNow() {
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	a.mu.Lock()
	cfg := a.st.creds
	a.mu.Unlock()
	if err := config.Save(a.cfgPath, cfg); err != nil {
		a.log.Error("saving config", "err", err)
		a.setOpErr("could not save settings: " + sanitizeErr(err))
	}
}

// shutdown releases the player and flushes the config exactly once. Pending
// debounce timers are stopped so no save outlives the window with stale data.
func (a *App) shutdown() {
	a.stopOnce.Do(func() {
		a.cancel()
		a.mu.Lock()
		p := a.st.player
		// Fold the player's freshest position into the resume record while
		// it is still alive, so the final flush below persists an
		// up-to-date restore point.
		a.foldFinalResumeLocked(p)
		t1, t2, t3, t4 := a.volumeCmdTimer, a.volumeSaveTimer, a.resumeSaveTimer, a.searchTimer
		a.volumeCmdTimer, a.volumeSaveTimer, a.resumeSaveTimer, a.searchTimer = nil, nil, nil, nil
		searchCancel := a.searchCancel
		a.searchCancel = nil
		a.resumeSavePending = false
		a.mu.Unlock()
		if t1 != nil {
			t1.Stop()
		}
		if t2 != nil {
			t2.Stop()
		}
		if t3 != nil {
			t3.Stop()
		}
		if t4 != nil {
			t4.Stop()
		}
		if searchCancel != nil {
			searchCancel.cancel()
		}
		if p != nil {
			if err := p.Close(); err != nil {
				a.log.Error("closing player", "err", err)
			}
		}
		// Release the MPRIS name last so media keys stop routing here.
		a.media.Close()
		// Final flush. Serialized against any save still in flight, and
		// carrying the newest state by construction (saveNow snapshots
		// under the save lock).
		a.saveNow()
		a.log.Info("app stopped")
	})
}

// setOpErr records a transient error for the transport bar.
func (a *App) setOpErr(msg string) {
	a.update(func(s *state) { s.opErr = msg })
	a.invalidate()
}

func (a *App) update(fn func(s *state)) {
	a.mu.Lock()
	fn(&a.st)
	a.mu.Unlock()
}

func (a *App) invalidate() {
	if a.window != nil {
		a.window.Invalidate()
	}
}

// transportErr picks the message for the transport bar's error line.
func (s *snapshot) transportErr() string {
	if s.opErr != "" {
		return s.opErr
	}
	if s.playerErr != "" {
		return s.playerErr
	}
	return s.ps.Error
}

// nowPlayingID returns the ID of the track the player is on, if any: the
// loaded, paused or loading entry of the effective programme — a temporary
// play-next track when one is current, else the source queue entry at
// Index. A stopped player has no current track.
func nowPlayingID(ps player.State) string {
	t, _, ok := ps.Current()
	if !ok {
		return ""
	}
	return t.ID
}

// currentOrParkedTrack returns the track presentation surfaces show as the
// player's current one: the loaded, paused or loading entry of the
// effective programme (source queue or temporary play-next run), or — only
// while the player is stopped — the interrupted temporary track or the
// parked source entry, so the transport bar and desktop shells keep
// showing the last track after Stop, like every native player. ok is false
// only when the player holds nothing at all.
func currentOrParkedTrack(ps player.State) (player.Track, bool) {
	if t, _, ok := ps.Current(); ok {
		return t, true
	}
	if ps.PlayNextActive && ps.PlayNextPos >= 0 && ps.PlayNextPos < len(ps.PlayNext) {
		return ps.PlayNext[ps.PlayNextPos], true
	}
	if ps.Index >= 0 && ps.Index < len(ps.Queue) {
		return ps.Queue[ps.Index], true
	}
	return player.Track{}, false
}

// progressRatio is the transport bar's 0..1 playback position.
func progressRatio(ps player.State) float32 {
	if ps.Duration <= 0 {
		return 0
	}
	return float32(clamp01(ps.Position / ps.Duration))
}
