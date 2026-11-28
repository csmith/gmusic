package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/csmith/config"

	"chameth.com/gmusic/internal/mix"
)

// DefaultVolume is applied when no configuration exists yet.
const DefaultVolume = 70

// Config holds the gmusic application settings.
type Config struct {
	ServerURL string `json:"server_url"`
	Username  string `json:"username"`
	Password  string `json:"password,omitempty"`
	// PasswordFile, when set, is the path of a file holding just the password. It
	// takes the place of Password, which is then never saved.
	PasswordFile string  `json:"password_file,omitempty"`
	Volume       float64 `json:"volume"`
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
	c, err := config.New(config.DirectoryName("gmusic"))
	if err != nil {
		return nil, fmt.Errorf("config: resolve user config dir: %w", err)
	}
	return &Store{c: c}, nil
}

// Load reads the config. A missing file is not an error: the defaults
// (including Volume 70) are returned instead.
func (s *Store) Load() (Config, error) {
	cfg := Default()
	if err := s.c.Load(&cfg); err != nil {
		return Config{}, fmt.Errorf("config: load: %w", err)
	}
	return cfg, nil
}

// FilePassword reads the password from PasswordFile, ignoring a trailing
// newline.
func (c Config) FilePassword() (string, error) {
	b, err := os.ReadFile(c.PasswordFile)
	if err != nil {
		return "", fmt.Errorf("reading password file: %w", err)
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r"), nil
}

// Save writes cfg atomically, with mode 0600 inside a directory created
// with mode 0700. With a PasswordFile set, no password is written.
func (s *Store) Save(cfg Config) error {
	if cfg.PasswordFile != "" {
		cfg.Password = ""
	}
	if err := s.c.Save(cfg); err != nil {
		return fmt.Errorf("config: save: %w", err)
	}
	return nil
}
