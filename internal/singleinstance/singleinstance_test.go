package singleinstance

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// soon bounds every channel wait in the tests: a failing implementation
// must fail the test, never hang it.
var soon = 5 * time.Second

func TestSessionDirRejectsRelativeConfigBase(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "./run")
	_, err := sessionDir()
	require.Error(t, err)
}

func TestAcquireIsExclusive(t *testing.T) {
	dir := t.TempDir()

	inst, err := acquireAt(dir)
	require.NoError(t, err)
	defer inst.Close()

	_, err = acquireAt(dir)
	require.ErrorIs(t, err, ErrActive, "second acquire while the lock is held must report the active owner")

	// The socket now exists for secondaries to find.
	_, err = os.Stat(filepath.Join(dir, sockName))
	assert.NoError(t, err)
}

func TestConcurrentAcquireHasSingleWinner(t *testing.T) {
	dir := t.TempDir()
	const starters = 8

	var wg sync.WaitGroup
	wins := make(chan *Instance, 1)
	for range starters {
		wg.Go(
			func() {
				if inst, err := acquireAt(dir); err == nil {
					wins <- inst
				}
			},
		)
	}
	wg.Wait()
	close(wins)

	won, ok := <-wins
	require.True(t, ok, "exactly one starter must win the lock")
	won.Close()
	assert.Empty(t, wins, "no other starter may win the lock")
}

func TestCloseReleasesSession(t *testing.T) {
	dir := t.TempDir()

	inst, err := acquireAt(dir)
	require.NoError(t, err)
	inst.Close()

	// Close removed the socket even though the lock could be retaken.
	_, err = os.Stat(filepath.Join(dir, sockName))
	assert.True(t, os.IsNotExist(err), "Close should remove the socket file")

	// The lock is free again.
	inst2, err := acquireAt(dir)
	require.NoError(t, err)
	defer inst2.Close()
}

func TestNotifyRaisesOwner(t *testing.T) {
	dir := t.TempDir()

	inst, err := acquireAt(dir)
	require.NoError(t, err)
	defer inst.Close()

	require.NoError(t, notifyAt(dir, 3*time.Second))

	select {
	case <-inst.Activations():
	case <-time.After(soon):
		require.FailNow(t, "acknowledged raise request never reached the owner")
	}
}

func TestNotifyWaitsForOwnerSocket(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(
			map[bool]string{false: "absent", true: "stale"}[stale],
			func(t *testing.T) {
				dir := t.TempDir()
				if stale {
					ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", filepath.Join(dir, sockName))
					require.NoError(t, err)
					ln.(*net.UnixListener).SetUnlinkOnClose(false)
					require.NoError(t, ln.Close())
				}
				result := make(chan error, 1)
				go func() { result <- notifyAt(dir, soon) }()
				// A notification must remain pending while the owner starts.
				select {
				case err := <-result:
					require.FailNowf(t, "notification returned before socket publication", "err: %v", err)
				case <-time.After(50 * time.Millisecond):
				}
				inst, err := acquireAt(dir)
				require.NoError(t, err)
				defer inst.Close()
				select {
				case err := <-result:
					require.NoError(t, err)
				case <-time.After(soon):
					require.FailNow(t, "notification did not finish")
				}
				select {
				case <-inst.Activations():
				default:
					require.FailNow(t, "activation was not queued")
				}
			},
		)
	}
}

