package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/mix"
)

// testStore returns a store in a fresh config home, and the gmusic directory
// inside it (not yet created).
func testStore(t *testing.T) (*Store, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	s, err := Open()
	require.NoError(t, err)
	return s, filepath.Join(home, "gmusic")
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}

func TestLoadFirstRunReturnsDefaultsWithoutWriting(t *testing.T) {
	s, dir := testStore(t)
	cfg, err := s.Load()
	require.NoError(t, err)
	assert.Equal(t, Config{Volume: DefaultVolume}, cfg)
	assert.NoDirExists(t, dir, "loading must not create the config directory")
}

func TestSaveLoadRoundTrip(t *testing.T) {
	s, _ := testStore(t)
	weights := mix.DefaultWeights()
	weights.Rated[4] = 3
	want := Config{
		ServerURL: "https://music.example.com",
		Username:  "alice",
		Password:  "hunter2",
		Volume:    42.5,
		Resume: &Resume{
			ServerURL:    "https://music.example.com",
			Username:     "alice",
			PlaylistID:   "pl-1",
			TrackIndex:   3,
			TrackID:      "t9",
			PositionSecs: 87.5,
		},
		Mix: &weights,
	}
	require.NoError(t, s.Save(want))
	got, err := s.Load()
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestLoadKeepsDefaultsForAbsentFields(t *testing.T) {
	s, dir := testStore(t)
	writeFile(t, dir, "config.yml", "server_url: https://x.example\nmix:\n  starred: 0\n  same_album: 2\n")
	cfg, err := s.Load()
	require.NoError(t, err)
	assert.Equal(t, "https://x.example", cfg.ServerURL)
	assert.InDelta(t, float64(DefaultVolume), cfg.Volume, 1e-9)
	assert.Nil(t, cfg.Resume, "an empty record would restore playlist \"\"")
	require.NotNil(t, cfg.Mix)
	want := mix.DefaultWeights()
	want.Starred = 0
	want.SameAlbum = 2
	assert.Equal(t, want, *cfg.Mix)
}

func TestLoadInvalidFile(t *testing.T) {
	s, dir := testStore(t)
	writeFile(t, dir, "config.yml", "volume: [not a number\n")
	_, err := s.Load()
	require.Error(t, err)
}

func TestSaveCreatesPrivateDirectoryAndFile(t *testing.T) {
	s, dir := testStore(t)
	require.NoError(t, s.Save(Config{Username: "a"}))
	assertPrivate(t, dir)
}

// assertPrivate checks dir is 0700 and holds config.yml at 0600.
func assertPrivate(t *testing.T, dir string) {
	t.Helper()
	fi, err := os.Stat(filepath.Join(dir, "config.yml"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "file mode")
	di, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), di.Mode().Perm(), "dir mode")
}

func TestFilePasswordIgnoresTrailingNewline(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "pw", "hunter2\n")
	pw, err := Config{PasswordFile: filepath.Join(dir, "pw")}.FilePassword()
	require.NoError(t, err)
	assert.Equal(t, "hunter2", pw)
}

func TestFilePasswordMissingNamesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing")
	_, err := Config{PasswordFile: path}.FilePassword()
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
}

func TestSaveWithPasswordFileOmitsPassword(t *testing.T) {
	s, dir := testStore(t)
	require.NoError(t, s.Save(Config{Username: "a", Password: "hunter2", PasswordFile: "/run/secrets/pw"}))
	raw, err := os.ReadFile(filepath.Join(dir, "config.yml"))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "hunter2")
	assert.NotContains(t, string(raw), "password:")
	got, err := s.Load()
	require.NoError(t, err)
	assert.Equal(t, "/run/secrets/pw", got.PasswordFile)
	assert.Empty(t, got.Password)
}
