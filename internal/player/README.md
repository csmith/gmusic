# internal/player

Audio playback for the gmusic MVP: drives an **mpv subprocess** over its JSON
IPC unix socket, with a **hybrid disk prefetch cache** — the current track
streams straight from its URL. Once mpv reports that stream buffered, the
next two queue tracks download one at a time to a size-bounded local cache.
Track transitions prefer the cached file. Stdlib only, Linux only. No audio device required for tests
(`--ao=null` is injectable via the unexported `seams`).

## Public API (fixed contract for the GUI)

```go
type Track   struct{ ID, Title, Artist, Album string; Duration int; URL string }
type State   struct{ Queue []Track; Index int; Playing, Paused, Loading bool;
                     Position, Duration, Volume float64; Error string }
type Options struct{ CacheDir, MPVPath string; Volume float64 }

New(ctx context.Context, opts Options) (*Player, error)
(*Player) Play(ctx context.Context, tracks []Track, index int) error // replace queue
(*Player) Pause(ctx context.Context) error                           // toggle
(*Player) Next(ctx context.Context) error                            // no-op at end of queue
(*Player) Previous(ctx context.Context) error                        // back one, or restart first
(*Player) Restart(ctx context.Context) error                         // resume a stopped programme, keeping its history
(*Player) SetVolume(ctx context.Context, volume float64) error       // clamped [0,100]
(*Player) Snapshot() State
(*Player) Updates() <-chan struct{}                                  // coalesced tokens
(*Player) Close() error
```

### State semantics

- `Loading` — true from `Play`/transition until mpv reports file-loaded (GUI spinner).
- `Playing` — true from file-loaded until natural end or replacement; stays
  true while `Paused`; false when idle (end of queue).
- `Position`/`Duration` — seconds in current track; 0 when idle.
- `Error` — sanitized last playback failure: never a URL, token, credential,
  host or local path (`[redacted]`/`[conn]`/`[path]` markers instead).
  Cleared on next successful load. Prefetch failures are deliberately not
  surfaced (URL streaming still works).

### Responsiveness

All mutating methods are bounded by `ctx`: requests serialize onto one engine
goroutine, so the GUI never blocks longer than its context allows
(`context.DeadlineExceeded`; an issued action still applies). `Snapshot` and
`Updates` are wait-free. `Updates` never holds more than one pending token —
after a token, re-read `Snapshot`. Channel closes on `Close`. Options zero
values: `CacheDir` → `os.UserCacheDir()/gmusic/audio`, `MPVPath` → `"mpv"`
via `$PATH` (New fails fast if missing); `Volume` is clamped to [0, 100]
exactly like `SetVolume` — 0 means muted and survives restarts.

## Design notes

- **Engine (actor) goroutine** owns all state and all mpv commands. API calls
  enqueue closures; the IPC reader, prefetch completions, process exit and
  EOF advances all flow through one FIFO event queue — no stale async actions.
- **request_id correlation**: every command carries an id; replies are
  matched, stale replies dropped. The reply always wins over queued events
  (mpv emits loadfile's reply before the resulting file-loaded).
- **EOF discipline**: only `end-file` reason `"eof"` advances the queue, at
  most once per file (`eofConsumed`), never while a replacement load is in
  flight (`loadPending`), and EOFs arriving during a command round-trip are
  deferred — a stale mpv `idle` event parked behind a deferred EOF never
  blocks the advance or clears the in-flight marker. stop/redirect/error
  reasons never skip tracks. Track switches zero `Position`/`Duration`
  together with `Index`.
- **Prefetch**: next 2 tracks, sequentially, held until the playing remote
  stream is buffered (`demuxer-cache-idle`), ≤96MiB each, 10min/attempt, 4 attempts with
  exponential backoff (0.75s→10s) for transient failures (network, HTTP
  408/429/5xx); 4xx and size violations are permanent. Written atomically
  into `files/<key>` via a dot-prefixed temporary file beside it. New generation cancels the old
  on every queue change.
- **Cache identity**: sha256 over scheme+userinfo+host+path+query minus auth
  params (`s`, `t`, `token`, `salt`, `password`, `p`, `jwt`, …) — survives
  navidrome's fresh salt/token per `StreamURL` call while isolating servers,
  users, tracks and transcoding params. Filenames are bare digests.
- **Bounds**: cache total ≤512MiB, LRU-evicted (mtime recency), active track
  never evicted; partials over an hour old cleaned at startup. mpv buffers up to
  ~300s of readahead — pinned explicitly via `--cache-secs`/`--demuxer-readahead-secs`
  (confirmed against mpv 0.41: the readahead default is 1s for non-cached
  playback and `--cache-secs` defaults to ~100 hours, so the effective target
  is the max of the two) and memory-capped at 64MiB fwd / 32MiB back; 64MiB
  holds 300s of even lossless audio, so the byte bound stays the cap.
- **Child lifetime**: mpv cannot outlive its parent, even after a SIGKILL. It
  is spawned with `Pdeathsig` from a locked OS thread held until it is reaped
  (the signal follows the forking thread, not the process). The IPC socket is
  unlinked as soon as the player has connected, so a crash leaves no file.
- **Privacy**: mpv stdout/stderr are discarded. The IPC socket lives in
  `XDG_RUNTIME_DIR` (fallback: private 0700 temp dir) until connected.
  Errors are sanitized everywhere: no `%w` of `*url.Error` or raw mpv
  strings, and transport/resolver errors (`dial tcp: lookup host: …`) are
  redacted too.

## Tests

- `go test -race ./internal/player` — unit tests use a fake mpv (in-memory
  `net.Pipe` IPC + scripted events) plus httptest servers. They cover
  playback semantics (e.g. EOF/stop/error handling), sanitization, crash
  handling, concurrent API stress and the prefetch cache.
- Real-mpv integration smoke tests (`integration_test.go`, auto-skip when no
  mpv; `GMUSIC_TEST_MPV` overrides binary, `-short` skips): generated WAVs
  served over httptest with `--ao=null` injected through the seams.
  Verified against mpv 0.41.0: play (real HTTP stream), mute applied at
  startup from `Options.Volume` 0, pause stalls position, volume round-trip,
  next, natural EOF ends queue, prefetch downloads t1/t2 exactly once and
  both subsequent transitions are cache hits (server hit count stays 2),
  teardown reaps mpv and removes the socket. Unit regressions cover the
  configured readahead flags, a saved mute (0 / negative) surviving New,
  Close joining in-flight downloads (no temporary file outlives the player) and
  DNS-form connection errors redacting the host name.

## Caveats (MVP)

- mpv crash surfaces a sanitized `State.Error`; no auto-restart.
- `Next` at the last track is a no-op (GUI detects via `Snapshot`); no wrap.
- Cache identity ignores auth query params by design; two different renditions
  distinguishable only via auth params would collide (include them in
  transcoding params like `maxBitRate`/`format` instead).
- `Previous` on track 0 restarts the current track (no seek memory).
- Updates channel assumes a single consumer (GUI).
