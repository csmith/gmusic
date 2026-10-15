// Package player provides audio playback for the gmusic MVP by driving an
// mpv subprocess over its JSON IPC unix socket, combined with a hybrid disk
// prefetch cache: the current track streams straight from its source URL
// and, once mpv has buffered it, the next two queue tracks download one at a
// time to a size-bounded local cache in the background; track transitions
// then prefer the cached file.
//
// # Public API (fixed contract for the future GUI)
//
//	type Track   struct{ ID, Title, Artist, Album string; Duration int; URL string }
//	type State   struct{ Queue []Track; Index int; Playing, Paused, Loading bool;
//	                     Position, Duration, Volume float64; Error string;
//	                     PlaySeq uint64 }
//	type Options struct{ CacheDir, MPVPath string; Volume float64 }
//
//	New(ctx, Options) (*Player, error)
//	(*Player) Play(ctx, []Track, int) error // replace queue, start at index
//	(*Player) Cue(ctx, []Track, int, float64) error // replace queue, load index paused, seek to seconds
//	(*Player) PlayNext(ctx, []Track) error  // queue temporary tracks to play before the source resumes
//	(*Player) Pause(ctx) error              // toggle pause
//	(*Player) SetPaused(ctx, bool) error    // set pause to a definite value
//	(*Player) Stop(ctx) error               // halt playback, keep the queue
//	(*Player) Next(ctx) error
//	(*Player) Previous(ctx) error           // back one track, or restart current
//	(*Player) SetVolume(ctx, float64) error // clamped to [0, 100]
//	(*Player) Snapshot() State
//	(*Player) Updates() <-chan struct{}     // coalesced change notifications
//	(*Player) Close() error
//
// # State semantics
//
//   - Loading: true from Play/track transition until mpv reports the file
//     loaded; the GUI should show a spinner.
//   - Playing: true from file-loaded until the track ends or is replaced;
//     Playing stays true while Paused. False when idle (end of queue).
//   - Position/Duration: seconds within the current track; 0 when idle.
//   - Volume: 0-100, as reported by mpv.
//   - Error: sanitized description of the last playback failure — never a
//     URL, token, credential or known client-local path; cleared on the next successful
//     load. When a server answers a track URL with a Subsonic JSON failure
//     envelope (e.g. the file is missing server-side), the sanitized inner
//     server error is shown instead of mpv's generic decode failure. Server-side
//     paths are retained to explain missing-file failures.
//     Prefetch failures are intentionally not surfaced there.
//   - PlaySeq: bumped once per file load the player actually starts (a play
//     occurrence). It never changes on seeks, pauses or repeated snapshots,
//     so consumers can treat any change as a coalescing-proof signal that
//     a genuine new play began. A load that fails before starting never
//     announces a new sequence. A Cue'd restore load counts as a play
//     occurrence, but the file comes up paused and earns no announcement
//     or listening time until it is actually resumed.
//
// # Play-Next queue (temporary arbitrary tracks)
//
// PlayNext appends tracks to a temporary FIFO queue that plays before the
// source queue resumes — the classic "play this next" without disturbing
// the playlist. The run is engine state only: it is never persisted and
// never mutates State.Queue.
//
//   - State.Queue always stays the source queue (what Play/Cue installed);
//   - State.Index is the source cursor: the Queue entry that is loaded while
//     no Play-Next track is current, and otherwise the Queue entry the
//     source resumes at when the run drains. At a run entered from the last
//     source track (or with no source at all) the cursor rests at
//     Index == len(Queue) and the run drains to idle;
//   - while a Play-Next track is loaded, State.PlayNextActive is true and
//     the current track is State.PlayNext[State.PlayNextPos] — NOT
//     Queue[Index]. Consumers must read the current track through
//     State.Current, which mirrors the classical Queue[Index] lookup and
//     extends it to temporary tracks. In particular position persistence
//     (resume) must be suspended while a temporary track is current:
//     Queue[Index] is not loaded then, and Index is not a playlist row that
//     has started playing. Scrobbling treats temporary tracks as ordinary
//     plays (their IDs are ordinary server track IDs);
//   - the run advances on natural end-of-file and on Next: after the last
//     temporary track the source resumes at Queue[Index], or, when the
//     source is exhausted or empty, the player stops into idle exactly
//     like end-of-queue — a still-playing last temporary track is really
//     stopped (stop IPC, like Stop), never left playing without current
//     track metadata;
//   - Next on a run stopped mid-track (Stop keeps it) restarts the
//     interrupted track — the one PlayNextPending still reports — instead
//     of advancing to its successor, so Next and the pending list always
//     agree on what plays next;
//   - Previous walks back through the run (PlayNextPos decreases), then
//     returns to Queue[Index-1] — the source track the run displaced. The
//     run stays armed while the source plays and resumes at its cursor on
//     the next natural end-of-file or Next. At the run's start with no
//     earlier source track (cursor at 0, or no source queue) Previous
//     restarts the current temporary track;
//   - an armed run with nothing loaded (idle or stopped player) starts on
//     the next Next or natural end-of-file; with an empty or ended source
//     queue it is the whole remaining programme and drains to idle;
//   - Play and Cue replace the whole programme — source queue, cursor and
//     any pending run — so a stale temporary track can never follow a new
//     queue. Stop keeps everything, like the source queue;
//   - prefetch follows the effective play order: the run's upcoming tracks
//     first, then the source around the cursor.
//
// # Prefetch priority
//
// The playing track always has the link to itself: while a remote stream is
// still filling mpv's demuxer cache, no prefetch runs (an in-flight one is
// cancelled by the load). Prefetching starts once mpv reports the demuxer
// idle (the file is fully buffered, or the readahead target is reached), and
// downloads the upcoming tracks sequentially rather than in parallel, so on
// a constrained link background downloads never starve playback.
//
// # Concurrency and responsiveness
//
// All mutating methods take a context and are bounded by it: the request is
// serialized onto a single engine goroutine, so a slow mpv round-trip never
// blocks the GUI for longer than the caller's context allows (returns
// context.DeadlineExceeded; the action still applies once issued). Snapshot
// and Updates are wait-free. Updates delivers coalesced change tokens
// (capacity 1): after each token, re-read Snapshot. The channel is closed
// when Close completes.
//
// # Robustness
//
// Only end-file events with reason "eof" advance the queue; stop/redirect/
// error reasons and replacement loads never skip tracks. EOF during an
// in-flight command is deferred, so a natural end and a user Next can never
// double-advance. Every IPC request carries a request_id; replies are
// correlated and stale replies dropped. All player-issued errors are
// sanitized (URLs, credentials and known client-local paths redacted) before they are
// stored or returned. Subsonic JSON failure envelopes returned instead of
// audio are detected: the prefetcher refuses to cache them, and when a
// direct stream fails the player probes the URL once (byte- and time-
// bounded, cancelled by shutdown or any newer load) to show the server's
// own sanitized error message in State.Error — streaming startup itself is
// never delayed. ReplayGain track tags are honoured when present; files
// without tags play at unity gain (0 dB fallback), and mpv prevents
// clipping by lowering the gain instead of distorting. Close terminates
// mpv gracefully (SIGTERM → SIGKILL),
// cancels prefetches and removes temporary state. A crashed mpv surfaces as
// a sanitized State.Error; there is no auto-restart (MVP caveat).
//
// Linux only (unix socket IPC). Requires the mpv executable at runtime.
package player

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ErrClosed is returned by methods called after Close.
var ErrClosed = errors.New("player: closed")

// Track is one playable queue entry.
type Track struct {
	ID       string
	Title    string
	Artist   string
	Album    string
	Duration int // seconds, metadata only (mpv reports the real one)
	URL      string
}

