# AGENTS.md

## Project

Gio UI client for Navidrome music servers: playlist browsing in a sidebar,
a track table, and a transport bar that plays through local mpv. One
1100×720 window; online only (no offline library).

Module: `chameth.com/gmusic` | Go 1.27 | License: CC0 1.0 Universal

## Makefile targets

- `make build` — compile and produce `gmusic` binary with the Gio app ID
  `com.chameth.gmusic` (requires CGO + Wayland/X11 dev headers)
- `make verify` — build, vet, staticcheck, gofmt check, test (non-mutating; `make fmt` formats in place)
- `make test` — `go test ./...`

## Verification

Always run `make verify` after making changes. mpv must be on `$PATH` for
playback (not for building or testing; the ui tests never spawn it).

CI is on Forgejo with reusable workflows (`meta/workflows`) that run
`go build` and `go test` on every PR. Pushes to master and `v*` tags build
the root `PKGBUILD` and publish it to the Arch registry. The package is how
gmusic gets installed: nothing in the repo installs it onto the machine, so
binary, icon and desktop entry (`assets/`) are staged only by `package()`.

## Architecture

- `main.go` — entrypoint; config load, logger, UI wiring
- `internal/config/` — private YAML config (`~/.config/gmusic/config.yml`,
  via `github.com/csmith/config`) holding what the user sets: server URL,
  credentials and mix weights. What gmusic remembers by itself — volume
  (0–100) and the last playback position (`resume`) — lives in a separate
  state file (`$XDG_STATE_HOME/gmusic/state.yml`, else
  `~/.local/state/gmusic/state.yml`), so `config.yml` only changes when a
  setting does: each file is rewritten only when its contents differ from
  what was last loaded or saved. Without a state file, the volume and resume
  record an older version kept in `config.yml` are carried over; those keys
  are otherwise ignored. The resume record is scoped to server+account, so it never
  restores into another session. Missing files = defaults (volume 70).
  Saved atomically, dir 0700 (when created) / file
  0600, **password in plaintext by design**. `password_file` is instead the path of a
  file holding just the password, read once at startup (an unreadable one
  shows on the connection form instead of auto-connecting); with it set,
  saves never write `password`
- `internal/media/` — MPRIS server on the session bus (media keys,
  `playerctl`, desktop shells), UI-agnostic: it drives a `Controller` the UI
  implements (`internal/ui/mpris.go`) and publishes its `Status`. Best
  effort — no session bus, or the name already owned, leaves it inert.
  `Update` emits one batched PropertiesChanged with only what changed
  (never Position, per the spec). Transport calls reply at once and run on
  their own goroutine with a timeout, so a wedged mpv never blocks a media
  key. Read-only properties, no seeking. Metadata never carries stream or
  cover URLs (they embed auth tokens): track ids are reversibly escaped into
  object paths, and art is only a `file://` URL to a local cache copy. The
  same object exports gmusic's own `com.chameth.gmusic.Rating.SetRating`
  (MPRIS cannot set ratings): it decodes the trackid, waits for the UI's
  regular rating edit to settle, and replies with a D-Bus error for an
  unknown track, out-of-range rating or server refusal
- `internal/mix/` — pure generator behind the live mix: weighted random picks
  from a library snapshot, chained from a seed track, with a 6-hour cooldown
  that relaxes rather than ending the mix on a small pool (weighting cooling
  tracks by how long they have cooled, while the seed and tracks already
  queued stay out unless nothing else is left). Each track's
  randomness is fixed per shuffle and queue position, so regenerating the tail
  after a weight change only moves the picks that change affects; pressing
  Play reshuffles
- `internal/navidrome/` — minimal Subsonic REST client: ping, playlists,
  playlist tracks, track search (`search3`, songs only, count clamped to
  1–200, context-cancellable), stream URLs (token+salt auth, secrets never
  in errors). Scrobbles (now-playing and submissions) go out as HTTP POSTs
  with every parameter — token auth included — form-encoded in the body, so
  no secret ever rides in a URL
