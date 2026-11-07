package ui

import (
	"context"
	"errors"
	"image"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"gioui.org/app"
	"gioui.org/io/event"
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
	"chameth.com/gmusic/internal/mix"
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
	// playMix reports that the running queue is the generated mix, so the
	// refill pump may extend it. Committed with the programme handovers,
	// under handoverMu.
	playMix bool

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

	mixSelected    bool // the sidebar's mix row is selected instead of a playlist
	mixWeights     mix.Weights
	librarySongs   int
	librarySeconds int
	libraryLoading bool
	libraryErr     string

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
	tracks           []navidrome.Track // the table's rows: the playlist's, or a live mix's
	mixPlayed        int               // the mix's first mixPlayed rows are its history
	mixCurrent       int               // the mix's current row, -1 if none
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
	mixSelected      bool
	mixWeights       mix.Weights
	librarySongs     int
	librarySeconds   int
	libraryLoading   bool
	libraryErr       string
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
	searchBtn             widget.Clickable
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
	mixRow          widget.Clickable
	mixList         widget.List
	mixSliders      []widget.Float // parallel to the package's mixSliders
	mixConfigBtn    widget.Clickable
	mixConfigList   widget.List
	// mixSliderSpans holds each slider's vertical extent within the mix config
	// list as last laid out, and mixConfigView that list's visible height, so
	// Tab can scroll a slider into view before focusing it.
	mixSliderSpans []image.Point
	mixConfigView  int
	// overlayStop is the open overlay's last focused Tab stop, so Tab carries
	// on from it once scrolling has dropped focus.
	overlayStop event.Tag
	// The modal overlays' shared input areas: the dim backdrop, and a tag that
	// stops pointer events on the panel from reaching whatever lies beneath it.
	overlayBackdrop widget.Clickable
	overlayPanel    struct{ _ byte }
}