// State is a point-in-time snapshot of the player.
type State struct {
	Queue    []Track
	Index    int
	Playing  bool
	Paused   bool
	Loading  bool
	Position float64
	Duration float64
	Volume   float64
	Error    string

	// PlayNext is the temporary play-next run in play order: the tracks
	// queued via Player.PlayNext that play before the source queue resumes
	// at Index. Entries before PlayNextPos have already played (that history
	// is what Previous walks back through); the strictly pending tracks are
	// PlayNextPending. The run is never persisted and never mutates Queue.
	PlayNext []Track
	// PlayNextPos is the position of the run's current track within
	// PlayNext; -1 when no run exists.
	PlayNextPos int
	// PlayNextActive reports that the loaded, paused or loading track is the
	// temporary Play-Next track at PlayNext[PlayNextPos] rather than
	// Queue[Index]. It deliberately stays true while the player is stopped
	// mid-run; the current-track helpers gate on Playing/Paused/Loading,
	// where "current" is meaningful at all.
	PlayNextActive bool

	// PlaySeq identifies the current play occurrence. The player bumps it
	// once for every file load it actually starts — a Play handover, Next,
	// Previous (including a restart of the first track) and natural
	// end-of-file advance. Seeks, pauses and repeated snapshots never
	// touch it, so any change is proof a new play began, even when a
	// consumer coalesces snapshots and misses the loading window.
	PlaySeq uint64
}

// Current returns the track the player is positioned on — the loaded,
// paused or loading one — and whether any track is current at all. A
// temporary Play-Next track is returned (with temp true) whenever one is
// current; otherwise the source queue entry at Index is. This is the
// supported replacement for the raw Queue[Index] lookup, which misses
// temporary tracks entirely. ok mirrors the classic gate: a track counts as
// current only while it is playing, paused or loading.
func (s State) Current() (t Track, temp bool, ok bool) {
	if t, temp := s.PlayNextCurrent(); temp {
		return t, true, true
	}
	if s.Index < 0 || s.Index >= len(s.Queue) {
		return Track{}, false, false
	}
	if !(s.Playing || s.Paused || s.Loading) {
		return Track{}, false, false
	}
	return s.Queue[s.Index], false, true
}

// PlayNextCurrent returns the temporary Play-Next track the player is
// positioned on, if one is current: loaded, paused or loading. temp is
// false when the current track (if any) belongs to the source queue, when
// the player is stopped or idle, or when no run exists.
func (s State) PlayNextCurrent() (t Track, temp bool) {
	if !s.PlayNextActive || s.PlayNextPos < 0 || s.PlayNextPos >= len(s.PlayNext) {
		return Track{}, false
	}
	if !(s.Playing || s.Paused || s.Loading) {
		return Track{}, false
	}
	return s.PlayNext[s.PlayNextPos], true
}

// PlayNextPending returns the queued Play-Next tracks that have not yet
// played, in play order: after the current track while a Play-Next track is
// loaded (or paused/loading), otherwise from the run's cursor — which also
// covers a run stopped mid-track, whose interrupted track is still to come.
func (s State) PlayNextPending() []Track {
	if s.PlayNextPos < 0 || s.PlayNextPos >= len(s.PlayNext) {
		return nil
	}
	from := s.PlayNextPos
	if s.PlayNextActive && (s.Playing || s.Paused || s.Loading) {
		from = s.PlayNextPos + 1
	}
	if from >= len(s.PlayNext) {
		return nil
	}
	return s.PlayNext[from:]
}

// HasNext reports whether a Next command has somewhere to go: a Play-Next
// track still to come, or a source track beyond the cursor (which a drained
// run or a plain Next would play).
func (s State) HasNext() bool {
	if len(s.PlayNextPending()) > 0 {
		return true
	}
	if s.PlayNextActive {
		return s.Index >= 0 && s.Index < len(s.Queue)
	}
	return s.Index+1 >= 0 && s.Index+1 < len(s.Queue)
}

// Options configures New. Zero values select defaults: CacheDir falls back
// to os.UserCacheDir()/gmusic/audio and MPVPath to "mpv" (resolved via
// $PATH). Volume is clamped to [0, 100] exactly like SetVolume: 0 means
// muted and survives restarts. Callers wanting a non-zero default must pass
// one (the config layer supplies an explicit default of 70).
type Options struct {
	CacheDir string
	MPVPath  string
	Volume   float64
}

// Player plays a queue of remote audio tracks through an mpv subprocess with
// hybrid disk prefetch. Create with New; safe for concurrent use.
type Player struct {
	mpvPath  string
	cache    *audioCache
	dl       *downloader
	sanitize func(string) string

	// lifecycle
	closedCtx    context.Context
	closedCancel context.CancelFunc
	closeOnce    sync.Once
	closeErr     error
	done         chan struct{} // closed when the engine goroutine exits

	// injection seams (defaults wired in newPlayer)
	startProc procStarter
	dialIPC   func(ctx context.Context, socket string) (ipcConn, error)
	extraArgs []string

	// ipc / engine plumbing
	conn        ipcConn
	proc        mpvProcess
	socketPath  string
	cleanupDirs []string
	events      chan event
	updates     chan struct{}
	pending     map[uint64]chan ipcMsg
	reqID       uint64
	deferred    []event // events parked while a command round-trip is in flight

	// st guards the published state; engine goroutine writes, Snapshot reads.
	mu sync.RWMutex
	st State

	// prefetchWG tracks background download goroutines so Close can join
	// them. Add happens only on the engine goroutine (which is also the only
	// Wait caller), so Add can never race Wait.
	prefetchWG sync.WaitGroup

	// engine-only fields (no lock; single engine goroutine, plus the New
	// goroutine before run starts).
	gen            int // prefetch generation; increments on every queue change
	prefetchCancel context.CancelFunc
	loadPending    bool // a loadfile has been sent and not landed yet
	// prefetchHeld defers prefetching while the remote stream the latest
	// load started is still buffering; prefetchArmed records that mpv has
	// begun that load (start-file or file-loaded), so a demuxer-idle report
	// left over from the previous file cannot release the hold.
	prefetchHeld  bool
	prefetchArmed bool
	eofConsumed   bool   // current file already produced its one natural EOF
	tune          tuning // immutable after New

	// stream-failure diagnosis (engine goroutine only): curRemote is the
	// remote URL mpv was last told to stream (empty when a cached file was
	// used), loadSeq counts load attempts and guards probe results against
	// newer loads, probeCancel aborts an in-flight diagnosis probe. Anything
	// that stops or replaces playback without a loadCurrent (a future
	// queue-retaining Stop) must invalidate the probe: cancelProbe() plus a
	// loadSeq++ on the engine goroutine; end-file "stop" events cancel it
	// defensively already.
	curRemote   string
	loadSeq     int
	probeCancel context.CancelFunc

	// pendingSeek is the cued restore position (Cue) awaiting the load it
	// belongs to; -1 when no cued seek is armed. Set only after loadfile is
	// accepted, consumed by the file-loaded event, and cleared by any newer
	// loadCurrent so a replacement load can never inherit it. Engine
	// goroutine only.
	pendingSeek float64

	// Play-Next run (engine goroutine only). pnRun holds the queued tracks
	// in play order and never mutates in place once published; pnPos is the
	// cursor of the run's current track within pnRun (the entry the run
	// resumes at when inactive) and pnActive reports that pnRun[pnPos] is
	// the file mpv last loaded, rather than a Queue entry. pnPos is always
	// within pnRun while the run exists and is -1 exactly when it does not.
	pnRun    []Track
	pnPos    int
	pnActive bool
}

// tuning holds internal bounds; tests shrink them to keep tests fast.
type tuning struct {
	prefetchAhead        int
	maxFileBytes         int64
	maxCacheBytes        int64
	dlTimeout            time.Duration
	dlAttempts           int
	dlBackoff            time.Duration
	dlBackoffMax         time.Duration
	demuxerMax           string
	demuxerMaxBack       string
	demuxerReadaheadSecs string
	cacheSecs            string
	cmdTimeout           time.Duration
	initTimeout          time.Duration
	dialTimeout          time.Duration
	probeTimeout         time.Duration // stream-failure diagnosis probe
}

