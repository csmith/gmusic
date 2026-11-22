package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/csmith/config"

	"chameth.com/gmusic/internal/mix"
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
	// Mix holds the user's mix weights; nil until they first adjust one.
	Mix *mix.Weights `json:"mix,omitempty"`
}

// Resume records where playback stood when the app last closed: which
// playlist, which track (by playlist index and server track id, so a
// reorder is detectable) and how many seconds into it. Written by the UI
// as playback progresses; on the next startup the UI cues the same spot
// paused — never auto-playing. A record with Mix set was made while the mix
// was playing: only that fact is restored, by selecting the mix again.
type Resume struct {
	ServerURL    string  `json:"server_url"`
	Username     string  `json:"username"`
	PlaylistID   string  `json:"playlist_id"`
	TrackIndex   int     `json:"track_index"`
	TrackID      string  `json:"track_id"`
	PositionSecs float64 `json:"position_secs"`
	Mix          bool    `json:"mix,omitempty"`
}

// Default returns the configuration used when no config file exists.
func Default() Config {
	return Config{Volume: DefaultVolume}
}

// Store loads and saves the config file, $XDG_CONFIG_HOME/gmusic/config.yml
// (or ~/.config/gmusic/config.yml).
type Store struct {
	c *config.Config
}

// Open resolves the config file's location without touching the disk.
func Open() (*Store, error) {
	c, err := config.New(config.DirectoryName("gmusic"), config.FileName(fileName))
	if err != nil {
		return nil, fmt.Errorf("config: resolve user config dir: %w", err)
	}
	return &Store{c: c}, nil
}

const (
	fileName       = "config.yml"
	legacyFileName = "config.json"
)

// Load reads the config. A missing file is not an error: the defaults
// (including Volume 70) are returned instead. A config.json left by an older
// version is converted to the new file and removed on the first load.
func (s *Store) Load() (Config, error) {
	if err := s.migrate(); err != nil {
		return Config{}, err
	}
	cfg := Default()
	if err := s.c.Load(&cfg); err != nil {
		return Config{}, fmt.Errorf("config: load: %w", err)
	}
	return cfg, nil
}

// Save writes cfg atomically and restrictively: the directory is created or
// tightened to mode 0700, even if it already exists, and the file is always
// written with mode 0600 regardless of umask.
func (s *Store) Save(cfg Config) error {
	dir := s.c.Directory()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: create %s: %w", dir, err)
	}
	// MkdirAll filters the mode through the umask and leaves existing
	// directories untouched; chmod guarantees privacy in both cases.
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("config: secure %s: %w", dir, err)
	}
	if err := s.c.Save(cfg); err != nil {
		return fmt.Errorf("config: save: %w", err)
	}
	return nil
}

// migrate converts config.json into config.yml when only the former exists.
func (s *Store) migrate() error {
	dir := s.c.Directory()
	if _, err := os.Stat(filepath.Join(dir, fileName)); !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	legacy := filepath.Join(dir, legacyFileName)
	data, err := os.ReadFile(legacy)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config: read %s: %w", legacy, err)
	}
	cfg := Default()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("config: parse %s: %w", legacy, err)
	}
	if err := s.Save(cfg); err != nil {
		return err
	}
	if err := os.Remove(legacy); err != nil {
		return fmt.Errorf("config: remove %s: %w", legacy, err)
	}
	return nil
}