func TestNotifyBoundedWhenOwnerDeaf(t *testing.T) {
	dir := t.TempDir()

	// A live lock owner with no working socket: hold the lock by hand so
	// acquireAt is out of the picture, then leave the socket path dead.
	lock, err := os.OpenFile(filepath.Join(dir, lockName), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	t.Cleanup(
		func() {
			syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
			lock.Close()
		},
	)
	// A dead socket file: connect must fail, not hang.
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", filepath.Join(dir, sockName))
	require.NoError(t, err)
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()

	start := time.Now()
	err = notifyAt(dir, time.Second)
	require.Error(t, err, "a deaf owner must fail the request, not hang")
	assert.Less(t, time.Since(start), 10*time.Second, "the wait must stay bounded")
}

func TestNotifyWithoutOwnerFails(t *testing.T) {
	dir := t.TempDir()

	// No socket file ever appears: stop retrying at the deadline.
	start := time.Now()
	err := notifyAt(dir, 50*time.Millisecond)
	require.Error(t, err)
	assert.Less(t, time.Since(start), time.Second)
}

func TestStaleSocketReclaimedUnderLock(t *testing.T) {
	dir := t.TempDir()

	// A crash leftover: a socket file whose owner is long gone. Closing a
	// listener normally removes the file, so keep it via SetUnlinkOnClose
	// to reproduce what a killed process leaves behind.
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", filepath.Join(dir, sockName))
	require.NoError(t, err)
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()

	// The new owner reclaims the name and activation works again.
	inst, err := acquireAt(dir)
	require.NoError(t, err)
	defer inst.Close()
	assert.NoError(t, notifyAt(dir, 3*time.Second))
}

func TestStaleForeignFileReplaced(t *testing.T) {
	dir := t.TempDir()

	// Any stray file at the socket path (e.g. a leftover from a foreign
	// filesystem state) is stale once the lock says the owner is gone.
	require.NoError(t, os.WriteFile(filepath.Join(dir, sockName), []byte("junk"), 0o600))

	inst, err := acquireAt(dir)
	require.NoError(t, err)
	defer inst.Close()
	assert.NoError(t, notifyAt(dir, 3*time.Second))
}

func TestUnknownCommandRejectedWithoutActivation(t *testing.T) {
	dir := t.TempDir()

	inst, err := acquireAt(dir)
	require.NoError(t, err)
	defer inst.Close()

	// Speak the protocol by hand: one unknown command.
	var d net.Dialer
	d.Deadline = time.Now().Add(commandTimeout)
	conn, err := d.Dial("unix", filepath.Join(dir, sockName))
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(commandTimeout)))
	_, err = conn.Write([]byte("quit\n"))
	require.NoError(t, err)
	reply, err := readCommand(conn)
	require.NoError(t, err)
	assert.Equal(t, replyErr, reply)

	select {
	case <-inst.Activations():
		require.FailNow(t, "a rejected command must not raise the window")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestActivationsCoalesce(t *testing.T) {
	dir := t.TempDir()

	inst, err := acquireAt(dir)
	require.NoError(t, err)
	defer inst.Close()

	for range activationQueue + 3 {
		require.NoError(t, notifyAt(dir, 3*time.Second))
	}

	// The queue holds at most activationQueue requests; every delivery
	// after the first overflow was dropped, never blocked the owner.
	var seen int
	for {
		select {
		case <-inst.Activations():
			seen++
			continue
		case <-time.After(100 * time.Millisecond):
		}
		break
	}
	assert.Equal(t, activationQueue, seen)
}

func TestSessionDirPrefersRuntimeDir(t *testing.T) {
	runtime := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runtime)

	dir, err := sessionDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(runtime, "gmusic"), dir)

	fi, err := os.Stat(dir)
	require.NoError(t, err)
	assert.True(t, fi.IsDir())
	assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm(), "session dir must be private")
}

func TestSessionDirFallsBackToConfigDir(t *testing.T) {
	for name, runtime := range map[string]string{"unset": "", "relative": "./run"} {
		t.Run(
			name,
			func(t *testing.T) {
				configHome := t.TempDir()
				t.Setenv("XDG_RUNTIME_DIR", runtime)
				t.Setenv("XDG_CONFIG_HOME", configHome)

				dir, err := sessionDir()
				require.NoError(t, err)
				assert.Equal(t, filepath.Join(configHome, "gmusic"), dir)

				fi, err := os.Stat(dir)
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
			},
		)
	}
}

func TestOversizedCommandRefused(t *testing.T) {
	dir := t.TempDir()

	inst, err := acquireAt(dir)
	require.NoError(t, err)
	defer inst.Close()

	var d net.Dialer
	d.Deadline = time.Now().Add(commandTimeout)
	conn, err := d.Dial("unix", filepath.Join(dir, sockName))
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(commandTimeout)))
	_, err = conn.Write([]byte(string(make([]byte, maxCommandLen+1)) + "\n"))
	require.NoError(t, err)
	_, err = readCommand(conn)
	assert.Error(t, err, "an oversized command must be refused")
}
