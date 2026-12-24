# Changelog

## Unreleased

- Keep the volume and playback position in `~/.local/state/gmusic/state.yml`,
  so `config.yml` only changes when a setting does
- Scrobbles are now timestamped when playback started, not when they were sent
- Unpausing a track with only silence left goes straight to the next one
- Skipping to a shorter track no longer scrobbles it straight away

## v1.0.0 - 2026-11-29

_Initial release_