- `internal/player/` — mpv-backed playback process: queue, pause/next/prev
  and volume. Reports state via `Snapshot()` and an `Updates()` channel.
  - Temporary play-next run: `PlayNext` appends tracks that play before
    the source queue resumes at its preserved cursor. `State.Current`
    resolves the loaded track, temporary ones included;
    `State.PlayNextPending` lists what is still to come. Runs are never
    persisted, and Play/Cue replace them; one that has drained stays behind
    the cursor, where Previous brings it back.
  - Restarting a stopped programme: `Restart` keeps the queue, run and played
    record, unlike `Play`. It reloads the interrupted play-next track after a
    stop mid-run, otherwise the source cursor with any armed run still to
    follow. The media-key Play and the transport play/pause go through it.
  - Queue extension: `Extend` replaces the source queue from an upcoming
    position (appending at its end). A position that is no longer upcoming
    fails with `ErrQueueMoved`, and a player that ran out of tracks, unlike
    one the user stopped, starts the first new track.
  - Cued startup restore: `Cue` loads a queue paused at a saved position.
    The seek waits for file-loaded, is guarded by the load sequence, and
    is clamped inside the file's real duration, so resuming never rolls
    into the next track.
  - Hybrid stream cache: uncached tracks play immediately, local files are
    preferred. The next two tracks are prefetched, one download at a time,
    only once mpv reports the playing stream buffered
    (`demuxer-cache-idle`), so downloads never starve playback.
  - Subsonic JSON failure envelopes and HTML pages (e.g. a proxy's login
    page) sent instead of audio are never cached, and stale JSON entries
    are purged at load time. A cached file mpv fails to play is deleted and
    the track retried once from its stream URL. A failed direct stream
    gets one bounded background probe, so the sanitized server error (e.g.
    a missing file) surfaces in `State.Error` without delaying startup.
  - Silent endings (`silence.go`): pausing, or cueing paused, decodes the
    whole track in the background with a second mpv (`--ao=pcm`) to find where
    its sound ends, downloading it into the cache first if needed. Resuming
    past that point advances as at a natural end of file. If the result isn't
    in yet, the decoded length disagrees with mpv's duration, or nothing
    follows, it resumes normally. Uninterrupted playback never skips. The
    second mpv only ever gets a cache path, as a stream URL in its arguments
    would expose the token.
  - ReplayGain track tags are honoured via mpv (`--replaygain=track`).
    Clipping is prevented by lowering the gain, and untagged files fall
    back to 0 dB, so they are never attenuated
  - mpv cannot outlive gmusic, even after a hard crash: it is spawned with
    `Pdeathsig` from a locked OS thread held until it is reaped (the signal
    follows the forking thread, not the process), and its IPC socket is
    unlinked as soon as the player has connected
- `internal/ui/` — the Gio window:
  - Playlist sidebar and track table. Rows play on click, and each has
    loved/rating edits and a queue-to-play-next action.
  - Transport bar, and a window title that follows playback (▶/⏸ + current
    track, app name when idle).
  - Search overlay: debounced track search with Play/Queue actions per
    result. The sidebar icon, Ctrl+K, Ctrl+F or / open it.
  - Mix config overlay: the mix's weight sliders, opened from the mix
    view's header.
  - Row lists scroll a whole row per wheel notch, and editors get Ctrl word
    motion and deletion. Both come from `chameth.com/x/ui/gio`, since Gio
    lacks them

## Key details

- Gio UI (`gioui.org` v0.10.3) is the GUI toolkit — requires CGO and
  platform graphics libraries to build
