// Package config loads and stores the gmusic user configuration.
//
// Credentials are stored in plaintext by explicit user choice, so Save
// enforces restrictive permissions: the parent directory is 0700 and the
// config file itself is 0600. Writes are atomic (write to a temporary file
// in the same directory, fsync, then rename over the target) so a crash can
// never leave a half-written config behind.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// DefaultVolume is applied when no configuration exists yet.
const DefaultVolume = 70

// Config holds the gmusic application settings.
type Config struct {
	ServerURL string  `json:"server_url"`
	Username  string  `json:"username"`
	Password  string  `json:"password"`
	Volume    float64 `json:"volume"`
	// Resume is the playback position to restore at the next startup, or
	// nil when nothing was ever played. It carries its own server URL and
	// username: a record is only restored for the account it was made
	// under, so it can never leak across servers or accounts.
	Resume *Resume `json:"resume,omitempty"`
}

// Resume records where playback stood when the app last closed: which
// playlist, which track (by playlist index and server track id, so a
// reorder is detectable) and how many seconds into it. Written by the UI
// as playback progresses; on the next startup the UI cues the same spot
// paused — never auto-playing.
type Resume struct {
	ServerURL    string  `json:"server_url"`
	Username     string  `json:"username"`
	PlaylistID   string  `json:"playlist_id"`
	TrackIndex   int     `json:"track_index"`
	TrackID      string  `json:"track_id"`
	PositionSecs float64 `json:"position_secs"`
}

// Default returns the configuration used when no config file exists.
func Default() Config {
	return Config{Volume: DefaultVolume}
}

// DefaultPath returns the platform-specific location of the config file,
// e.g. $XDG_CONFIG_HOME/gmusic/config.json on Linux.
func DefaultPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("config: resolve user config dir: %w", err)
	}
	return filepath.Join(base, "gmusic", "config.json"), nil
}

// Load reads the config stored at path. A missing file is not an error: the
// defaults (including Volume 70) are returned instead. Any other read or
// parse failure is reported.
func Load(path string) (Config, error) {
	cfg := Default()

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return cfg, nil
		}
		return Config{}, fmt.Errorf("config: read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("config: parse %s: %w", path, err)
	}
	return cfg, nil
}

// Save writes cfg to path atomically and restrictively. The parent directory
// is created (or tightened, if it already exists) to mode 0700, and the file
// is always written with mode 0600 regardless of umask.
func Save(path string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: create %s: %w", dir, err)
	}
	// MkdirAll filters the mode through the umask and leaves existing
	// directories untouched; chmod guarantees privacy in both cases.
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("config: secure %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("config: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename below has succeeded

	// CreateTemp already uses 0600; the explicit chmod keeps the guarantee
	// even if that ever changes.
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("config: secure temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("config: write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("config: sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("config: close: %w", err)
	}

	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("config: replace %s: %w", path, err)
	}
	// Flush the directory entry so the rename itself survives a crash.
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}
