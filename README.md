# gmusic

> [!CAUTION]
> This code was written entirely by LLMs and hasn't been reviewed by a
> human. I think it's worth releasing because it does something useful,
> and I use it regularly myself. It works for how I use it, but I offer
> no guarantees beyond that.

A native Gio UI for [Navidrome](https://www.navidrome.org) music servers:
browse your playlists and play them through local mpv playback in a single
1100×720 desktop window.

![](./screenshots/mix.png?raw=true)

## Features

- Playlist sidebar with refresh, showing track counts and total duration
- Track table with Title / Artist / Album, clickable loved hearts and star
  ratings, play count and duration. The album column includes the track's
  position within the album ("Wavetable #3", with a muted number). Click
  elsewhere on a row to play it, or hit the "+" at the end of a row to
  queue that track to play next. Queued tracks play before the playlist
  resumes where it left off; they are listed as "In the queue" above the
  sidebar's album art and never persisted. Wheel scrolling moves roughly
  one row per notch. The Play button starts the loaded playlist from the top.
  Metadata comes from the server; explicit love/rating edits appear
  immediately and revert if rejected. Play counts are never bumped locally
- Search: the sidebar's search icon, Ctrl+K, Ctrl+F or / opens a search
  overlay (Escape closes); typing searches the server's library after a
  short pause in typing, and each result has explicit Play (replaces the
  playing queue with that track) and Queue (adds it to the play-next run)
  actions
- Mix: the row at the top of the sidebar plays an endless mix of the whole
  library, generated as it goes. Tracks are picked at random, weighted by
  rating, play count, album position and how well they follow the last track
  played, and don't repeat for 6 hours. Selecting the row shows the last few
  tracks, the current one and those coming up while the mix plays; the
  sliders button in its header opens a slider for each weight, from Off
  through 0.1 to 10. Moving a slider only changes the upcoming tracks it
  affects, and pressing Play draws a new mix
- The window title follows playback — ▶ or ⏸ plus the current track's
  name and artist (a queued temp track when that is what plays) — and
  shows the plain app name when nothing is playing
- Transport bar: previous / play-pause / next, position and duration, the
  current track's loved heart and star rating as reported by the server
  (both editable as full-size hover-lit buttons), and a volume slider that
  is debounced to mpv and persisted
- Keyboard: Tab moves between the sidebar, the track table and the
  controls, each list counting as one stop; the arrow keys (with Page Up/Down
  and Home/End) move within a list and across a track's heart, stars and
  queue action, and adjust the focused volume slider. Enter activates what
  has focus, and Space toggles play/pause while browsing
- Connection form on first run (and via the settings cog beside the
  playlist refresh): server URL, username and a masked password;
  credentials are only written to the private config file after the server
  has answered a successful Ping
- Playback resolves each track's stream URL once and hands the whole queue
  to the player, which streams through mpv with look-ahead caching
- ReplayGain track tags are applied when a file carries them, with
  clipping prevented by lowering the gain; files without tags play at
  unity gain
- Navidrome scrobbling: every play is announced as "now playing" when it
  starts and recorded once it has actually been listened to for min(50% of
  its duration, 4 minutes) — only tracks longer than 30 seconds count, and
  seeking or pausing never earns listening time
- The current track's album art sits at the bottom of the sidebar, fetched
  asynchronously from the server, decoded off the UI thread, and cached; a
  quiet placeholder shows while it loads, when the art is unknown, or when
  the server cannot serve it
- Global media keys via MPRIS: play / pause / stop / next /
  previous work system-wide (desktop shells and `playerctl`), which also
  see the current track's title, artist, album, rating and cover. Other
  apps can also rate tracks over D-Bus: `com.chameth.gmusic.Rating`'s
  `SetRating(trackid o, rating i)` on the MPRIS object takes a published
  `mpris:trackid` and 0–5 stars (0 clears the rating)
- Resume: the playback position is remembered per server account — the
  next start reconnects, opens that playlist and cues the same track and
  position, paused, waiting for you; nothing ever auto-plays. If the
  playlist changed and the saved track is no longer at its saved index,
  playback cues at the playlist start instead. Temporary play-next tracks
  never write into the saved position: it keeps pointing at the playlist
  the run interrupted. If a mix was playing, the next start selects the mix
  again, ready to start a new one

## Requirements

- Go 1.27+
- CGO and the Gio Linux development dependencies (Wayland/X11 headers)
- [mpv](https://mpv.io) on `$PATH` for playback

## Installing dependencies

Gio on Linux needs the platform graphics/input dev packages:

```sh
# Debian / Ubuntu
sudo apt install libwayland-dev libx11-dev libxkbcommon-dev libx11-xcb-dev libgl1-mesa-dev

# Fedora
sudo dnf install wayland-devel libX11-devel libxkbcommon-devel mesa-libGL-devel

# Arch
sudo pacman -S wayland libx11 libxkbcommon mesa
```

mpv itself:

```sh
sudo pacman -S mpv          # Arch
sudo apt install mpv        # Debian / Ubuntu
sudo dnf install mpv        # Fedora
```

gmusic looks mpv up on `$PATH` when it starts playing. If it is missing the
connection and playlist browsing keep working; the transport bar shows an
install hint and playback retries the next time you press play.

## Running

```sh
make install
```

This builds gmusic and installs the binary, with a desktop entry and icon,
under `~/.local` (or `PREFIX`), so it can be started from your launcher or
as `gmusic`. A plain `go build` or `go run .` lacks the app ID the desktop
entry is matched by, so its window gets no icon.

Only one instance runs per user: launching gmusic again while it is up
asks the running window to raise itself and exits immediately, before
touching the config or playback. Activation works on X11; on Wayland, Gio
cannot raise or focus a window, so there the second launch just exits and
the existing window stays where it is (still playing).

## Configuration

Credentials are stored in a private YAML file:

```
~/.config/gmusic/config.yml      ($XDG_CONFIG_HOME is honoured)
```

```yaml
server_url: https://music.example.com
username: chris
password: "…"
volume: 70
```

The file is written atomically with `0600` permissions inside a `0700`
directory, but the password **is plaintext** — anyone who can read your home
directory can read it. Use a dedicated Navidrome account, and keep `$XDG_CONFIG_HOME/gmusic`
out of backups you don't encrypt. Volume is on the 0–100 scale mpv uses.

## Verification

```sh
make verify   # build, vet, staticcheck, gofmt check, test (never rewrites files)
make test     # go test ./...
make fmt      # gofmt -w (formatting fixes are not part of verify)
```

## Caveats and non-goals

- Playback is streaming: mpv buffers roughly five minutes of audio ahead,
  hard-capped at 64 MiB in memory, and the player prefetches the next two
  queue tracks to disk (up to 96 MiB each); seeking far ahead depends on
  the server's transcoding and network speed.
- When the server answers a stream with a Subsonic JSON error envelope
  (for example a file that is missing on the server), gmusic shows the
  server's own error message in the transport bar instead of a cryptic
  decode failure, and the JSON is never cached as if it were audio.
- The stream cache lives in `~/.cache/gmusic` and is capped at 512 MiB with
  least-recently-used eviction (the track currently playing is kept).
- Playlists are read-only: creating, editing or reordering is left to the
  Navidrome web UI.
- No gapless-crossfade tricks.
- Media keys use the session D-Bus (MPRIS); without one gmusic logs a
  warning and runs without them. MPRIS support is one-way control: no
  seeking (`CanSeek` is false) and volume is published but read-only.
  Stop halts playback and reports Stopped while retaining the queue; the
  media-key Play then restarts it at the stopped track. Published
  metadata contains only title/artist/album/duration/rating and a
  `file://` URL to a copy of the cover in gmusic's cache directory (the
  least recently used are pruned) — never stream or cover URLs, which
  carry auth tokens.
