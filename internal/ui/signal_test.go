package ui

import (
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
)

// newSignalApp builds an app with no window and no player, as it is before
// the window opens or while the connection form is showing.
func newSignalApp(t *testing.T) (*App, *config.Store) {
	t.Helper()
	store := testStore(t)
	a := newTestAppAt(t, config.Config{}, store)
	a.mu.Lock()
	a.st.player = nil
	a.st.playerReady = false
	a.st.state.Volume = 33
	a.mu.Unlock()
	require.Nil(t, a.window)
	return a, store
}

func watchSignals(a *App) (chan<- os.Signal, <-chan int) {
	sigs := make(chan os.Signal, 2)
	exits := make(chan int, 2)
	go a.exitOnSignal(sigs, func(code int) { exits <- code })
	return sigs, exits
}

func TestSignalFlushesConfigThenExits(t *testing.T) {
	a, store := newSignalApp(t)
	sigs, exits := watchSignals(a)

	sigs <- syscall.SIGTERM

	select {
	case code := <-exits:
		assert.Equal(t, 0, code)
	case <-time.After(5 * time.Second):
		require.Fail(t, "signal did not exit")
	}
	saved, err := store.LoadState()
	require.NoError(t, err)
	assert.InDelta(t, 33, saved.Volume, 0, "final flush must land before exit")
	assert.Error(t, a.ctx.Err(), "shutdown must have run")
}

func TestShutdownSignalsIncludeHangup(t *testing.T) {
	sigs := shutdownSignals(func(os.Signal) bool { return false })

	assert.Contains(t, sigs, syscall.SIGHUP)
}

func TestShutdownSignalsLeaveIgnoredHangupAlone(t *testing.T) {
	sigs := shutdownSignals(func(sig os.Signal) bool { return sig == syscall.SIGHUP })

	assert.NotContains(t, sigs, syscall.SIGHUP)
	assert.Contains(t, sigs, syscall.SIGTERM)
	assert.Contains(t, sigs, syscall.SIGINT)
}

func TestSecondSignalExitsWhileShutdownIsStuck(t *testing.T) {
	a, _ := newSignalApp(t)
	// Holding the save lock wedges teardown at its final flush.
	a.saveMu.Lock()
	sigs, exits := watchSignals(a)
	t.Cleanup(
		func() {
			// Let the wedged shutdown finish its flush before TempDir cleanup
			// removes the config directory under it.
			a.saveMu.Unlock()
			select {
			case <-exits:
			case <-time.After(5 * time.Second):
				t.Error("stuck shutdown did not finish once unblocked")
			}
		},
	)

	sigs <- syscall.SIGINT
	select {
	case code := <-exits:
		require.Failf(t, "first signal must wait for shutdown", "exited with %d", code)
	case <-time.After(100 * time.Millisecond):
	}

	sigs <- syscall.SIGINT
	select {
	case code := <-exits:
		assert.Equal(t, 1, code)
	case <-time.After(5 * time.Second):
		require.Fail(t, "second signal did not exit")
	}
}

func TestShutdownFlushesBeforeWaitingForPlayerStartup(t *testing.T) {
	a, store := newSignalApp(t)
	a.ensureWG.Add(1)
	stopped := make(chan struct{})
	go func() {
		a.shutdown()
		close(stopped)
	}()

	require.Eventually(
		t,
		func() bool {
			saved, err := store.LoadState()
			return err == nil && saved.Volume == 33
		},
		5*time.Second,
		5*time.Millisecond,
		"the flush must not wait for a player that is still starting",
	)
	select {
	case <-stopped:
		require.Fail(t, "shutdown must wait for the player that is still starting")
	case <-time.After(50 * time.Millisecond):
	}

	a.ensureWG.Done()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		require.Fail(t, "shutdown did not finish")
	}
}
