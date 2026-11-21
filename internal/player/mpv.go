package player

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"

	"chameth.com/x/desktop"
)

// mpvProcess is the handle to the spawned mpv executable. Tests inject a
// fake; production uses os/exec.
type mpvProcess interface {
	// Stop requests termination (SIGTERM, escalating to SIGKILL).
	Stop() error
	// Done is closed once the process has been reaped.
	Done() <-chan struct{}
}

// procStarter spawns the mpv executable with the given arguments. The
// context is the player's internal close context: cancelling it hard-kills
// the child. It is the injection seam for tests (real mpv never runs in unit
// tests).
type procStarter func(ctx context.Context, exe string, args []string) (mpvProcess, error)

// execStarter is the production procStarter. stdout/stderr are discarded so
// mpv can never leak token-bearing URLs into logs.
//
// mpv is tied to this process with Pdeathsig, so it dies even after a hard
// crash. The kernel sends that signal when the forking OS thread exits, not
// when the process does (go.dev/issue/27505), so the fork happens on a locked
// thread that stays parked in Wait until mpv has been reaped. A parent dying
// before the child arms Pdeathsig is covered by the syscall package, which
// re-checks the parent in the child after arming it.
func execStarter(ctx context.Context, exe string, args []string) (mpvProcess, error) {
	path, err := exec.LookPath(exe)
	if err != nil {
		return nil, fmt.Errorf("executable not found: %w", err)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil // /dev/null
	cmd.Stderr = nil // /dev/null
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	ep := &execProcess{cmd: cmd, done: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		// Never unlocked: the thread may only go away with this goroutine,
		// by which point mpv is gone too.
		runtime.LockOSThread()
		err := cmd.Start()
		started <- err
		if err != nil {
			return
		}
		_ = cmd.Wait()
		close(ep.done)
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return ep, nil
}

type execProcess struct {
	cmd  *exec.Cmd
	done chan struct{}
	once sync.Once
}

func (e *execProcess) Stop() error {
	e.once.Do(
		func() {
			if e.cmd.Process == nil {
				return
			}
			_ = e.cmd.Process.Signal(syscall.SIGTERM)
			t := time.AfterFunc(
				1500*time.Millisecond,
				func() {
					select {
					case <-e.done:
					default:
						_ = e.cmd.Process.Kill()
					}
				},
			)
			go func() {
				<-e.done
				t.Stop()
			}()
		},
	)
	return nil
}

func (e *execProcess) Done() <-chan struct{} { return e.done }

const (
	// Hard memory bounds, below mpv's 150MiB/75MiB defaults. 64MiB still
	// holds 300s of lossless audio (~51MiB), so the time target is what
	// limits buffering.
	demuxerMaxBytesDefault     = "64MiB"
	demuxerMaxBackBytesDefault = "32MiB"
	// Buffer ~5 minutes ahead. Pinned because mpv's defaults are 1s of
	// readahead without the cache and ~100 hours of --cache-secs.
	demuxerReadaheadSecsDefault = "300"
	cacheSecsDefault            = "300"
)

// mpvArgs builds the mpv command line: idle daemon with no video, no
// terminal, youtube-dl disabled, an explicit ~300s multi-minute demuxer
// readahead (memory-bounded), ReplayGain track tags (when the file carries
// them) and a private JSON IPC socket.
func mpvArgs(socket string, t tuning, extra []string) []string {
	return append(
		[]string{
			"--idle=yes",
			"--no-video",
			"--no-terminal",
			"--ytdl=no",
			"--keep-open=no",
			"--no-audio-display",
			"--config=no",
			"--cache=yes",
			"--cache-secs=" + t.cacheSecs,
			"--demuxer-readahead-secs=" + t.demuxerReadaheadSecs,
			"--demuxer-max-bytes=" + t.demuxerMax,
			"--demuxer-max-back-bytes=" + t.demuxerMaxBack,
			// ReplayGain: apply track-gain tags when the file has them. Without
			// tags the gain stays at the 0 dB fallback, so untagged tracks are
			// never attenuated. Clipping stays disabled: mpv prevents clipping
			// by lowering the gain (per the peak tag) instead of distorting.
			// extra args are appended last and can override these.
			"--replaygain=track",
			"--replaygain-clip=no",
			"--replaygain-fallback=0",
			"--input-ipc-server=" + socket,
		},
		extra...,
	)
}

// ipcSocketLocation chooses a private directory for the mpv IPC socket:
// the user runtime directory when present (per-user, typically 0700 tmpfs), otherwise a
// fresh 0700 temp directory. created reports whether the directory must be
// removed at shutdown.
func ipcSocketLocation() (dir, name string, created bool, err error) {
	name = fmt.Sprintf("gmusic-mpv-%d-%s.sock", os.Getpid(), randHex(4))
	if x, rerr := desktop.RuntimeDir(); rerr == nil {
		if fi, serr := os.Stat(x); serr == nil && fi.IsDir() {
			return x, name, false, nil
		}
	}
	d, err := os.MkdirTemp("", "gmusic-player-")
	if err != nil {
		return "", "", false, err
	}
	_ = os.Chmod(d, 0o700)
	return d, name, true, nil
}

func randHex(n int) string {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		for i := range b {
			b[i] = byte(i)
		}
	}
	s := hex.EncodeToString(b)
	if len(s) > n {
		s = s[:n]
	}
	return s
}
