package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"

	"chameth.com/x/file"
	"github.com/csmith/config"
	"github.com/goccy/go-yaml"

	"chameth.com/gmusic/internal/mix"
)

// DefaultVolume is applied when no state has been saved yet.
const DefaultVolume = 70

// Config holds the settings the user chooses. gmusic writes it only when one
// of them changes; what it remembers by itself goes in State.
type Config struct {
	ServerURL string `json:"server_url"`
	Username  string `json:"username"`
	Password  string `json:"password,omitempty"`
	// PasswordFile, when set, is the path of a file holding just the password. It
	// takes the place of Password, which is then never saved.
	PasswordFile string `json:"password_file,omitempty"`
	// Mix holds the user's mix weights; nil until they first adjust one.
	Mix *mix.Weights `json:"mix,omitempty"`
}

// State holds what gmusic remembers between runs without the user setting it.
type State struct {
	Volume float64 `json:"volume"`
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

// DefaultState returns the state used before any has been saved.
func DefaultState() State {
	return State{Volume: DefaultVolume}
}

// Store loads and saves the config file, $XDG_CONFIG_HOME/gmusic/config.yml
// (or ~/.config/gmusic/config.yml), and the state file,
// $XDG_STATE_HOME/gmusic/state.yml (or ~/.local/state/gmusic/state.yml).
// Each is written only when its contents differ from what was last loaded
// or saved.
type Store struct {
	c         *config.Config
	statePath string

	mu         sync.Mutex
	savedCfg   *Config
	savedState *State
}

// Open resolves the files' locations without touching the disk.
func Open() (*Store, error) {
	c, err := config.New(config.DirectoryName("gmusic"))
	if err != nil {
		return nil, fmt.Errorf("config: resolve user config dir: %w", err)
	}
	dir, err := stateDir()
	if err != nil {
		return nil, fmt.Errorf("config: resolve user state dir: %w", err)
	}
	return &Store{c: c, statePath: filepath.Join(dir, "gmusic", "state.yml")}, nil
}

func stateDir() (string, error) {
	if d := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(d) {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state"), nil
}

// Load reads the config. A missing file is not an error: the zero Config is
// returned instead.
func (s *Store) Load() (Config, error) {
	var cfg Config
	if err := s.c.Load(&cfg); err != nil {
		return Config{}, fmt.Errorf("config: load: %w", err)
	}
	s.mu.Lock()
	s.savedCfg = new(cloneConfig(normalise(cfg)))
	s.mu.Unlock()
	return cfg, nil
}

// LoadState reads the state file. Without one, the volume and resume record
// an older gmusic kept in the config file are carried over, else the
// defaults are returned.
func (s *Store) LoadState() (State, error) {
	st := DefaultState()
	b, err := os.ReadFile(s.statePath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		var legacy struct {
			Volume *float64 `json:"volume"`
			Resume *Resume  `json:"resume"`
		}
		if err := s.c.Load(&legacy); err != nil {
			return State{}, fmt.Errorf("config: load: %w", err)
		}
		if legacy.Volume != nil {
			st.Volume = *legacy.Volume
		}
		st.Resume = legacy.Resume
		return st, nil
	case err != nil:
		return State{}, fmt.Errorf("state: load: %w", err)
	}
	if err := yaml.Unmarshal(b, &st); err != nil {
		return State{}, fmt.Errorf("state: load: %w", err)
	}
	s.mu.Lock()
	s.savedState = new(cloneState(st))
	s.mu.Unlock()
	return st, nil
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

// normalise drops what Save never writes: the password, when it comes from
// PasswordFile.
func normalise(cfg Config) Config {
	if cfg.PasswordFile != "" {
		cfg.Password = ""
	}
	return cfg
}

// Save writes cfg atomically, with mode 0600 inside a directory created
// with mode 0700, unless the file already holds it. With a PasswordFile set,
// no password is written.
func (s *Store) Save(cfg Config) error {
	cfg = normalise(cfg)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.savedCfg != nil && reflect.DeepEqual(*s.savedCfg, cfg) {
		return nil
	}
	if err := s.c.Save(cfg); err != nil {
		return fmt.Errorf("config: save: %w", err)
	}
	s.savedCfg = new(cloneConfig(cfg))
	return nil
}

// SaveState writes st atomically, with mode 0600 inside a directory created
// with mode 0700, unless the file already holds it.
func (s *Store) SaveState(st State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.savedState != nil && reflect.DeepEqual(*s.savedState, st) {
		return nil
	}
	b, err := yaml.Marshal(st)
	if err != nil {
		return fmt.Errorf("state: save: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.statePath), 0o700); err != nil {
		return fmt.Errorf("state: save: %w", err)
	}
	if err := file.Write(s.statePath, b, 0o600); err != nil {
		return fmt.Errorf("state: save: %w", err)
	}
	s.savedState = new(cloneState(st))
	return nil
}

// cloneConfig and cloneState copy what their pointers share, so the copies
// the Store keeps to compare against never change under it.
func cloneConfig(cfg Config) Config {
	if cfg.Mix != nil {
		cfg.Mix = new(*cfg.Mix)
	}
	return cfg
}

func cloneState(st State) State {
	if st.Resume != nil {
		st.Resume = new(*st.Resume)
	}
	return st
}