// App is the gmusic window. Only the frame goroutine touches widgets;
// background work mutates the mutex-guarded state and invalidates the window.
type App struct {
	log      *slog.Logger
	cfgPath  string
	cacheDir string

	window *app.Window
	// pendingRaise records an activation request (a second launch asking
	// this instance to raise its window) until the window loop applies it
	// (a.mu-guarded).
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
	shown        snapshot // the previous frame's snap, which pointer events landed on
	connectSeq   int
	playlistsSeq int
	tracksSeq    int
	playSeq      int
	ensuring     bool // a player.New attempt is in flight
	ensureWG     sync.WaitGroup
	urlCache     map[string]string
	scr          scrobbler   // play tracking for Navidrome scrobbling (a.mu-guarded)
	plog         playTracker // playback event logging (a.mu-guarded)
	// Session metadata index and cover-art state (a.mu-guarded). metaByID
	// is keyed by track id and only ever replaced wholesale; artCache maps
	// cover ids to decoded, frame-ready images with FIFO eviction.
	metaByID     map[string]navidrome.Track
	metaRevision uint64 // increments whenever a refetch may replace an edited field
	artCache     map[string]paint.ImageOp
	artOrder     []string
	artSeq       int
	artInflight  string
	artFailAfter map[string]time.Time
	editSeq      map[editKey]int // optimistic token per track/field
	editInFlight map[editKey]int // requests awaiting the server's answer
	// scanEdits collects the fields with an edit in flight at any point since
	// the running library scan began, whose response may predate the edit. Nil
	// between scans.
	scanEdits map[editKey]bool

	// playQueue hands a resolved queue to the player under the play timeout.
	// New installs the real player.Play call, and tests replace it so
	// handovers can be observed without spawning mpv.
	playQueue func(p *player.Player, queue []player.Track, index int) error

	// restartProgramme is the media-key restart of a stopped programme
	// (player.Restart). Same seam pattern as playQueue.
	restartProgramme func(p *player.Player) error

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
	mixConfigOpen  bool           // the mix config overlay is up over the browser
	searchSeq      int            // only the newest query stores results
	searchTimer    *time.Timer    // pending debounced dispatch
	searchCancel   *searchRequest // in-flight request's cancellation handle
	searchDebounce time.Duration
	windowTitle    string // the title the window should show

	// shownTitle is the title last handed to the window. Only the window loop
	// touches it.
	shownTitle string
	// setWindowTitle and raiseWindow are the window loop's calls into Gio. New
	// installs the real ones; tests replace them, as they have no window.
	setWindowTitle func(string)
	raiseWindow    func()

	// transportPlayPause is the transport's play/pause action. New installs
	// the real one; the button and the Space shortcut go through it, and
	// tests replace it so dispatch is observable without spawning mpv.
	transportPlayPause func()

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

	// Mix generation (a.mu-guarded). mixGen is per session, nil before the
	// first connect. mixRegen asks the pump to replace the generated tail
	// (weights changed), mixHeard counts the programme's play-next tracks the
	// tail has already followed, and mixDry parks the pump while the weights
	// exclude every track. libraryInterval and libraryRetry are shrunk by tests.
	mixGen          *mix.Generator
	mixRegen        bool
	mixHeard        int
	mixDry          bool
	mixWeightTimer  *time.Timer
	libraryCancel   context.CancelFunc
	libraryInterval time.Duration
	libraryRetry    time.Duration
	// mixCh wakes the refill pump; the seams let tests observe it without
	// spawning mpv.
	mixCh       chan struct{}
	mixSnapshot func(p *player.Player) player.State
	mixExtend   func(p *player.Player, from int, tracks []player.Track) error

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

	// MPRIS media keys; inert without a session bus and in tests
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
		editInFlight:   make(map[editKey]int),
		artCache:       make(map[string]paint.ImageOp),
		artFailAfter:   make(map[string]time.Time),
		theme:          newTheme(defaultColors()),
		cols:           defaultColors(),
		lastSelected:   -1,
		scr:            newScrobbler(),
		searchDebounce: searchDebounceDelay,
		pnCh:           make(chan pnAppend, pnAppendQueue),
		mixCh:          make(chan struct{}, 1),

		libraryInterval: libraryRefreshInterval,
		libraryRetry:    libraryRetryInterval,
		mixSnapshot:     (*player.Player).Snapshot,
	}
	a.st.creds = cfg
	a.st.mixWeights = mix.DefaultWeights()
	if cfg.Mix != nil {
		a.st.mixWeights = *cfg.Mix
	}
	a.w.mixList.Axis = layout.Vertical
	a.w.mixConfigList.Axis = layout.Vertical
	a.w.mixSliders = make([]widget.Float, len(mixSliders))
	a.w.mixSliderSpans = make([]image.Point, len(mixSliders))
	for i, s := range mixSliders {
		a.w.mixSliders[i].Value = weightToSlider(*s.field(&a.st.mixWeights))
	}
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
	a.transportPlayPause = func() {
		a.playPause(a.playerOp)
	}
	a.windowTitle = windowTitleDefault
	a.shownTitle = windowTitleDefault
	a.setWindowTitle = func(title string) {
		a.window.Option(app.Title(title))
	}
	a.raiseWindow = func() {
		a.window.Perform(system.ActionRaise)
	}
	a.playQueue = func(p *player.Player, queue []player.Track, index int) error {
		ctx, cancel := context.WithTimeout(a.ctx, playTimeout)
		defer cancel()
		return p.Play(ctx, queue, index)
	}
	a.restartProgramme = func(p *player.Player) error {
		ctx, cancel := context.WithTimeout(a.ctx, playTimeout)
		defer cancel()
		return p.Restart(ctx)
	}
	a.playNextHandover = func(p *player.Player, tracks []player.Track) error {
		ctx, cancel := context.WithTimeout(a.ctx, playerOpTimeout)
		defer cancel()
		return p.PlayNext(ctx, tracks)
	}
	// One pump goroutine serializes play-next appends so rapid queue
	// actions reach the player in click order.
	go a.pumpPlayNext()
	a.mixExtend = func(p *player.Player, from int, tracks []player.Track) error {
		ctx, cancel := context.WithTimeout(a.ctx, playerOpTimeout)
		defer cancel()
		return p.Extend(ctx, from, tracks)
	}
	go a.pumpMix()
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

// Raise asks the window to come to the foreground, at the window loop's next
// event. Safe from any goroutine. Wayland shells may ignore the request.
func (a *App) Raise() {
	a.mu.Lock()
	a.pendingRaise = true
	w := a.window
	a.mu.Unlock()
	if w != nil {
		w.Invalidate()
	}
}

