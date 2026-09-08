package player

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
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
func execStarter(ctx context.Context, exe string, args []string) (mpvProcess, error) {
	path, err := exec.LookPath(exe)
	if err != nil {
		return nil, fmt.Errorf("executable not found: %w", err)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil // /dev/null
	cmd.Stderr = nil // /dev/null
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ep := &execProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(ep.done)
	}()
	return ep, nil
}

type execProcess struct {
	cmd  *exec.Cmd
	done chan struct{}
	once sync.Once
}

func (e *execProcess) Stop() error {
	e.once.Do(func() {
		if e.cmd.Process == nil {
			return
		}
		_ = e.cmd.Process.Signal(syscall.SIGTERM)
		t := time.AfterFunc(1500*time.Millisecond, func() {
			select {
			case <-e.done:
			default:
				_ = e.cmd.Process.Kill()
			}
		})
		go func() {
			<-e.done
			t.Stop()
		}()
	})
	return nil
}

func (e *execProcess) Done() <-chan struct{} { return e.done }

// Demuxer cache policy: buffer up to ~5 minutes of audio ahead, hard-bounded
// in memory at 64MiB forward / 32MiB back (mpv's defaults would be 150MiB/75MiB
// and a --cache-secs of ~100 hours). The time targets are pinned explicitly
// so multi-minute buffering does not depend on mpv defaults:
// --demuxer-readahead-secs defaults to just 1s for non-cached playback (with
// the cache active it takes the max of --cache-secs and the readahead secs).
// 64MiB holds 300s of even lossless audio (~1.4Mbps ≈ 51MiB), so the byte
// bound remains the hard cap, not the limiter.
const (
	demuxerMaxBytesDefault      = "64MiB"
	demuxerMaxBackBytesDefault  = "32MiB"
	demuxerReadaheadSecsDefault = "300"
	cacheSecsDefault            = "300"
)

// mpvArgs builds the mpv command line: idle daemon with no video, no
// terminal, youtube-dl disabled, an explicit ~300s multi-minute demuxer
// readahead (memory-bounded), ReplayGain track tags (when the file carries
// them) and a private JSON IPC socket.
func mpvArgs(socket string, t tuning, extra []string) []string {
	args := []string{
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
	}
	return append(args, extra...)
}

// ipcSocketLocation chooses a private directory for the mpv IPC socket:
// XDG_RUNTIME_DIR when present (per-user, typically 0700 tmpfs), otherwise a
// fresh 0700 temp directory. created reports whether the directory must be
// removed at shutdown.
func ipcSocketLocation() (dir, name string, created bool, err error) {
	name = fmt.Sprintf("gmusic-mpv-%d-%s.sock", os.Getpid(), randHex(4))
	if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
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
