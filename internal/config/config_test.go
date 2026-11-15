package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/mix"
)

func TestLoadMissingFileReturnsDefaults(t *testing.T) {
	// Parent directory does not exist either.
	cfg, err := Load(filepath.Join(t.TempDir(), "gmusic", "config.json"))
	require.NoError(t, err)
	assert.Equal(t, Config{Volume: DefaultVolume}, cfg)
	assert.InDelta(t, 70.0, cfg.Volume, 1e-9)
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	want := Config{
		ServerURL: "https://music.example.com",
		Username:  "alice",
		Password:  "hunter2",
		Volume:    42.5,
	}
	require.NoError(t, Save(path, want), "Save")
	got, err := Load(path)
	require.NoError(t, err, "Load")
	assert.Equal(t, want, got)
}

func TestLoadDefaultsPreservedForAbsentFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"server_url":"https://x.example"}`), 0o600))
	cfg, err := Load(path)
	require.NoError(t, err, "Load")
	assert.Equal(t, "https://x.example", cfg.ServerURL)
	assert.InDelta(t, float64(DefaultVolume), cfg.Volume, 1e-9)
}

func TestLoadMixKeepsDefaultsForAbsentWeights(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"mix":{"starred":0,"same_album":2}}`), 0o600))
	cfg, err := Load(path)
	require.NoError(t, err, "Load")
	require.NotNil(t, cfg.Mix)
	want := mix.DefaultWeights()
	want.Starred = 0
	want.SameAlbum = 2
	assert.Equal(t, want, *cfg.Mix)
}

func TestLoadInvalidJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	_, err := Load(path)
	require.Error(t, err)
}

func TestSaveLoadRoundTripWithResume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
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
	}
	require.NoError(t, Save(path, want), "Save")
	got, err := Load(path)
	require.NoError(t, err, "Load")
	require.NotNil(t, got.Resume, "resume record lost")
	assert.Equal(t, *want.Resume, *got.Resume)
	got.Resume = nil
	want.Resume = nil
	assert.Equal(t, want, got, "rest of config round trip")
}

func TestLoadOldConfigHasNoResume(t *testing.T) {
	// An empty record (rather than nil) would restore playlist "".
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(
		t,
		os.WriteFile(
			path,
			[]byte(`{"server_url":"https://x.example","username":"a","volume":20}`),
			0o600,
		),
	)
	cfg, err := Load(path)
	require.NoError(t, err, "Load")
	assert.Nil(t, cfg.Resume)
}

func TestSaveCreatesPrivateDirectoryAndFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gmusic", "config.json")
	require.NoError(t, Save(path, Config{Username: "a"}), "Save")

	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "file mode")
	di, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), di.Mode().Perm(), "dir mode")
}

func TestSaveTightensLooseExistingPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gmusic")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, "config.json")
	require.NoError(t, os.WriteFile(path, []byte(`{}`), 0o644))

	require.NoError(t, Save(path, Config{Username: "a"}), "Save")
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "file mode")
	di, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), di.Mode().Perm(), "dir mode")
}

func TestSaveAtomicOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	first := Config{ServerURL: "https://old.example", Username: "old", Password: "old-pass", Volume: 10}
	require.NoError(t, Save(path, first), "first Save")
	second := Config{ServerURL: "https://new.example", Username: "new", Password: "new-pass", Volume: 80}
	require.NoError(t, Save(path, second), "second Save")

	got, err := Load(path)
	require.NoError(t, err, "Load")
	assert.Equal(t, second, got, "after overwrite")
	assert.NotEqual(t, first, got, "old config survived overwrite")

	// Atomic save must not leave temporary files behind.
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{"config.json"}, names, "dir entries after overwrite")

	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "file mode after overwrite")
}

func TestSaveProducesValidJSONOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, Save(path, Config{ServerURL: "https://x", Volume: 55}), "Save")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw), "on-disk JSON is not valid")
	for _, key := range []string{"server_url", "username", "password", "volume"} {
		assert.Contains(t, raw, key, "on-disk JSON missing key")
	}
	assert.True(t, strings.HasSuffix(string(data), "\n"), "on-disk JSON does not end with a newline")
}

func TestDefaultPath(t *testing.T) {
	path, err := DefaultPath()
	if err != nil {
		t.Skipf("no user config dir in this environment: %v", err)
	}
	assert.True(
		t,
		strings.HasSuffix(path, filepath.Join("gmusic", "config.json")),
		"DefaultPath = %q, want suffix %q",
		path,
		filepath.Join("gmusic", "config.json"),
	)
}