func defaultTuning() tuning {
	return tuning{
		prefetchAhead:        2, // next TWO queue tracks
		maxFileBytes:         96 << 20,
		maxCacheBytes:        512 << 20,
		dlTimeout:            10 * time.Minute,
		dlAttempts:           4,
		dlBackoff:            750 * time.Millisecond,
		dlBackoffMax:         10 * time.Second,
		demuxerMax:           demuxerMaxBytesDefault,
		demuxerMaxBack:       demuxerMaxBackBytesDefault,
		demuxerReadaheadSecs: demuxerReadaheadSecsDefault,
		cacheSecs:            cacheSecsDefault,
		cmdTimeout:           5 * time.Second,
		initTimeout:          5 * time.Second,
		dialTimeout:          8 * time.Second,
		probeTimeout:         10 * time.Second,
	}
}

func (t tuning) withDefaults() tuning {
	d := defaultTuning()
	if t.prefetchAhead <= 0 {
		t.prefetchAhead = d.prefetchAhead
	}
	if t.maxFileBytes <= 0 {
		t.maxFileBytes = d.maxFileBytes
	}
	if t.maxCacheBytes <= 0 {
		t.maxCacheBytes = d.maxCacheBytes
	}
	if t.dlTimeout <= 0 {
		t.dlTimeout = d.dlTimeout
	}
	if t.dlAttempts <= 0 {
		t.dlAttempts = d.dlAttempts
	}
	if t.dlBackoff <= 0 {
		t.dlBackoff = d.dlBackoff
	}
	if t.dlBackoffMax <= 0 {
		t.dlBackoffMax = d.dlBackoffMax
	}
	if t.demuxerMax == "" {
		t.demuxerMax = d.demuxerMax
	}
	if t.demuxerMaxBack == "" {
		t.demuxerMaxBack = d.demuxerMaxBack
	}
	if t.demuxerReadaheadSecs == "" {
		t.demuxerReadaheadSecs = d.demuxerReadaheadSecs
	}
	if t.cacheSecs == "" {
		t.cacheSecs = d.cacheSecs
	}
	if t.cmdTimeout <= 0 {
		t.cmdTimeout = d.cmdTimeout
	}
	if t.initTimeout <= 0 {
		t.initTimeout = d.initTimeout
	}
	if t.dialTimeout <= 0 {
		t.dialTimeout = d.dialTimeout
	}
	if t.probeTimeout <= 0 {
		t.probeTimeout = d.probeTimeout
	}
	return t
}

// seams carries the injection points used by tests. Zero fields select the
// production implementations.
type seams struct {
	startProc  procStarter
	dialIPC    func(ctx context.Context, socket string) (ipcConn, error)
	client     *http.Client // HTTP client for prefetch downloads (nil → default)
	tune       tuning
	extraArgs  []string // appended to the mpv command line (e.g. --ao=null)
	socketPath string   // override the derived IPC socket path (tests)
}

func defaultSeams(t tuning) seams {
	return seams{tune: t}
}

// New starts an mpv subprocess in idle mode and returns a ready player.
// The context bounds startup only; after New returns, the player's lifetime
// is governed by Close, not by the context.
func New(ctx context.Context, opts Options) (*Player, error) {
	return newPlayer(ctx, opts, defaultSeams(defaultTuning()))
}

