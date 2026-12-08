package ui

import (
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// testLogger discards everything; tests assert on state, not log output.
func testLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

// testStore returns a config store in a fresh config directory.
func testStore(t *testing.T) *config.Store {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	store, err := config.Open()
	require.NoError(t, err)
	return store
}

// newTestAppAt builds an App saving to store, with a player pre-marked ready
// so no test ever spawns mpv.
func newTestAppAt(t *testing.T, cfg config.Config, store *config.Store) *App {
	t.Helper()
	return newTestAppWithState(t, cfg, config.DefaultState(), store)
}

// newTestAppWithState is newTestAppAt starting from the saved state st.
func newTestAppWithState(t *testing.T, cfg config.Config, st config.State, store *config.Store) *App {
	t.Helper()
	a := New(cfg, st, store, testLogger())
	// New starts background pumps (the play-next handover queue); cancel
	// the context so they exit when the test ends.
	t.Cleanup(a.cancel)
	a.cacheDir = t.TempDir()
	a.mu.Lock()
	a.st.player = &player.Player{}
	a.st.playerReady = true
	a.mu.Unlock()
	return a
}

// newTestApp is newTestAppAt with a throwaway config store.
func newTestApp(t *testing.T, cfg config.Config) *App {
	t.Helper()
	return newTestAppAt(t, cfg, testStore(t))
}

func TestNewPrefillsFormAndPalette(t *testing.T) {
	cfg := config.Config{
		ServerURL: "https://music.example.com",
		Username:  "chris",
		Password:  "secret",
	}
	a := New(cfg, config.State{Volume: 42}, testStore(t), testLogger())

	assert.Equal(t, cfg.ServerURL, a.w.urlEd.Text(), "server editor")
	assert.Equal(t, cfg.Username, a.w.userEd.Text(), "username editor")
	assert.Equal(t, cfg.Password, a.w.passEd.Text(), "password editor")
	assert.InDelta(t, 0.42, a.w.volume.Value, 1e-6, "volume slider")
	assert.Equal(t, connForm, a.st.conn, "initial conn")
	assert.Equal(t, -1, a.st.selected, "initial selection")

	// Regression: New must actually install the palette. A zero-valued
	// colors struct paints everything with the transparent black zero
	// color; the translucent hover/selection tints are intentional.
	v := reflect.ValueOf(a.cols)
	for i := range v.NumField() {
		assert.False(t, v.Field(i).IsZero(), "palette color %s is the zero color", v.Type().Field(i).Name)
	}
	require.NotNil(t, a.theme, "theme not set")
}

func TestNewReadsPasswordFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pw")
	require.NoError(t, os.WriteFile(path, []byte("secret\n"), 0o600))
	a := newTestApp(t, config.Config{Password: "stale", PasswordFile: path})
	assert.Equal(t, "secret", a.w.passEd.Text())
	assert.Equal(t, "secret", a.st.creds.Password)
	assert.Empty(t, a.st.formErr)
}

func TestUnreadablePasswordFileShowsFormWithoutConnecting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing")
	a := newTestApp(t, config.Config{ServerURL: "https://music.example.com", Username: "chris", PasswordFile: path})
	a.start()
	assert.Contains(t, a.st.formErr, path)
	assert.False(t, a.st.connecting)
	assert.Equal(t, connForm, a.st.conn)
}

func TestSaveSequencingPersistsLatestSnapshot(t *testing.T) {
	a := newTestApp(t, config.Config{})
	a.mu.Lock()
	a.st.state.Volume = 50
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
	a.st.state.Volume = 60
	a.mu.Unlock()
	a.saveMu.Unlock()
	<-done

	st, err := a.cfgStore.LoadState()
	require.NoError(t, err)
	assert.InDelta(t, 60, st.Volume, 1e-9, "persisted volume must be the latest value")
}

func TestConcurrentSavesPersistFinalState(t *testing.T) {
	a := newTestApp(t, config.Config{})

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(
			func() {
				for range 25 {
					a.saveNow()
				}
			},
		)
	}
	for v := 1; v <= 50; v++ {
		a.mu.Lock()
		a.st.state.Volume = float64(v)
		a.mu.Unlock()
		runtime.Gosched()
	}
	wg.Wait()

	// Whatever interleaving happened, a final save must persist the
	// newest state — and the -race build must stay quiet throughout.
	a.mu.Lock()
	a.st.state.Volume = 77
	a.mu.Unlock()
	a.saveNow()

	st, err := a.cfgStore.LoadState()
	require.NoError(t, err)
	assert.InDelta(t, 77, st.Volume, 1e-9, "persisted volume")
}

func TestSaveFailureSurfacesInUI(t *testing.T) {
	// Put the config below a regular file: saving cannot create its
	// directory and must fail.
	blocker := filepath.Join(t.TempDir(), "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
	t.Setenv("XDG_CONFIG_HOME", blocker)
	store, err := config.Open()
	require.NoError(t, err)

	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
			},
		},
	)

	a := newTestAppAt(t, config.Config{}, store)
	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"online with save error surfaced",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.st.conn == connOnline &&
				a.st.creds.ServerURL == s.URL() &&
				a.st.opErr != "" &&
				strings.Contains(a.st.opErr, "could not save settings")
		},
	)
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
	require.FailNowf(t, "timed out", "waiting for %s", what)
}