- Single instance per OS user (`internal/singleinstance/`): the first
  launch owns an exclusive flock on `gmusic.lock` under
  `$XDG_RUNTIME_DIR/gmusic` (fallback: the private config dir) and serves a
  `raise` protocol on `gmusic.sock` beside it; a second launch detects the
  held lock, notifies with a bounded wait and exits before config load, UI
  or player construction. Only the lock owner ever unlinks the socket file
  (so crash leftovers are provably stale) and the lock file is never
  unlinked (unlinked-inode race). Activation goes from `App.Raise` through
  `App.pendingRaise` to the window loop, which calls Gio's
  `window.Perform(ActionRaise)`: raised and focused on X11, a silent no-op
  on Wayland (Gio's Wayland backend implements only `ActionClose`).
  Requests arriving before the window exists wait for its first event;
  `ui.App.Run` exits via `os.Exit`, so the
  lock relies on the kernel releasing it at process death rather than on
  `main`'s deferred cleanup
- SIGTERM/SIGINT/SIGHUP call `App.shutdown` directly from a goroutine started
  by `Run`, not through the window, so they work before the window exists; a
  second signal exits immediately, skipping the rest of the shutdown. SIGHUP
  stays ignored when it was already, so `nohup gmusic` keeps running
- The UI thread owns all widgets (`internal/ui`); server/player goroutines
  only mutate the mutex-guarded `state` struct and call
  `window.Invalidate()`; frames copy the state out under the lock
- Every async operation is sequenced (`connectSeq`, `playlistsSeq`,
  `tracksSeq`, `playSeq`, `searchSeq`, plus the play-next pump's strict
  FIFO): a stale response never overwrites a newer one.
  Playback additionally captures the connection generation (`gen`, bumped on
  every successful connect) so a reconnect drops whatever an older client
  was resolving, and credentials are only persisted after a successful Ping.
  A successful connect commits client, generation, credentials and the
  session reset (stream-URL cache, playlists, selection, tracks) under one
  lock, and the selection is tracked by playlist ID so refreshes survive
  reorders. All player programme handovers (Play, Cue, the media-key queue
  restart, play-next appends) run under `handoverMu` with their staleness
  checks inside the same critical section, so a check that passed cannot be
  overtaken by a handover that lands first; the state lock is never held
  across the blocking mpv IPC
- The track table's play count, rating, loved mark and album track
  position come from `getPlaylist` entries and library scans, displayed
  verbatim. Play count and album position are purely server-driven: nothing
  in the UI derives or bumps them. Rating and loved edits apply
  optimistically (see the transport bar edits below). The transport bar
  shows the same metadata for the playing track when the session has it
  (`snapshot.curMeta`/`curMetaOK`, resolved alongside the album art)
- Current-track album art (sidebar bottom) is resolved from the playing
  track's `coverArt`/`albumId` metadata (session-wide `metaByID` index,
  merged over on every track load), fetched with a sequenced
  request (artSeq + generation; a newer fetch or reconnect drops stale
  results), decoded off the UI thread, FIFO-cached (`artCache`) with a
  per-cover failure backoff — cosmetic failures never reach the transport
  error bar. Each fetched cover is also kept as a JPEG under the cache
  dir's `art/` (named by a hash of server + cover id, reused rather than
  rewritten, least recently used pruned) for MPRIS's `mpris:artUrl`;
  every `invalidate` wakes a pump that republishes MPRIS state, so
  rating edits and scans reach desktop clients too
- Stream URLs are resolved once per track when play is pressed (cached in
  `urlCache`) and the whole queue is handed to the player in one call; the
  buffering/prefetch strategy lives entirely in `internal/player`
- Temporary play-next tracks (`internal/ui/playnext.go`): the track
  table's per-row "+" action and the search overlay's Queue button append
  tracks to the player's run through one pump goroutine, in click order.
  The pump is generation-guarded, so a reconnect drops stale appends, and
  play-sequence-guarded, so an append superseded by a later Play/Cue is
  rejected. Appends into a programme the live session does not own are
  dropped. A queued-only programme (empty source) becomes the live
  session's queue, with no playlist origin, at append time. The
  pending run renders above the centered sidebar album art ("In the queue",
  capped rows + "+N more"). Queued tracks join the session `metaByID`
  index (no revision bump), so album art, the transport bar's
  heart/stars, and edits treat them like any other track — and playlist
  refetches merge over the index instead of wiping them. All
  current-track consumers read `State.Current`/`HasNext` (strict gate) or
  `currentOrParkedTrack` (transport text, MPRIS metadata: keeps showing
  the interrupted temp track / parked source entry after Stop); the
  window title follows `Current`
