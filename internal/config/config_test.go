package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadMissingFileReturnsDefaults(t *testing.T) {
	// Parent directory does not exist either.
	cfg, err := Load(filepath.Join(t.TempDir(), "gmusic", "config.json"))
	if err != nil {
		t.Fatalf("Load missing file: got error %v, want nil", err)
	}
	want := Config{Volume: DefaultVolume}
	if cfg != want {
		t.Errorf("Load missing file: got %+v, want %+v", cfg, want)
	}
	if cfg.Volume != 70 {
		t.Errorf("Volume = %v, want 70", cfg.Volume)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	want := Config{
		ServerURL: "https://music.example.com",
		Username:  "alice",
		Password:  "hunter2",
		Volume:    42.5,
	}
	if err := Save(path, want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got != want {
		t.Errorf("round trip: got %+v, want %+v", got, want)
	}
}

func TestLoadDefaultsPreservedForAbsentFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"https://x.example"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ServerURL != "https://x.example" {
		t.Errorf("ServerURL = %q, want %q", cfg.ServerURL, "https://x.example")
	}
	if cfg.Volume != DefaultVolume {
		t.Errorf("Volume = %v, want default %v", cfg.Volume, DefaultVolume)
	}
}

func TestLoadInvalidJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Error("Load invalid JSON: got nil error, want error")
	}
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
	if err := Save(path, want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Resume == nil {
		t.Fatal("Load: resume record lost")
	}
	if *got.Resume != *want.Resume {
		t.Errorf("resume round trip: got %+v, want %+v", *got.Resume, *want.Resume)
	}
	got.Resume = nil
	want.Resume = nil
	if got != want {
		t.Errorf("rest of config round trip: got %+v, want %+v", got, want)
	}
}

// Configs written before the resume feature existed have no resume key:
// they must load with a nil record, not an empty one that would restore
// playlist "".
func TestLoadOldConfigHasNoResume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"https://x.example","username":"a","volume":20}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Resume != nil {
		t.Errorf("Resume = %+v, want nil for a pre-resume config", cfg.Resume)
	}
}

func TestSaveCreatesPrivateDirectoryAndFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "gmusic", "config.json")
	if err := Save(path, Config{Username: "a"}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("file mode = %o, want 600", got)
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if got := di.Mode().Perm(); got != 0o700 {
		t.Errorf("dir mode = %o, want 700", got)
	}
}

func TestSaveTightensLooseExistingPermissions(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "gmusic")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := Save(path, Config{Username: "a"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("file mode = %o, want 600", got)
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := di.Mode().Perm(); got != 0o700 {
		t.Errorf("dir mode = %o, want 700", got)
	}
}

func TestSaveAtomicOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	first := Config{ServerURL: "https://old.example", Username: "old", Password: "old-pass", Volume: 10}
	if err := Save(path, first); err != nil {
		t.Fatalf("first Save: %v", err)
	}
	second := Config{ServerURL: "https://new.example", Username: "new", Password: "new-pass", Volume: 80}
	if err := Save(path, second); err != nil {
		t.Fatalf("second Save: %v", err)
	}

	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got != second {
		t.Errorf("after overwrite: got %+v, want %+v", got, second)
	}
	if got == first {
		t.Error("old config survived overwrite")
	}

	// Atomic save must not leave temporary files behind.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != "config.json" {
		t.Errorf("dir entries after overwrite = %v, want [config.json]", names)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("file mode after overwrite = %o, want 600", got)
	}
}

func TestSaveProducesValidJSONOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := Save(path, Config{ServerURL: "https://x", Volume: 55}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("on-disk JSON is not valid: %v", err)
	}
	for _, key := range []string{"server_url", "username", "password", "volume"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("on-disk JSON missing key %q", key)
		}
	}
	if !strings.HasSuffix(string(data), "\n") {
		t.Error("on-disk JSON does not end with a newline")
	}
}

func TestDefaultPath(t *testing.T) {
	path, err := DefaultPath()
	if err != nil {
		t.Skipf("no user config dir in this environment: %v", err)
	}
	if !strings.HasSuffix(path, filepath.Join("gmusic", "config.json")) {
		t.Errorf("DefaultPath = %q, want suffix %q", path, filepath.Join("gmusic", "config.json"))
	}
}