// Run opens the window and serves it until it closes. app.Main must run on
// the process' main thread; the window loop itself runs on this goroutine.
func (a *App) Run() {
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, shutdownSignals(signal.Ignored)...)
	go a.exitOnSignal(sigs, os.Exit)
	go func() {
		w := &app.Window{}
		w.Option(
			app.Size(unit.Dp(windowWidthDp), unit.Dp(windowHeightDp)),
			app.Title(windowTitleDefault),
		)
		// Publish the window under the lock so Raise (called from other
		// goroutines) can never race this write.
		a.mu.Lock()
		a.window = w
		a.mu.Unlock()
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

// shutdownSignals lists the signals to shut down on. SIGHUP is left out when
// already ignored, because notifying for it would undo nohup.
func shutdownSignals(ignored func(os.Signal) bool) []os.Signal {
	sigs := []os.Signal{syscall.SIGTERM, syscall.SIGINT}
	if !ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	return sigs
}

// exitOnSignal shuts down on the first signal and gives up on the second. It
// bypasses the window, which may not exist yet and whose event loop may never
// see another event, since shutdown needs none of it.
func (a *App) exitOnSignal(sigs <-chan os.Signal, exit func(code int)) {
	sig := <-sigs
	a.log.Info("shutting down", "signal", sig.String())
	go func() {
		a.shutdown()
		exit(0)
	}()
	sig = <-sigs
	a.log.Warn("exiting without finishing shutdown", "signal", sig.String())
	exit(1)
}

func (a *App) loop() error {
	var ops op.Ops
	for {
		if done, err := a.handleWindowEvent(a.window.Event(), &ops); done {
			return err
		}
	}
}

func (a *App) handleWindowEvent(e event.Event, ops *op.Ops) (done bool, err error) {
	if e, ok := e.(app.DestroyEvent); ok {
		return true, e.Err
	}
	// Not just on frames: Invalidate only promises an inactive window an
	// unspecified event, and a hidden window is the one whose title still
	// shows in a task bar.
	a.syncWindow()
	if e, ok := e.(app.FrameEvent); ok {
		gtx := app.NewContext(ops, e)
		a.frame(gtx)
		e.Frame(gtx.Ops)
	}
	return false, nil
}

// syncWindow applies requests made by other goroutines. Gio documents only
// Invalidate as safe for concurrent use; on X11 and Wayland, Option and Perform
// run on the calling goroutine and touch state the event loop owns.
func (a *App) syncWindow() {
	a.mu.Lock()
	title := a.windowTitle
	raise := a.pendingRaise
	a.pendingRaise = false
	a.mu.Unlock()
	if title != a.shownTitle {
		a.shownTitle = title
		a.setWindowTitle(title)
	}
	if raise {
		a.raiseWindow()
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
	tracks, mixPlayed, mixCurrent := a.st.tracks, 0, -1
	// Only for a live mix: otherwise ps describes another programme, or one being
	// replaced.
	if a.st.mixSelected && a.st.playMix && a.st.playGen == a.st.gen && !a.st.resolving {
		tracks, mixPlayed, mixCurrent = a.mixRowsLocked()
	}
	a.shown = a.snap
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
		tracks:           tracks,
		mixPlayed:        mixPlayed,
		mixCurrent:       mixCurrent,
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
		mixSelected:      a.st.mixSelected,
		mixWeights:       a.st.mixWeights,
		librarySongs:     a.st.librarySongs,
		librarySeconds:   a.st.librarySeconds,
		libraryLoading:   a.st.libraryLoading,
		libraryErr:       a.st.libraryErr,
	}
}

func (a *App) handleEvents(gtx layout.Context) {
	a.handleEscapeKey(gtx)
	// Ctrl+K, Ctrl+F and / open the search overlay over the online browser
	// and focus its text field.
	a.handleSearchKeys(gtx)
	// Space toggles transport play/pause unless text is being entered or
	// the connection form covers the app.
	a.handleSpaceKey(gtx)
	a.handleFormEditors(gtx)
	a.handleSearchEvents(gtx)
	a.handleButtons(gtx)
	a.handleEditButtons(gtx)
	a.handleBrowserEvents(gtx)
	a.dropStaleOverlays()
	a.handleOverlayFocus(gtx)
}

// handleEscapeKey closes whichever overlay is up, else the settings form
// (abandoning any reconnect it started).
func (a *App) handleEscapeKey(gtx layout.Context) {
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			return
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			if a.overlayOpen() {
				a.closeOverlay()
			} else {
				a.closeSettings()
			}
		}
	}
}

func (a *App) overlayOpen() bool {
	return a.searchOpen || a.mixConfigOpen
}