- The search overlay (`internal/ui/search.go`): the sidebar search icon,
  Ctrl+K, Ctrl+F or / open it over the online browser and focus its
  field (never while a text field has focus); typing is debounced (250 ms)
  before hitting `SearchTracks`, Enter searches immediately, Escape closes. Each
  query's sequence + generation token is assigned when it is scheduled, not
  when the debounce fires, so an edit clears the displayed results at once
  and a close or reconnect cancels the pending dispatch and the in-flight
  request; a newer query or a reconnect drops older results wholesale (a
  stale response never clears a newer request's loading flag), and a reopen
  with retained text re-searches it. Each result has explicit Play
  (single-track queue replaces the source
  programme, commits no playlist identity, consumes a pending startup
  restore, closes the overlay) and Queue (appends to the run, overlay
  stays open) actions; both act on the frame's rendered snapshot (track +
  generation), never on async-mutated live indices. Ad-hoc session inserts
  (search results about to play or queue) merge into the metadata index
  without overwriting entries the session already knows
- Overlays are modal, one at a time, and share `layoutOverlay`/`layoutDialog`:
  Escape or a press on the dim backdrop closes them, as does the connection
  form appearing (they don't return when it's dismissed). The backdrop and the
  panel's placement over it are x's `gio.Modal`, which keeps presses and wheel
  scrolls from the browser beneath. While
  one is up Tab cycles through the panel's own widgets and any focus outside
  them is dropped. Global shortcuts stand down while one is up, so Space
  activates the focused button there