func newPlayer(ctx context.Context, opts Options, s seams) (*Player, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tune := s.tune.withDefaults()

	startProc := s.startProc
	if startProc == nil {
		startProc = execStarter
	}
	dialIPC := s.dialIPC
	if dialIPC == nil {
		dialIPC = unixDialer
	}

	// Cache directory.
	cacheDir := opts.CacheDir
	var cleanupDirs []string
	if cacheDir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			d, terr := os.MkdirTemp("", "gmusic-cache-")
			if terr != nil {
				return nil, fmt.Errorf("player: resolve cache dir: %w", terr)
			}
			base = d
			cleanupDirs = append(cleanupDirs, d)
		}
		cacheDir = filepath.Join(base, "gmusic", "audio")
	}
	cache, err := newAudioCache(cacheDir, tune.maxFileBytes, tune.maxCacheBytes)
	if err != nil {
		return nil, fmt.Errorf("player: create cache: %w", err)
	}

	// Private IPC socket location.
	sockDir, sockName, created, err := "", "", false, error(nil)
	if s.socketPath != "" {
		sockDir, sockName = filepath.Dir(s.socketPath), filepath.Base(s.socketPath)
	} else {
		sockDir, sockName, created, err = ipcSocketLocation()
		if err != nil {
			return nil, fmt.Errorf("player: IPC socket dir: %w", err)
		}
	}
	socketPath := filepath.Join(sockDir, sockName)
	if created {
		cleanupDirs = append(cleanupDirs, sockDir)
	}

	sanitize := newSanitizer(cacheDir, sockDir)

	closedCtx, cancel := context.WithCancel(context.Background())
	p := &Player{
		mpvPath:      opts.MPVPath,
		cache:        cache,
		sanitize:     sanitize,
		closedCtx:    closedCtx,
		closedCancel: cancel,
		done:         make(chan struct{}),
		startProc:    startProc,
		dialIPC:      dialIPC,
		extraArgs:    s.extraArgs,
		socketPath:   socketPath,
		cleanupDirs:  cleanupDirs,
		events:       make(chan event, 128),
		updates:      make(chan struct{}, 1),
		pending:      make(map[uint64]chan ipcMsg),
		tune:         tune,
		pendingSeek:  -1,
		pnPos:        -1,
	}
	p.dl = &downloader{
		client:     s.client,
		cache:      cache,
		maxFile:    tune.maxFileBytes,
		timeout:    tune.dlTimeout,
		attempts:   tune.dlAttempts,
		backoff:    tune.dlBackoff,
		backoffMax: tune.dlBackoffMax,
		redact:     sanitize,
	}
	if p.dl.client == nil {
		p.dl.client = &http.Client{Timeout: tune.dlTimeout}
	}

	if p.mpvPath == "" {
		p.mpvPath = "mpv"
	}

	// Spawn mpv, then wait for its IPC socket to appear.
	proc, err := startProc(closedCtx, p.mpvPath, mpvArgs(socketPath, tune, s.extraArgs))
	if err != nil {
		cancel()
		p.removeTempState()
		return nil, fmt.Errorf("player: start %s: %w", p.mpvPath, err)
	}
	p.proc = proc

	deadline := time.NewTimer(tune.dialTimeout)
	defer deadline.Stop()
	dialErr := func(cause error) (*Player, error) {
		_ = proc.Stop()
		cancel()
		p.removeTempState()
		return nil, fmt.Errorf("player: mpv IPC socket: %v", sanitize(cause.Error()))
	}
	for {
		dctx, dcancel := context.WithTimeout(ctx, 500*time.Millisecond)
		conn, derr := dialIPC(dctx, socketPath)
		dcancel()
		if derr == nil {
			p.conn = conn
			break
		}
		if ctx.Err() != nil {
			return dialErr(ctx.Err())
		}
		select {
		case <-deadline.C:
			return dialErr(derr)
		case <-ctx.Done():
			return dialErr(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	// mpv created the socket; tighten it to owner-only (best effort).
	_ = os.Chmod(socketPath, 0o600)

	// Start the socket reader before issuing the handshake commands; replies
	// are consumed by command's inline pump until the engine takes over.
	go p.readLoop()

	// Observe playback properties and apply the initial volume.
	for _, o := range []struct {
		id   uint64
		name string
	}{
		{obsPause, "pause"},
		{obsTimePos, "time-pos"},
		{obsDuration, "duration"},
		{obsVolume, "volume"},
		{obsDemuxIdle, "demuxer-cache-idle"},
	} {
		if _, err := p.command(tune.initTimeout, "observe_property", o.id, o.name); err != nil {
			return p.abortInit(proc, err)
		}
	}
	// Clamp exactly like SetVolume: a saved mute (0) must survive the
	// restart instead of silently coming back loud.
	vol := clampVolume(opts.Volume)
	if _, err := p.command(tune.initTimeout, "set_property", "volume", vol); err != nil {
		return p.abortInit(proc, err)
	}
	p.mu.Lock()
	p.st.Volume = vol
	p.st.PlayNextPos = -1 // published run state: no run exists
	p.mu.Unlock()

	// Make sure mpv survived startup.
	select {
	case <-proc.Done():
		return p.abortInit(proc, errors.New("mpv exited during startup"))
	default:
	}

	go p.run()
	return p, nil
}

func (p *Player) abortInit(proc mpvProcess, cause error) (*Player, error) {
	_ = proc.Stop()
	if p.conn != nil {
		_ = p.conn.Close()
	}
	p.closedCancel()
	p.removeTempState()
	return nil, fmt.Errorf("player: mpv handshake: %v", p.sanitize(cause.Error()))
}

func (p *Player) removeTempState() {
	for _, d := range p.cleanupDirs {
		_ = os.RemoveAll(d)
	}
	_ = os.Remove(p.socketPath)
}

// observed property ids
const (
	obsPause     uint64 = 1
	obsTimePos   uint64 = 2
	obsDuration  uint64 = 3
	obsVolume    uint64 = 4
	obsDemuxIdle uint64 = 5
)

// event is everything the engine loop processes, in strict FIFO order.
type eventKind int

const (
	evOp       eventKind = iota // caller-requested action (closure)
	evIPC                       // one JSON message from mpv
	evPrefetch                  // background download finished
	evEOF                       // deferred natural end-of-file advance
	evDead                      // IPC connection lost
	evDiagnose                  // stream-failure probe found the server's error
	evCueSeek                   // apply a cued restore seek after file-loaded
)

type event struct {
	kind eventKind
	fn   func() error
	msg  []byte
	pref prefetchResult
	diag diagResult
	cue  cueSeek
	err  error
}

// cueSeek carries a cued restore seek: the absolute position to seek to
// and the load sequence it was armed for, so a replacement load that
// landed between arming and applying drops it.
type cueSeek struct {
	pos     float64
	loadSeq int
}

type prefetchResult struct {
	gen int
	key string
	err error
}

// diagResult carries a stream-failure diagnosis: the load sequence the probe
// was started for (results for superseded loads are dropped) and the
// sanitized server error message to display.
type diagResult struct {
	seq int
	msg string
}

// run is the engine goroutine: the single writer of player state and the
// only issuer of mpv commands after startup.
func (p *Player) run() {
	defer close(p.done)
	defer close(p.updates)
	for {
		if p.closedCtx.Err() != nil {
			p.shutdown()
			return
		}
		if n := len(p.deferred); n > 0 {
			ev := p.deferred[0]
			p.deferred = p.deferred[1:]
			p.dispatch(ev)
			continue
		}
		select {
		case <-p.closedCtx.Done():
		case ev := <-p.events:
			p.dispatch(ev)
		case <-p.proc.Done():
			p.onProcExit()
		}
	}
}

func (p *Player) dispatch(ev event) {
	switch ev.kind {
	case evOp:
		_ = ev.fn()
	case evIPC:
		p.handleIPC(ev.msg)
	case evPrefetch:
		if ev.pref.gen != p.gen {
			break // stale: the queue changed since this download started
		}
		// Outcomes need no state change: a hit is picked up at the next
		// transition; failures leave the mpv streaming path untouched and
		// are deliberately not surfaced in State.Error.
	case evEOF:
		p.advanceEOF()
	case evCueSeek:
		// A cued restore seek may race a replacement load (Play superseding
		// a slow Cue): only ever apply it to the load it was armed for.
		if ev.cue.loadSeq == p.loadSeq {
			p.applyCueSeek(ev.cue.pos)
		}
	case evDiagnose:
		// Stale results are dropped: any newer load bumped loadSeq, and a
		// successful load cleared Error — a diagnosis may only refine a
		// playback failure that is still on display, never touch newer
		// state.
		if ev.diag.seq != p.loadSeq {
			break
		}
		p.mutate(func(st *State) {
			if st.Error != "" {
				st.Error = ev.diag.msg
			}
		})
	case evDead:
		if p.closedCtx.Err() == nil {
			p.mutate(func(st *State) {
				st.Playing = false
				st.Loading = false
				st.Error = "lost connection to audio engine"
			})
		}
	}
}

func (p *Player) onProcExit() {
	if p.closedCtx.Err() != nil {
		return
	}
	p.loadPending = false
	p.mutate(func(st *State) {
		st.Playing = false
		st.Loading = false
		st.Error = "audio engine exited unexpectedly"
	})
}

// handleIPC correlates replies (by request_id) and applies events. Called on
// the engine goroutine — either from run or from command's inline pump.
func (p *Player) handleIPC(b []byte) {
	var m ipcMsg
	if err := json.Unmarshal(b, &m); err != nil {
		return
	}
	if m.Event == "" {
		// Command reply: correlate by request_id; stale/unknown ids dropped.
		if ch, ok := p.pending[m.RequestID]; ok {
			select {
			case ch <- m:
			default:
			}
		}
		return
	}
	switch m.Event {
	case "property-change":
		p.handleProperty(m.Name, m.Data)
	case "start-file":
		p.prefetchArmed = true
		p.mutate(func(st *State) { st.Loading = true })
	case "file-loaded":
		p.loadPending = false
		p.prefetchArmed = true
		seek := -1.0
		if p.pendingSeek >= 0 {
			seek = p.pendingSeek
			p.pendingSeek = -1
		}
		p.mutate(func(st *State) {
			st.Loading = false
			st.Playing = true
			st.Error = ""
		})
		// A cued restore parks the freshly loaded file at its saved position.
		// The seek runs as its own deferred engine event — it must not nest
		// inside this dispatch, and it is guarded by the load sequence so a
		// replacement load landing meanwhile drops it.
		if seek >= 0 {
			p.deferred = append(p.deferred, event{kind: evCueSeek, cue: cueSeek{pos: seek, loadSeq: p.loadSeq}})
		}
	case "idle":
		// Note: loadPending is deliberately not cleared here. It is only set
		// after a successful loadfile reply, and mpv then always delivers
		// start-file + file-loaded (or end-file "error"); an idle event can
		// be stale (it belongs to the previous file's end, racing our next
		// loadfile) and must not drop the in-flight marker.
		if deferredEOF(p.deferred) {
			break // a natural EOF is parked ahead: its advance owns the transition
		}
		p.mutate(func(st *State) {
			st.Playing = false
			st.Loading = false
			st.Position = 0
			st.Duration = 0
		})
	case "end-file":
		switch m.Reason {
		case "eof":
			// Natural end. Ignored while a replacement load is in flight so
			// a track change can never cause a spurious skip; the advance
			// itself is deferred until any in-flight command finishes.
			if !p.loadPending {
				p.deferred = append(p.deferred, event{kind: evEOF})
			}
		case "error":
			p.loadPending = false
			msg := "playback failed"
			if m.FileError != "" {
				msg = "playback failed: " + p.sanitize(m.FileError)
			}
			p.mutate(func(st *State) {
				st.Loading = false
				st.Error = msg
			})
			p.releasePrefetchHold() // a failed stream no longer uses the link
			// mpv cannot demux the JSON error envelope Subsonic servers
			// return in place of audio, so its message is usually useless.
			// Probe the track URL once (byte- and time-bounded, cancelled by
			// any newer load or shutdown) to recover the server's own
			// sanitized error text. Only failures of remote streams are
			// diagnosed; the happy path never issues this request.
			if url := p.curRemote; url != "" {
				p.startFailureProbe(url, p.loadSeq)
			}
		default:
			// "stop", "redirect", "quit", …: never advance the queue. A stop
			// also means any in-flight stream-failure diagnosis is obsolete
			// (e.g. a queue-retaining Stop): cancel the probe AND invalidate
			// its sequence, so a result that already raced past cancellation
			// can never refine the error of stopped playback.
			p.cancelProbe()
			p.loadSeq++
		}
	}
}

// deferredEOF reports whether a natural end-of-file advance is parked in
// the deferred queue, waiting for an in-flight command to finish.
func deferredEOF(deferred []event) bool {
	for _, ev := range deferred {
		if ev.kind == evEOF {
			return true
		}
	}
	return false
}

// dropDeferredEOF removes parked natural-end advances, if any. Engine
// goroutine only; other parked events (caller ops) keep their FIFO place.
func (p *Player) dropDeferredEOF() {
	kept := p.deferred[:0]
	for _, ev := range p.deferred {
		if ev.kind != evEOF {
			kept = append(kept, ev)
		}
	}
	p.deferred = kept
}

func (p *Player) handleProperty(name string, raw json.RawMessage) {
	var f float64
	switch name {
	case "pause":
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return
		}
		p.mutate(func(st *State) { st.Paused = b })
	case "time-pos":
		if json.Unmarshal(raw, &f) != nil || f < 0 {
			return
		}
		p.mutate(func(st *State) { st.Position = f })
	case "duration":
		if json.Unmarshal(raw, &f) != nil || f < 0 {
			return
		}
		p.mutate(func(st *State) { st.Duration = f })
	case "volume":
		if json.Unmarshal(raw, &f) != nil || f < 0 {
			return
		}
		p.mutate(func(st *State) { st.Volume = f })
	case "demuxer-cache-idle":
		var idle bool
		if json.Unmarshal(raw, &idle) != nil || !idle {
			return
		}
		if p.prefetchArmed {
			p.releasePrefetchHold()
		}
	}
}

// advanceEOF moves to the next track in effective play order after a natural
// end of file, or stops cleanly at the end. A pending Play-Next run always
// has priority: a source track's end starts (or continues) the run, and the
// run's own end either resumes the source at the preserved cursor or idles
// like end-of-queue when the source is exhausted or empty.
func (p *Player) advanceEOF() {
	if p.eofConsumed {
		return // this file already ended once; never double-advance
	}
	p.eofConsumed = true
	p.mu.RLock()
	playing, loading := p.st.Playing, p.st.Loading
	index, n := p.st.Index, len(p.st.Queue)
	p.mu.RUnlock()
	if !playing || loading || p.loadPending {
		return // stale or a replacement load is already going somewhere
	}
	switch {
	case p.pnRun != nil && p.pnActive:
		// A Play-Next track finished. Its successors play before the source;
		// after the last one the run is consumed and the source resumes at
		// the cursor (or everything stops when there is nothing left).
		if p.pnPos+1 < len(p.pnRun) {
			p.pnPos++
			p.mutate(func(st *State) {
				p.publishPN(st)
				st.Position = 0
				st.Duration = 0
			})
			_ = p.loadTemp()
			return
		}
		p.pnRun, p.pnPos, p.pnActive = nil, -1, false
		if index >= 0 && index < n {
			p.mutate(func(st *State) {
				p.publishPN(st)
				st.Position = 0
				st.Duration = 0
			})
			_ = p.loadCurrent()
			return
		}
		p.mutate(func(st *State) {
			p.publishPN(st)
			st.Playing = false
			st.Position = 0
			st.Duration = 0
		})
	case p.pnRun != nil:
		// The source track that was playing ended with a run armed: the run
		// plays next. The cursor moves past the finished track (or rests one
		// past the end when it was the last) so the run drains into the
		// source's true successor.
		p.pnActive = true
		if next := min(index+1, n); next != index {
			index = next
			p.mutate(func(st *State) {
				st.Index = index
				st.Position = 0
				st.Duration = 0
				p.publishPN(st)
			})
		} else {
			p.mutate(func(st *State) {
				st.Position = 0
				st.Duration = 0
				p.publishPN(st)
			})
		}
		_ = p.loadTemp()
	default:
		if index+1 >= n {
			p.mutate(func(st *State) {
				st.Playing = false
				st.Position = 0
				st.Duration = 0
			})
			return
		}
		p.mutate(func(st *State) {
			st.Index = index + 1
			st.Position = 0
			st.Duration = 0
		})
		_ = p.loadCurrent()
	}
}

// applyCueSeek seeks the freshly cued file to its saved position — but only
// when that is provably safe. The position is clamped against the file's real
// duration: a saved position at or past the end must never park mpv at EOF,
// where the next resume would instantly advance the queue without any user
// action. When no valid, finite duration can be determined, the seek is
// skipped entirely — seeking to an unverifiable position is unbounded and
// could land at or past the end just the same. A skipped or failed seek
// leaves the file cued at its start (published as such) rather than failing
// the whole restore. Engine goroutine only.
func (p *Player) applyCueSeek(pos float64) {
	if !(pos > 0) || p.closedCtx.Err() != nil {
		return // NaN, non-positive and shutdown never seek
	}
	target := p.cueSeekTarget(pos)
	if target <= 0 {
		p.mutate(func(st *State) { st.Position = 0 })
		return
	}
	if _, err := p.command(p.tune.cmdTimeout, "seek", target, "absolute+exact"); err != nil {
		p.mutate(func(st *State) { st.Position = 0 })
		return
	}
	p.mutate(func(st *State) { st.Position = target })
}

// cueSeekTarget resolves the safe absolute seek position for a cued restore:
// the saved position clamped just inside the file's real duration, or 0 when
// no safe position can be determined. A duration that is unavailable,
// non-positive or non-finite means any seek would be unbounded, so none is
// issued. Engine goroutine only (issues IPC).
func (p *Player) cueSeekTarget(pos float64) float64 {
	raw, err := p.command(p.tune.cmdTimeout, "get_property", "duration")
	if err != nil {
		return 0
	}
	var d float64
	if json.Unmarshal(raw, &d) != nil || !(d > 0) || math.IsInf(d, 1) {
		return 0
	}
	if pos >= d {
		return d - 1 // at/past the end: park just inside so resume cannot skip
	}
	return pos
}

// loadCurrent loads the track at the current index, preferring a cached file
// over the remote URL. Engine goroutine only.
func (p *Player) loadCurrent() error {
	p.mu.RLock()
	index, n := p.st.Index, len(p.st.Queue)
	p.mu.RUnlock()
	if index < 0 || index >= n {
		return errors.New("player: no track at current index")
	}
	p.mu.RLock()
	t := p.st.Queue[index]
	p.mu.RUnlock()
	return p.loadTrack(t)
}

// loadTemp loads the run's current Play-Next track, preferring a cached file
// over the remote URL. Engine goroutine only.
func (p *Player) loadTemp() error {
	return p.loadTrack(p.pnRun[p.pnPos])
}

// loadTrack loads t, preferring a cached file over the remote URL. Engine
// goroutine only.
func (p *Player) loadTrack(t Track) error {
	p.cancelProbe()    // a new load invalidates any in-flight failure diagnosis
	p.pendingSeek = -1 // a plain load never inherits an armed cued seek

	target := t.URL
	remote := true
	if key := cacheKey(t.URL); key != "" {
		p.cache.setActive(key) // protect from eviction before mpv opens it
		if path, hit := p.cache.get(key); hit {
			if isJSONFile(path) {
				// Poisoned entry from an older version, before Subsonic JSON
				// failure responses were detected: drop it and fall back to
				// streaming, whose failure path surfaces the server's error.
				_ = os.Remove(path)
			} else {
				target, remote = path, false
			}
		}
	}
	if _, err := p.command(p.tune.cmdTimeout, "loadfile", target); err != nil {
		p.loadPending = false
		errText := p.sanitize(err.Error())
		p.mutate(func(st *State) {
			st.Loading = false
			st.Error = errText
		})
		return errors.New(errText)
	}
	p.loadPending = true
	p.eofConsumed = false
	// A remote stream gets the link to itself until mpv has buffered it;
	// a cached file reads locally, so prefetching can start right away.
	p.prefetchHeld, p.prefetchArmed = remote, false
	// loadSeq advances for every accepted load — successful or not — so a
	// failure diagnosis can never be attributed to a newer attempt.
	p.loadSeq++
	if remote {
		p.curRemote = t.URL
	} else {
		p.curRemote = ""
	}
	// The load was accepted: a play occurrence begins. Bumping PlaySeq in
	// the same mutation as Loading keeps the two atomically ordered for
	// consumers, and a failed load (the error branch above) never bumps.
	p.mutate(func(st *State) {
		st.Loading = true
		st.PlaySeq++
	})
	p.startPrefetch()
	return nil
}

// publishPN copies the engine-owned run state into the published snapshot.
// Engine goroutine only; call inside a mutate.
func (p *Player) publishPN(st *State) {
	st.PlayNext = p.pnRun
	st.PlayNextPos = p.pnPos
	st.PlayNextActive = p.pnActive
}

// command sends one IPC command and waits for its correlated reply. Engine
// goroutine only. While waiting, it pumps the event queue: IPC events are
// applied, caller ops and EOF advances are parked in p.deferred (FIFO) so
// no action can interleave with an in-flight command and none recurse.
func (p *Player) command(timeout time.Duration, args ...any) (json.RawMessage, error) {
	if p.conn == nil {
		return nil, ErrClosed
	}
	p.reqID++
	id := p.reqID
	payload, err := json.Marshal(struct {
		Command   []any  `json:"command"`
		RequestID uint64 `json:"request_id"`
	}{args, id})
	if err != nil {
		return nil, err
	}
	ch := make(chan ipcMsg, 1)
	p.pending[id] = ch
	defer delete(p.pending, id)

	wctx, cancel := context.WithTimeout(p.closedCtx, timeout)
	defer cancel()
	if err := p.conn.Send(wctx, payload); err != nil {
		return nil, fmt.Errorf("mpv IPC send: %v", p.sanitize(err.Error()))
	}

	replyTimer := time.NewTimer(timeout)
	defer replyTimer.Stop()
	for {
		// The reply is prioritised over queued events: mpv emits the reply
		// for a command before the events it causes (e.g. loadfile reply
		// precedes file-loaded), and the events must not be applied ahead
		// of the command completing.
		select {
		case m := <-ch:
			if m.Error != "" && m.Error != "success" {
				return nil, errors.New("mpv: " + p.sanitize(m.Error))
			}
			return m.Data, nil
		default:
		}
		select {
		case m := <-ch:
			if m.Error != "" && m.Error != "success" {
				return nil, errors.New("mpv: " + p.sanitize(m.Error))
			}
			return m.Data, nil
		case <-replyTimer.C:
			return nil, errors.New("mpv IPC reply timed out")
		case <-p.closedCtx.Done():
			return nil, ErrClosed
		case ev := <-p.events:
			switch ev.kind {
			case evOp, evEOF:
				p.deferred = append(p.deferred, ev)
			default:
				p.dispatch(ev)
			}
		}
	}
}

// startPrefetch (re)starts background downloads for the next tracks in
// effective play order — the pending Play-Next run first, then the source
// queue around the cursor — cancelling any previous generation first. While
// the current remote stream is still buffering it only cancels; the
// demuxer-idle report starts the new generation. Engine goroutine only.
func (p *Player) startPrefetch() {
	p.cancelPrefetch()
	if p.prefetchHeld {
		return
	}
	gen := p.gen
	ctx, cancel := context.WithCancel(p.closedCtx)
	p.prefetchCancel = cancel

	p.mu.RLock()
	q, index := p.st.Queue, p.st.Index
	pn, pos, active := p.st.PlayNext, p.st.PlayNextPos, p.st.PlayNextActive
	p.mu.RUnlock()

	// Upcoming tracks in the order they will play: while the run is active
	// its successors, then the source from the resume cursor; otherwise the
	// run from its cursor (it starts before the source moves on), then the
	// source after the loaded track.
	upcoming := make([]Track, 0, len(pn)+len(q))
	if len(pn) > 0 && pos >= 0 {
		from := pos
		if active {
			from = pos + 1
		}
		upcoming = append(upcoming, pn[from:]...)
	}
	sourceFrom := index + 1
	if active {
		sourceFrom = max(index, 0)
	}
	for i := sourceFrom; i < len(q); i++ {
		upcoming = append(upcoming, q[i])
	}

	type job struct{ key, url string }
	var jobs []job
	for _, t := range upcoming {
		if len(jobs) >= p.tune.prefetchAhead {
			break
		}
		key := cacheKey(t.URL)
		if key == "" {
			continue
		}
		if _, cached := p.cache.peek(key); cached {
			continue // already fully cached
		}
		jobs = append(jobs, job{key, t.URL})
	}
	if len(jobs) == 0 {
		return
	}
	// One download at a time, in play order: parallel transfers only split
	// the link and delay the track that plays soonest.
	p.prefetchWG.Add(1) // engine goroutine only: cannot race shutdown's Wait
	go func() {
		defer p.prefetchWG.Done()
		for _, j := range jobs {
			err := p.dl.fetch(ctx, j.url, j.key)
			select {
			case p.events <- event{kind: evPrefetch, pref: prefetchResult{gen: gen, key: j.key, err: err}}:
			case <-p.closedCtx.Done():
				return
			}
			if ctx.Err() != nil {
				return
			}
		}
	}()
}

// releasePrefetchHold starts the prefetch a buffering stream deferred, if
// any. Engine goroutine only.
func (p *Player) releasePrefetchHold() {
	if p.prefetchHeld {
		p.prefetchHeld = false
		p.startPrefetch()
	}
}

func (p *Player) cancelPrefetch() {
	if p.prefetchCancel != nil {
		p.prefetchCancel()
		p.prefetchCancel = nil
	}
	p.gen++ // invalidate results of everything in flight
}

// mutate applies a state change on the engine goroutine and wakes consumers.
func (p *Player) mutate(f func(st *State)) {
	p.mu.Lock()
	f(&p.st)
	p.mu.Unlock()
	p.notify()
}

// notify sends a coalesced update token (never blocks, never queues more
// than one pending token).
func (p *Player) notify() {
	select {
	case p.updates <- struct{}{}:
	default:
	}
}

func (p *Player) readLoop() {
	for {
		b, err := p.conn.Recv(p.closedCtx)
		if err != nil {
			select {
			case p.events <- event{kind: evDead, err: err}:
			case <-p.closedCtx.Done():
			}
			return
		}
		select {
		case p.events <- event{kind: evIPC, msg: b}:
		case <-p.closedCtx.Done():
			return
		}
	}
}

func (p *Player) shutdown() {
	p.cancelPrefetch()
	if p.proc != nil {
		_ = p.proc.Stop()
	}
	if p.conn != nil {
		_ = p.conn.Close()
	}
	if p.proc != nil {
		t := time.NewTimer(2 * time.Second)
		select {
		case <-p.proc.Done():
			t.Stop()
		case <-t.C:
		}
	}
	// Join prefetch goroutines: their download contexts were cancelled above,
	// so each is already unwinding (abandoning its .part file); the bound
	// only guards a wedged transport so teardown can never hang.
	joined := make(chan struct{})
	go func() {
		p.prefetchWG.Wait()
		close(joined)
	}()
	select {
	case <-joined:
	case <-time.After(2 * time.Second):
	}
	p.removeTempState()
}

// call routes a closure onto the engine goroutine, bounded by ctx.
func (p *Player) call(ctx context.Context, fn func() error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	res := make(chan error, 1)
	ev := event{kind: evOp, fn: func() error { res <- fn(); return nil }}
	select {
	case p.events <- ev:
	case <-ctx.Done():
		return ctx.Err()
	case <-p.closedCtx.Done():
		return ErrClosed
	}
	select {
	case err := <-res:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-p.closedCtx.Done():
		return ErrClosed
	}
}

// ---- public API ----

// Play replaces the queue with tracks and starts playing tracks[index]. The
// error return covers invalid arguments and IPC failures; playback errors
// that occur later surface via State.Error / Updates.
func (p *Player) Play(ctx context.Context, tracks []Track, index int) error {
	if len(tracks) == 0 {
		return errors.New("player: empty queue")
	}
	if index < 0 || index >= len(tracks) {
		return fmt.Errorf("player: index %d out of range (queue has %d tracks)", index, len(tracks))
	}
	q := make([]Track, len(tracks))
	copy(q, tracks)
	return p.call(ctx, func() error {
		p.cancelPrefetch()
		// Play replaces the whole programme: the previous queue, cursor and
		// any pending Play-Next run are dropped together.
		p.pnRun, p.pnPos, p.pnActive = nil, -1, false
		// mpv keeps its pause property across loadfile; make sure the new
		// queue actually starts playing.
		_ = p.setProperty(p.tune.cmdTimeout, "pause", false)
		p.mutate(func(st *State) {
			st.Queue = q
			st.Index = index
			st.Playing = false
			st.Paused = false
			st.Position = 0
			st.Duration = 0
			p.publishPN(st)
		})
		return p.loadCurrent()
	})
}

// Cue replaces the queue with tracks and loads tracks[index] paused at
// position seconds: the startup restore hands the queue over ready, shows
// the saved position, but nothing plays until the user resumes — no auto
// playback. The pause property is set BEFORE the load; if mpv rejects it,
// Cue fails without loading anything, so the no-auto-playback guarantee
// never rests on a pause that was not confirmed. The position is applied
// once mpv reports the file loaded, clamped to the file's real duration (a
// position at or past the end cues just before it, so resuming cannot
// instantly roll into the next track); when no valid duration can be
// determined the seek is skipped and the file cues at its start, as it does
// for position 0 or a failed seek. Like Play, the error return covers
// invalid arguments and IPC failures. The cued load counts as a play
// occurrence (PlaySeq bumps), but a paused player neither announces
// now-playing nor earns listening time until resumed.
func (p *Player) Cue(ctx context.Context, tracks []Track, index int, position float64) error {
	if len(tracks) == 0 {
		return errors.New("player: empty queue")
	}
	if index < 0 || index >= len(tracks) {
		return fmt.Errorf("player: index %d out of range (queue has %d tracks)", index, len(tracks))
	}
	if position < 0 || math.IsNaN(position) || math.IsInf(position, 0) {
		// A saved position that is negative or not a usable finite number
		// cues at the start; it must never arm an unbounded seek.
		position = 0
	}
	q := make([]Track, len(tracks))
	copy(q, tracks)
	return p.call(ctx, func() error {
		// mpv keeps its pause property across loadfile; make sure the cued
		// file really comes up paused, whatever played before. Checked
		// before anything else changes: if the pause cannot be set, the
		// load must not happen — the file would start playing outright.
		if err := p.setProperty(p.tune.cmdTimeout, "pause", true); err != nil {
			return fmt.Errorf("player: cue paused: %w", err)
		}
		p.cancelPrefetch()
		// Like Play, Cue replaces the whole programme: a stale Play-Next run
		// must never follow a freshly restored queue.
		p.pnRun, p.pnPos, p.pnActive = nil, -1, false
		p.mutate(func(st *State) {
			st.Queue = q
			st.Index = index
			st.Playing = false
			st.Paused = true
			st.Position = position
			st.Duration = 0
			p.publishPN(st)
		})
		if err := p.loadCurrent(); err != nil {
			return err
		}
		if position > 0 {
			// Armed only once the load was accepted, and cleared by any newer
			// loadCurrent, so it can never attach to a replacement file.
			p.pendingSeek = position
		}
		return nil
	})
}

// Pause toggles pause on the current track. It is a no-op when nothing is
// loaded or loading.
func (p *Player) Pause(ctx context.Context) error {
	return p.call(ctx, func() error {
		p.mu.RLock()
		playing, loading, paused := p.st.Playing, p.st.Loading, p.st.Paused
		p.mu.RUnlock()
		if !playing && !loading {
			return nil
		}
		target := !paused
		if _, err := p.command(p.tune.cmdTimeout, "set_property", "pause", target); err != nil {
			return err
		}
		p.mutate(func(st *State) { st.Paused = target })
		return nil
	})
}

// SetPaused sets the pause state to a definite value: true pauses, false
// resumes. Unlike Pause it never toggles, so a caller that decides from a
// snapshot which may have gone stale (media keys deciding "this must end
// up paused" or "this must end up playing") cannot invert the state
// between its decision and the command. It is a no-op when nothing is
// loaded or loading, or when the engine already reports the requested
// state.
func (p *Player) SetPaused(ctx context.Context, paused bool) error {
	return p.call(ctx, func() error {
		p.mu.RLock()
		playing, loading, current := p.st.Playing, p.st.Loading, p.st.Paused
		p.mu.RUnlock()
		if (!playing && !loading) || current == paused {
			return nil
		}
		if _, err := p.command(p.tune.cmdTimeout, "set_property", "pause", paused); err != nil {
			return err
		}
		p.mutate(func(st *State) { st.Paused = paused })
		return nil
	})
}

// Stop halts playback and returns mpv to idle, keeping the queue and the
// current index so a later Play/Next can resume from there. Position and
// duration reset and State reports stopped; the track metadata stays
// published. It is a no-op when nothing is loaded or loading — except that
// a stream-failure diagnosis still in flight is always cancelled, so a
// stopped session can never gain a late refined error.
func (p *Player) Stop(ctx context.Context) error {
	return p.call(ctx, func() error {
		// Kill any stream-failure diagnosis still in flight, even when the
		// guard below returns early: an already-idle player (mpv parks there
		// after a failed load) gets no end-file "stop" event from the stop
		// command, so without this a late probe result could refine the
		// error text of a session the user just stopped. Cancelling alone
		// can lose the race against a result already queued; the loadSeq
		// bump makes dispatch drop it. (stopIntoIdle invalidates again for
		// the sessions that reach it; a double bump is harmless — loadSeq is
		// an opaque generation.)
		p.cancelProbe()
		p.loadSeq++
		p.mu.RLock()
		playing, loading := p.st.Playing, p.st.Loading
		p.mu.RUnlock()
		if !playing && !loading {
			return nil
		}
		return p.stopIntoIdle()
	})
}

// stopIntoIdle halts mpv and publishes the stopped, idle end state: the
// shared tail of Stop and of a Next that skips the last temporary track at
// the end of everything. It is authoritative over a parked natural-end
// advance (the EOF belongs to the track being stopped: drop it, and mark
// the slot consumed so a late duplicate end-file "eof" is swallowed too),
// cancels any in-flight stream-failure diagnosis and invalidates its
// sequence so a result that already raced past cancellation is dropped,
// clears the in-flight load marker (a load aborted by the stop never lands:
// its end-file "stop" is deliberately ignored by the event handler) and
// clears mpv's pause property so a later load never comes back silently
// paused. Engine goroutine only.
func (p *Player) stopIntoIdle() error {
	p.dropDeferredEOF()
	p.eofConsumed = true
	p.cancelProbe()
	p.loadSeq++
	if _, err := p.command(p.tune.cmdTimeout, "stop"); err != nil {
		return err
	}
	p.loadPending = false
	p.releasePrefetchHold() // nothing streams any more
	p.mutate(func(st *State) {
		p.publishPN(st)
		st.Playing = false
		st.Paused = false
		st.Loading = false
		st.Position = 0
		st.Duration = 0
	})
	_ = p.setProperty(p.tune.cmdTimeout, "pause", false)
	return nil
}

// Next skips to the following track in effective play order: the next
// Play-Next track while a run exists (starting it when it is only armed),
// otherwise the next source track. A run stopped mid-track (Stop keeps it)
// restarts its interrupted track — the one State.PlayNextPending still
// reports — instead of advancing to its successor, so Next and the pending
// list always agree on what plays next. Starting or skipping past the run
// consumes it; afterwards the source resumes at the cursor, or — when the
// source is exhausted or empty — the player stops into idle: a still
// playing or loading last temporary track is really stopped (stop IPC,
// exactly like Stop), never left playing without current-track metadata.
// Once nothing is loaded and nothing is left anywhere, Next is a no-op
// (the GUI can detect the position via Snapshot).
func (p *Player) Next(ctx context.Context) error {
	return p.call(ctx, func() error {
		p.mu.RLock()
		index, n := p.st.Index, len(p.st.Queue)
		playing, paused, loading := p.st.Playing, p.st.Paused, p.st.Loading
		p.mu.RUnlock()
		if p.pnRun != nil {
			if !p.pnActive {
				// The run starts now: the cursor moves past the track it
				// displaces (one past the end when there is no successor),
				// and the run resumes there when it drains.
				p.pnActive = true
				if next := min(index+1, n); next != index {
					index = next
					p.mutate(func(st *State) {
						st.Index = index
						st.Position = 0
						st.Duration = 0
						p.publishPN(st)
					})
				} else {
					p.mutate(func(st *State) {
						st.Position = 0
						st.Duration = 0
						p.publishPN(st)
					})
				}
				return p.loadTemp()
			}
			// A run stopped mid-track keeps its interrupted track pending
			// (State.PlayNextPending reports it as still to come), so Next
			// starts that track rather than advancing past it — the pending
			// list and the skip button must agree on what plays next.
			if !playing && !paused && !loading {
				p.mutate(func(st *State) {
					p.publishPN(st)
					st.Position = 0
					st.Duration = 0
				})
				return p.loadTemp()
			}
			if p.pnPos+1 < len(p.pnRun) {
				p.pnPos++
				p.mutate(func(st *State) {
					p.publishPN(st)
					st.Position = 0
					st.Duration = 0
				})
				return p.loadTemp()
			}
			// The last Play-Next track is skipped: the run is consumed and
			// the source resumes at the cursor — or, with nothing left
			// anywhere, the player stops into idle instead of leaving the
			// temporary track's audio playing with no current track.
			p.pnRun, p.pnPos, p.pnActive = nil, -1, false
			if index >= 0 && index < n {
				p.mutate(func(st *State) {
					p.publishPN(st)
					st.Position = 0
					st.Duration = 0
				})
				return p.loadCurrent()
			}
			return p.stopIntoIdle()
		}
		if n == 0 {
			return errors.New("player: queue is empty")
		}
		if index+1 >= n {
			return nil
		}
		p.mutate(func(st *State) {
			st.Index = index + 1
			st.Position = 0
			st.Duration = 0
		})
		return p.loadCurrent()
	})
}

// Previous goes back one track in effective play order; at the first track
// it restarts it. While a Play-Next run is active it first walks back
// through the run itself, then — at the run's first track — returns to the
// source track the run displaced (Queue[Index-1]), leaving the run armed so
// it resumes at its cursor on the next natural end-of-file or Next. At the
// run's start with no earlier source track (no source queue, or cursor at
// 0) the current Play-Next track restarts.
func (p *Player) Previous(ctx context.Context) error {
	return p.call(ctx, func() error {
		p.mu.RLock()
		index, n := p.st.Index, len(p.st.Queue)
		p.mu.RUnlock()
		if p.pnRun != nil && p.pnPos > 0 {
			p.pnPos--
			p.mutate(func(st *State) {
				p.publishPN(st)
				st.Position = 0
				st.Duration = 0
			})
			return p.loadTemp()
		}
		if p.pnRun != nil && p.pnActive {
			if index > 0 {
				// Back into the source; the run stays armed at its start and
				// resumes after the source track now loading ends.
				p.pnActive = false
				p.mutate(func(st *State) {
					p.publishPN(st)
					st.Index = index - 1
					st.Position = 0
					st.Duration = 0
				})
				return p.loadCurrent()
			}
			// No earlier source track exists: restart the run's first track.
			p.mutate(func(st *State) {
				p.publishPN(st)
				st.Position = 0
				st.Duration = 0
			})
			return p.loadTemp()
		}
		if n == 0 {
			return errors.New("player: queue is empty")
		}
		if index > 0 {
			p.mutate(func(st *State) {
				st.Index = index - 1
				st.Position = 0
				st.Duration = 0
			})
		} else {
			p.mutate(func(st *State) {
				st.Position = 0
				st.Duration = 0
			})
		}
		return p.loadCurrent()
	})
}

// PlayNext appends tracks to the temporary play-next run: a FIFO queue that
// plays — in append order — before the source queue resumes at its cursor.
// Appending never interrupts the loaded track and never mutates the source
// queue; the run starts at the next natural end-of-file or Next. It is also
// accepted with no source queue at all or a fully played one, where the run
// is the whole remaining programme and the player stays idle until the next
// Next (a natural end-of-file can only fire while something is loaded).
// The run lives only in the engine: nothing about it is persisted, and
// Play/Cue replace it wholesale while Stop keeps it, like the source queue.
// The error return covers invalid arguments and IPC-adjacent failures;
// tracks are copied, so later caller mutations are invisible to the player.
func (p *Player) PlayNext(ctx context.Context, tracks []Track) error {
	if len(tracks) == 0 {
		return errors.New("player: no tracks to queue")
	}
	q := make([]Track, len(tracks))
	copy(q, tracks)
	return p.call(ctx, func() error {
		if p.pnRun == nil {
			p.pnRun, p.pnPos = q, 0
		} else {
			p.pnRun = append(p.pnRun, q...)
		}
		p.mutate(p.publishPN)
		// The effective upcoming tracks changed, so the prefetch generation
		// restarts around the run.
		p.startPrefetch()
		return nil
	})
}

// SetVolume sets the output volume, clamped to [0, 100].
func (p *Player) SetVolume(ctx context.Context, volume float64) error {
	return p.call(ctx, func() error {
		v := clampVolume(volume)
		if _, err := p.command(p.tune.cmdTimeout, "set_property", "volume", v); err != nil {
			return err
		}
		p.mutate(func(st *State) { st.Volume = v })
		return nil
	})
}

func clampVolume(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func (p *Player) setProperty(timeout time.Duration, name string, value any) error {
	_, err := p.command(timeout, "set_property", name, value)
	return err
}

// Snapshot returns the current state. Safe from any goroutine, wait-free.
func (p *Player) Snapshot() State {
	p.mu.RLock()
	defer p.mu.RUnlock()
	s := p.st
	s.Queue = make([]Track, len(p.st.Queue))
	copy(s.Queue, p.st.Queue)
	if len(p.st.PlayNext) > 0 {
		s.PlayNext = make([]Track, len(p.st.PlayNext))
		copy(s.PlayNext, p.st.PlayNext)
	}
	return s
}

// Updates returns a channel receiving a token whenever the state may have
// changed. Tokens are coalesced: at most one is pending at any time, so a
// burst of position updates never floods the GUI. On a token, call Snapshot.
// The channel is closed when Close completes; a single consumer is expected.
func (p *Player) Updates() <-chan struct{} {
	return p.updates
}

// Close stops playback, terminates mpv (SIGTERM, then SIGKILL after a grace
// period), cancels prefetches and removes temporary state (IPC socket, temp
// directories). Idempotent; the Updates channel is closed.
func (p *Player) Close() error {
	p.closeOnce.Do(func() {
		p.closedCancel()
		select {
		case <-p.done:
		case <-time.After(4 * time.Second):
			p.closeErr = errors.New("player: engine did not shut down cleanly")
		}
	})
	return p.closeErr
}
