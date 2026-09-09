package ui

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// testLogger discards everything; tests assert on state, not log output.
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// newTestAppAt builds an App whose config lives at path and whose player is
// pre-marked ready, so no test ever spawns a real mpv process (the tests
// never invoke player methods, only assert on UI state and resolved URLs).
func newTestAppAt(t *testing.T, cfg config.Config, path string) *App {
	t.Helper()
	a := New(cfg, path, testLogger())
	// New starts background pumps (the play-next handover queue); cancel
	// the context so they exit when the test ends.
	t.Cleanup(a.cancel)
	a.mu.Lock()
	a.st.player = &player.Player{}
	a.st.playerReady = true
	a.mu.Unlock()
	return a
}

// newTestApp is newTestAppAt with a throwaway config path.
func newTestApp(t *testing.T, cfg config.Config) *App {
	t.Helper()
	return newTestAppAt(t, cfg, filepath.Join(t.TempDir(), "config.json"))
}

func TestNewPrefillsFormAndPalette(t *testing.T) {
	cfg := config.Config{
		ServerURL: "https://music.example.com",
		Username:  "chris",
		Password:  "secret",
		Volume:    42,
	}
	a := New(cfg, filepath.Join(t.TempDir(), "config.json"), testLogger())

	if got := a.w.urlEd.Text(); got != cfg.ServerURL {
		t.Errorf("server editor = %q, want prefilled %q", got, cfg.ServerURL)
	}
	if got := a.w.userEd.Text(); got != cfg.Username {
		t.Errorf("username editor = %q, want prefilled %q", got, cfg.Username)
	}
	if got := a.w.passEd.Text(); got != cfg.Password {
		t.Errorf("password editor = %q, want prefilled %q", got, cfg.Password)
	}
	if got := a.w.volume.Value; got != 0.42 {
		t.Errorf("volume slider = %v, want 0.42", got)
	}
	if a.st.conn != connForm || a.st.selected != -1 {
		t.Errorf("initial state = conn %v selected %d, want form/-1", a.st.conn, a.st.selected)
	}

	// Regression: New must actually install the palette. A zero-valued
	// colors struct paints everything with the transparent black zero
	// color; the translucent hover/selection tints are intentional.
	v := reflect.ValueOf(a.cols)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).IsZero() {
			t.Errorf("palette color %s is the zero color", v.Type().Field(i).Name)
		}
	}
	if a.theme == nil {
		t.Fatal("theme not set")
	}
}

func TestSaveSequencingPersistsLatestSnapshot(t *testing.T) {
	a := newTestApp(t, config.Config{Volume: 50})
	a.mu.Lock()
	a.st.creds.Volume = 50
	a.mu.Unlock()

	// Another save is in flight and holds the save lock…
	a.saveMu.Lock()
	done := make(chan struct{})
	go func() {
		a.saveConfig()
		close(done)
	}()

	// …and the volume changes while that save waits for the lock. The
	// waiting save must snapshot *after* acquiring the lock, so the file
	// ends up with the newer value — not the pre-change snapshot an
	// eager implementation would have taken and persisted last.
	a.mu.Lock()
	a.st.creds.Volume = 60
	a.mu.Unlock()
	a.saveMu.Unlock()
	<-done

	cfg, err := config.Load(a.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Volume != 60 {
		t.Errorf("persisted volume = %v, want 60 (the latest value)", cfg.Volume)
	}
}

func TestConcurrentSavesPersistFinalState(t *testing.T) {
	a := newTestApp(t, config.Config{Volume: 0})

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 25 {
				a.saveNow()
			}
		})
	}
	for v := 1; v <= 50; v++ {
		a.mu.Lock()
		a.st.creds.Volume = float64(v)
		a.mu.Unlock()
		runtime.Gosched()
	}
	wg.Wait()

	// Whatever interleaving happened, a final save must persist the
	// newest state — and the -race build must stay quiet throughout.
	a.mu.Lock()
	a.st.creds.Volume = 77
	a.mu.Unlock()
	a.saveNow()

	cfg, err := config.Load(a.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Volume != 77 {
		t.Errorf("persisted volume = %v, want 77", cfg.Volume)
	}
}

func TestSaveFailureSurfacesInUI(t *testing.T) {
	// Put the config below a regular file: config.Save cannot create its
	// directory and must fail.
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{{ID: "a", Name: "Alpha"}},
		map[string][]navidrome.Track{"a": {{ID: "t1", Title: "One"}}},
	)

	a := newTestAppAt(t, config.Config{Volume: 10}, filepath.Join(blocker, "config.json"))
	a.connect(s.URL(), "alice", "")
	waitFor(t, "online with save error surfaced", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.st.conn == connOnline &&
			a.st.creds.ServerURL == s.URL() &&
			a.st.opErr != "" &&
			strings.Contains(a.st.opErr, "could not save settings")
	})
}

// waitFor polls fn until it returns true or the deadline passes.
func waitFor(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