- Keyboard focus (`internal/ui/focus.go`): Tab is claimed in the browser and
  overlays, never left to Gio's traversal, which walks every clickable in paint
  order and only reaches list rows that happen to be laid out. The browser's
  order is fixed in `browserTabOrder`, filtered to the stops the last frame
  laid out enabled (`markStop`); the sidebar list and the track table (the
  mix's too) are one stop each, entered at the selected playlist and at the
  row last focused (else the playing row), with arrows, Page Up/Down and
  Home/End moving between rows and across a row's controls. Table focus
  follows its track by ID when rows shift (the mix advancing) or are rebuilt
  (their count changed), as Gio drops focus from a dead widget. Moving
  focus scrolls its target into view first, and Tab carries on from the last
  stop when scrolling has dropped focus (Gio drops it from widgets a frame
  doesn't lay out). The form keeps Gio's traversal and focuses its first empty
  field when it appears; closing an overlay or the settings form returns focus
  to where it was in the browser. Focused rows and text buttons take an accent
  ring, small controls, fields and sliders the selection tint. Space stays
  play/pause in the browser even over a focused button; Enter activates it
- The mix (`internal/ui/mix.go`) is a synthetic sidebar row, not a playlist:
  `mixSelected` stands in for a selection and `playMix`, committed with the
  programme handovers under `handoverMu`, marks the queue as extendable. Each
  session scans the library at connect and hourly (`search3` with an empty
  query); a failed refresh keeps the previous snapshot. A scan also refreshes
  the tracks the session already knows in `metaByID` and the table rows, so a
  rating or play count changed elsewhere reaches the mix's rows. It keeps known
  descriptive fields it leaves blank, and any rating or loved field with an edit
  in flight since it began (`scanEdits`), whose response may predate the edit.
  Player snapshots wake
  one refill pump, which keeps `mixLookahead` generated tracks after the
  cursor, chaining from the queue's end. It replaces that tail when it no longer
  reflects the listener: when a play-next track first starts, so the mix follows
  what was actually played (Previous back into a run keeps the tail, as it
  holds the source tracks stepped back from), or once a weight slider settles.
  Every track that plays starts its cooldown, whichever programme it came from.
  Those local marks last for the session; each scan also merges the server's `played` time, so
  recorded plays stay cooling across restarts and include other clients. The
  newer time wins, and missing, unreadable or future values are ignored. Resume
  records only that a mix was playing (`Resume.Mix`): startup reselects the row
  and cues nothing. The weight sliders live in the mix config overlay, which
  also closes if the mix stops being selected. Each slider is a Tab stop
  (focused on press too) that the arrow keys step on a grid through Off and
  neutral. Their events are drained every frame, and a move settles on its own
  timer, so closing it mid-debounce loses nothing. While a live mix plays, the view lists the last
  few tracks, the current one and the generated tail, derived from the player
  state on each frame (`newMixQueue`). They use the playlist's track table: rows resolve
  through `metaByID`, so edits need no row bookkeeping, and clicks act on the
  rows the previous frame drew (`App.shown`), as a mix's rows shift when it
  advances. Clicking a row plays that track, keeping the history behind it and
  generating a new tail from it. The history is `State.Played`, which the
  player also walks for Previous, so the list and the command agree: drained
  runs stay in `State.PlayNextPlayed`, placed by the source index they played
  before, for every programme
- Scrobbling keys off the player's `State.PlaySeq` (bumped once per file
  load the player starts): any change is a new play occurrence — now-playing
  (`scrobble`, submission=false) fires once the track actually plays,
  and the play is recorded (submission=true) once actually listened to for
  min(50% duration, 4 minutes), tracks ≤30s ineligible. Both
  carry the time the play first actually played, which pauses, seeks and
  retries keep. Listening credit is
  position advance that does not outrun elapsed wall time, so seeks, pauses
  and wake-from-sleep jumps earn nothing; submissions retry throttled while
  the play is current, are dropped when superseded or across a reconnect
  (`playGen` binds scrobbling to the session that resolved the queue)
- The transport bar's loved heart and rating stars are editable for the
  playing track (gated on the queue belonging to the live session). Edits
  apply optimistically to the session metadata index and the visible table
  rows, are sequenced per track/field (`editSeq` + generation) so stale results are dropped
  wholesale, and revert on rejection — never clobbering a track-list
  refetch that landed meanwhile (an accepted edit re-applies just its
  field on top of the fresher rows); failures surface in the transport bar
- Volume slider changes are debounced (150 ms) before reaching mpv and
  again (1 s) before persisting to the state file; debounce timers are stopped
  during shutdown so no save outlives the window. All config and state saves are
  serialized through one lock and snapshot the newest state while holding
  it, and save failures surface in the transport bar, not just the log
- Playback position persistence (`internal/ui/resume.go`): player
  snapshots update the resume record only while the live session owns the
  queue and its playlist origin is known. That origin is `playPlaylist`,
  committed at handover time, since the queue outlives sidebar selections.
  Nothing is recorded while a temporary play-next run is active
  (`ps.PlayNextActive`, which survives a stop mid-run, unlike `Current`'s
  temp flag). During the run `Queue[Index]` is not loaded and the source
  cursor has not played, so recording it would corrupt the source's
  resume point. The startup restore likewise stands down over an armed
  run. Position-only
  saves are throttled; playlist/track changes flush immediately; shutdown
  folds the player's freshest snapshot into the final flush. On the next
  startup the record restores only for a matching server+account, only
  while the player has no queue yet (a reconnect never interrupts running
  playback), and only if the saved track still sits at its saved index —
  otherwise the cue resets to the playlist start; a vanished playlist
  skips the restore. The cued handover goes through `cueQueue`
  (`player.Cue`), paused, sequenced like `playFrom` (playSeq + generation)
- Missing mpv is not fatal: `player.New` failure shows an install hint in
  the transport bar while connection and browsing keep working; pressing
  play retries the constructor (installed-while-running)
- Stream URLs embed auth tokens, so every error shown or logged goes
  through `sanitizeErr`/`redactURLs`; never log config contents or URLs
- The connection form doubles as first-run view and settings (the settings
  cog beside the playlist refresh in the sidebar header, Escape closes when
  online)
- Transport icons are hand-drawn vectors (`internal/ui/icons.go`), not font
  glyphs or an icon dependency
