# gmusic

> [!CAUTION]
> This code was written entirely by LLMs and hasn't been reviewed by a
> human. I think it's worth releasing because it does something useful,
> and I use it regularly myself. It works for how I use it, but I offer
> no guarantees beyond that.

A Linux desktop client for [Navidrome](https://www.navidrome.org) music
servers. It browses your playlists and plays them through
[mpv](https://mpv.io).

![](./screenshots/mix.png?raw=true)

## Features

- Browse and play your Navidrome playlists
- Search the library, then play a result or queue it
- Queue tracks to play next without losing your place in the playlist
- An endless mix of the whole library: random picks weighted by things like
  rating and play count, avoiding anything played in the last 6 hours. The
  weights are adjustable
- Love and rate tracks
- Scrobbles to Navidrome once half a track, or four minutes of it, has been
  listened to
- Album art for the current track
- ReplayGain
- Media keys and desktop integration through MPRIS (e.g. `playerctl`)
- Other apps can rate tracks over D-Bus
  (`com.chameth.gmusic.Rating.SetRating`)
- Resumes a playlist where you left off: the next start cues the same track
  and position, paused
- Keyboard navigation (e.g. Space to play or pause, Ctrl+K to search)

## Installing

On Arch, install the `gmusic` package from the
`packages.main.git.yak-wall.ts.net` pacman repository:

```ini
[packages.main.git.yak-wall.ts.net]
SigLevel = Required
Server = https://git.yak-wall.ts.net/api/packages/packages/arch/main/$arch
```

The repository's signing key is at
`https://git.yak-wall.ts.net/api/packages/packages/arch/repository.key`.

gmusic runs on Linux, with X11 or Wayland, and plays through mpv. Without
mpv you can still browse, but not play.

Only one instance runs per user. Launching gmusic again raises the existing
window on X11. On Wayland it just exits.

## Configuration

On first run gmusic asks for your server URL, username and password, and
saves them to `~/.config/gmusic/config.yml` (or under `$XDG_CONFIG_HOME`).
The cog in the sidebar reopens that form.

The password is stored in plaintext. The file is readable only by your
user, but consider using a dedicated Navidrome account.

To keep the password out of `config.yml`, put it in a file of its own and
point `password_file` at it:

```yaml
server_url: https://music.example.com
username: alice
password_file: /home/alice/.secrets/navidrome
```

gmusic reads the password from that file at startup (a trailing newline is
ignored) and never writes a `password` back into `config.yml`.

gmusic only writes `config.yml` when you change a setting. What it remembers
by itself, like the volume and where playback stopped, goes in
`~/.local/state/gmusic/state.yml` (or under `$XDG_STATE_HOME`).

## Development

Building needs Go 1.27 or newer, with CGO, and the libraries
[Gio needs to build](https://gioui.org/doc/install/linux):

```sh
# Debian / Ubuntu
sudo apt install gcc pkg-config libwayland-dev libx11-dev libx11-xcb-dev \
    libxkbcommon-x11-dev libgles2-mesa-dev libegl1-mesa-dev libffi-dev \
    libxcursor-dev libvulkan-dev mpv

# Fedora
sudo dnf install gcc pkg-config wayland-devel libX11-devel \
    libxkbcommon-x11-devel mesa-libGLES-devel mesa-libEGL-devel \
    libXcursor-devel vulkan-headers mpv

# Arch
sudo pacman -S gcc pkgconf wayland libx11 libxkbcommon-x11 libxcursor \
    libglvnd vulkan-headers mpv
```

```sh
make build    # build the binary in the checkout
make verify   # build, vet, staticcheck, gofmt check, test
make test     # go test ./...
```

`make verify` needs [staticcheck](https://staticcheck.dev) installed.

## Limitations

- Playlists are read-only. Edit them in Navidrome's web UI
- Online only: there is no offline library