func (a *App) closeOverlay() {
	a.closeSearch()
	a.mixConfigOpen = false
}

// handleOverlayFocus cycles Tab within an open overlay's panel, as Gio's own
// traversal would reach the browser beneath, and drops focus outside it. Gio
// also drops focus from a widget a frame doesn't lay out, such as a row
// scrolled away, so Tab then carries on from the last stop the panel focused.
func (a *App) handleOverlayFocus(gtx layout.Context) {
	if !a.overlayOpen() {
		a.w.overlayStop = nil
		return
	}
	stops := a.overlayTabStops()
	cur := slices.IndexFunc(stops, gtx.Focused)
	if cur < 0 {
		gtx.Execute(key.FocusCmd{})
		cur = slices.Index(stops, a.w.overlayStop)
	}
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameTab, Optional: key.ModShift})
		if !ok {
			break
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
		a.revealOverlayStop(stops[cur])
		gtx.Execute(key.FocusCmd{Tag: stops[cur]})
	}
	if cur >= 0 {
		a.w.overlayStop = stops[cur]
	}
}

// revealOverlayStop scrolls the open panel so the widget holding tag is fully
// on screen: Gio drops focus from a widget the frame doesn't lay out.
func (a *App) revealOverlayStop(tag event.Tag) {
	if i := slices.Index(a.mixSliderTags(), tag); i >= 0 {
		a.revealMixSlider(i)
		return
	}
	a.revealSearchStop(tag)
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

// revealSearchStop scrolls the search results so the row holding tag is
// fully on screen.
func (a *App) revealSearchStop(tag event.Tag) {
	row := -1
	for i := range a.w.searchPlayBtns {
		if tag == &a.w.searchPlayBtns[i] || tag == &a.w.searchQueueBtns[i] {
			row = i
			break
		}
	}
	pos := &a.w.searchList.Position
	if row < 0 || pos.Count == 0 {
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
	case row < firstFull:
		pos.First, pos.Offset = row, 0
	case row > lastFull:
		// Rows share a height, so this lines the row up with the bottom edge.
		pos.First += row - (pos.First + pos.Count - 1)
		pos.Offset -= min(pos.OffsetLast, 0)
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

// dropStaleOverlays closes an overlay once what it was opened over has gone,
// so it doesn't reappear when the settings form is dismissed.
func (a *App) dropStaleOverlays() {
	if a.showForm() {
		a.closeOverlay()
	} else if !a.snap.mixSelected {
		a.mixConfigOpen = false
	}
}

func (a *App) handleFormEditors(gtx layout.Context) {
	for _, ed := range []*widget.Editor{&a.w.urlEd, &a.w.userEd, &a.w.passEd} {
		for {
			ev, ok := ed.Update(gtx)
			if !ok {
				break
			}
			if _, isSubmit := ev.(widget.SubmitEvent); isSubmit {
				a.submitConnect()
			}
		}
	}
}

// handleSearchEvents handles the search overlay: typing (re)arms the
// debounced query, Enter dispatches immediately, and each result row's
// buttons play or queue that track.
func (a *App) handleSearchEvents(gtx layout.Context) {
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
}

func (a *App) handleButtons(gtx layout.Context) {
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

	for a.w.searchBtn.Clicked(gtx) {
		a.openSearch(gtx)
	}
	for a.w.mixConfigBtn.Clicked(gtx) {
		a.openMixConfig()
	}
	for a.w.overlayBackdrop.Clicked(gtx) {
		a.closeOverlay()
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
		a.transportPlayPause()
	}
	for a.w.nextBtn.Clicked(gtx) {
		a.playerOp("next", (*player.Player).Next)
	}
}

// handleEditButtons handles the transport bar's metadata controls: the heart
// toggles loved; clicking a star sets that rating, or clears it when it
// matches the current rating.
func (a *App) handleEditButtons(gtx layout.Context) {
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
}

func (a *App) handleBrowserEvents(gtx layout.Context) {
	a.ensureRowWidgets()
	for a.w.mixRow.Clicked(gtx) {
		a.selectMix()
	}
	for i := range a.w.mixSliders {
		a.handleMixSlider(gtx, i)
	}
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
		gen := a.st.gen
		a.mu.Unlock()
		a.invalidate()

		a.log.Info("connected to server", "server", hostForLog(serverURL))
		a.saveConfig()
		a.fetchPlaylists()
		a.startLibraryRefresh(cl, gen)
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
	a.st.playMix = false
	if a.libraryCancel != nil {
		a.libraryCancel()
		a.libraryCancel = nil
	}
	a.mixGen = mix.NewGenerator(rand.Uint64, time.Now)
	a.mixRegen, a.mixDry, a.mixHeard = false, false, 0
	a.st.mixSelected = false
	a.st.librarySongs, a.st.librarySeconds = 0, 0
	a.st.libraryLoading = false
	a.st.libraryErr = ""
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
		case a.st.mixSelected:
			// The mix doesn't come from the list that was just refreshed.
		case a.restoreMixSelectionLocked():
			// First selection of a session whose mix was playing at shutdown.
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
	a.st.mixSelected = false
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

// indexTracksLocked merges server-fetched tracks into the metadata index and
// bumps the revision, so in-flight edits know not to roll back over them.
func (a *App) indexTracksLocked(tracks []navidrome.Track) {
	a.mergeTracksLocked(tracks, true)
	a.metaRevision++
}

// indexSessionTracksLocked adds ad-hoc tracks without replacing known ones or
// bumping the revision.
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
	maps.Copy(next, a.metaByID)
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
	if a.st.mixSelected {
		a.mu.Unlock()
		a.startMix()
		return
	}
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

// playTracks replaces the programme; plID "" records no resume playlist, and a
// positive tableSeq drops the handover if the track table has since changed.
func (a *App) playTracks(tracks []navidrome.Track, plID string, index, tableSeq, expectedGen int) {
	a.handOverQueue(tracks, plID, false, index, tableSeq, expectedGen)
}

// handOverQueue is playTracks for any programme: isMix marks the queue as the
// generated mix, which the refill pump then keeps extending.
func (a *App) handOverQueue(tracks []navidrome.Track, plID string, isMix bool, index, tableSeq, expectedGen int) {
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
			a.st.playMix = isMix
			a.mixHeard = 0
		}
		a.mu.Unlock()
		if stale {
			a.handoverMu.Unlock()
			return
		}
		err := a.playQueue(p, queue, index)
		if err != nil {
			a.update(func(s *state) { s.playMix = false })
		}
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
	if a.st.playerReady || a.ensuring || a.ctx.Err() != nil {
		a.mu.Unlock()
		return
	}
	a.ensuring = true
	a.ensureWG.Add(1)
	vol := a.st.creds.Volume
	a.mu.Unlock()

	go func() {
		defer a.ensureWG.Done()
		p, err := player.New(a.ctx, player.Options{CacheDir: a.cacheDir, Volume: vol})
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
		a.mixTick(ps)
		a.playlogTick(ps)
		a.recordTitle(ps)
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

// saveConfig is saveNow for timers: a no-op once shutdown has begun.
func (a *App) saveConfig() {
	if a.ctx.Err() != nil {
		return
	}
	a.saveNow()
}

// saveNow persists the newest settings. Saves are serialized and snapshot the
// state under saveMu, so a slower save never overwrites newer values.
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
	a.stopOnce.Do(a.teardown)
}

func (a *App) teardown() {
	a.cancel()
	a.mu.Lock()
	p := a.st.player
	// Fold the player's freshest position into the resume record while
	// it is still alive, so the final flush below persists an
	// up-to-date restore point.
	a.foldFinalResumeLocked(p)
	t1, t2, t3, t4, t5 := a.volumeCmdTimer, a.volumeSaveTimer, a.resumeSaveTimer, a.searchTimer, a.mixWeightTimer
	a.volumeCmdTimer, a.volumeSaveTimer, a.resumeSaveTimer, a.searchTimer, a.mixWeightTimer = nil, nil, nil, nil, nil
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
	if t5 != nil {
		t5.Stop()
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
	// Final flush, serialized against any save still in flight.
	a.saveNow()
	// A player still starting is closed by its own goroutine; give it the
	// chance to before the process exits.
	a.ensureWG.Wait()
	a.log.Info("app stopped")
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

// nowPlayingID returns the ID of the player's current track, or "" when
// stopped.
func nowPlayingID(ps player.State) string {
	t, _, ok := ps.Current()
	if !ok {
		return ""
	}
	return t.ID
}

// currentOrParkedTrack returns the player's current track or, while stopped,
// the interrupted play-next track or parked source entry, so the last track
// stays on show after Stop.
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
