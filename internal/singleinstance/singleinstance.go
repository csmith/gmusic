//go:build linux

// Package singleinstance keeps one gmusic window alive per OS user. The
// first launch claims an exclusive file lock and listens on a private unix
// socket; later launches detect the held lock, ask the running window to
// raise itself over that socket and exit — before any config is read or
// playback is set up.
//
// Ownership rests entirely on a kernel flock (LOCK_EX|LOCK_NB) on a lock
// file in the user's runtime directory ($XDG_RUNTIME_DIR/gmusic, falling
// back to the private config directory). The kernel releases the lock when
// the owning process exits for any reason — clean shutdown, os.Exit or a
// crash — so a dead instance can never keep the next launch out, and two
// simultaneous launches resolve atomically to exactly one owner.
//
// Activation rides a unix socket next to the lock file. The socket file can
// outlive a crash, but only the lock owner ever listens on or unlinks it,
// so any file found after the lock was taken is provably stale and safe to
// remove. A second launch holding no lock never touches the filesystem: it
// only connects, with a bounded wait, and treats a connect failure as
// "could not signal the running instance".
//
// The lock file itself is deliberately never removed. Unlinking a lock
// file races with flocks held on the original inode (another process could
// end up owning the lock on a file that no longer names this session); a
// leftover zero-byte file is harmless.
package singleinstance

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrActive reports that another live gmusic instance owns the session.
var ErrActive = errors.New("another gmusic instance is already running")

const (
	lockName = "gmusic.lock"
	sockName = "gmusic.sock"

	// The one request the socket understands, and its replies.
	cmdRaise = "raise"
	replyOK  = "ok"
	replyErr = "err"

	// maxCommandLen bounds a request line; anything longer is refused
	// without being read to completion.
	maxCommandLen = 64

	// commandTimeout bounds one peer connection on the primary side, so a
	// hung or silent local peer can never pin the accept loop.
	commandTimeout = 2 * time.Second

	// activationQueue is how many activation requests may sit unconsumed;
	// beyond that, requests coalesce (raising twice is idempotent anyway).
	activationQueue = 8
)

// Instance is the session owned by the first launch. Keep it for the
// process lifetime: the kernel releases the lock when the process exits,
// however it exits. Close is optional and idempotent.
type Instance struct {
	// lock is held open with an exclusive flock for the process lifetime.
	lock *os.File
	ln   net.Listener

	activations chan struct{}
}

// Acquire claims the per-user single-instance session. It returns
// (instance, nil) for the owner, or (nil, ErrActive) when another live
// instance already owns it. Any other error means the session could not be
// established at all.
func Acquire() (*Instance, error) {
	dir, err := sessionDir()
	if err != nil {
		return nil, err
	}
	return acquireAt(dir)
}

// Notify asks a running instance to raise its window and waits at most
// wait for the request to be delivered and acknowledged. It reports an
// error when there is nothing to notify, or the running instance could not
// be reached in time.
func Notify(wait time.Duration) error {
	dir, err := sessionDir()
	if err != nil {
		return err
	}
	return notifyAt(dir, wait)
}

// Activations receives one value per activation request accepted from
// second launches. Requests arriving before the consumer starts (or after
// it stops) coalesce into the buffered channel; the channel is never
// closed. It returns nil on platforms without activation support.
func (i *Instance) Activations() <-chan struct{} {
	if i == nil {
		return nil
	}
	return i.activations
}

// Close stops serving activation requests, removes the socket and releases
// the lock. It never runs on the app's normal exit path (the UI exits via
// os.Exit), which is safe: the kernel drops the lock on any exit and the
// next owner reclaims a leftover socket under the lock.
func (i *Instance) Close() {
	if i == nil {
		return
	}
	if i.ln != nil {
		// Unblocks the accept loop; the socket file goes with it.
		i.ln.Close()
	}
	if i.lock != nil {
		syscall.Flock(int(i.lock.Fd()), syscall.LOCK_UN)
		i.lock.Close()
	}
}

// sessionDir resolves the private per-user directory holding the lock and
// socket: $XDG_RUNTIME_DIR/gmusic (per-user tmpfs, typically 0700), or the
// private gmusic config directory when the runtime dir is unavailable.
// Shared, world-writable locations like /tmp are never used.
func sessionDir() (string, error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		var err error
		if base, err = os.UserConfigDir(); err != nil {
			return "", fmt.Errorf("singleinstance: resolve session dir: %w", err)
		}
	}
	if !filepath.IsAbs(base) {
		return "", errors.New("singleinstance: session base directory must be absolute")
	}
	dir := filepath.Join(base, "gmusic")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("singleinstance: create %s: %w", dir, err)
	}
	// MkdirAll filters through the umask; chmod guarantees the directory
	// is private however it was created.
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("singleinstance: secure %s: %w", dir, err)
	}
	return dir, nil
}

// acquireAt takes the lock in dir and, as owner, starts serving activation
// requests on the socket beside it.
func acquireAt(dir string) (*Instance, error) {
	lock, err := os.OpenFile(filepath.Join(dir, lockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("singleinstance: open lock: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrActive
		}
		return nil, fmt.Errorf("singleinstance: lock: %w", err)
	}

	inst := &Instance{lock: lock, activations: make(chan struct{}, activationQueue)}
	if err := inst.listenAt(dir); err != nil {
		inst.Close()
		return nil, err
	}
	go inst.serve()
	return inst, nil
}

// listenAt binds the activation socket. Any existing socket file is stale
// by construction: only the lock owner removes it, and the lock was just
// taken, so its previous owner must be gone.
func (i *Instance) listenAt(dir string) error {
	path := filepath.Join(dir, sockName)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("singleinstance: remove stale socket: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("singleinstance: listen: %w", err)
	}
	// The containing directory is 0700, but keep the socket itself
	// user-only too, independent of any umask.
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return fmt.Errorf("singleinstance: secure socket: %w", err)
	}
	i.ln = ln
	return nil
}

// serve accepts activation requests until the listener is closed.
func (i *Instance) serve() {
	for {
		conn, err := i.ln.Accept()
		if err != nil {
			return
		}
		go i.handle(conn)
	}
}

// handle serves one peer: one request line in, one reply line out, all
// under a deadline so a silent peer cannot hold resources.
func (i *Instance) handle(conn net.Conn) {
	defer conn.Close()
	deadline := time.Now().Add(commandTimeout)
	conn.SetDeadline(deadline)

	cmd, err := readCommand(conn)
	if err != nil {
		return
	}
	switch cmd {
	case cmdRaise:
		// Non-blocking: a request beyond the queue coalesces away — the
		// window is already being raised.
		select {
		case i.activations <- struct{}{}:
		default:
		}
		writeLine(conn, replyOK)
	default:
		writeLine(conn, replyErr)
	}
}

// notifyAt delivers a raise request to the owner's socket in dir, bounded
// by the wait: dial, write and acknowledgement share one deadline.
func notifyAt(dir string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	d := net.Dialer{Deadline: deadline}
	var conn net.Conn
	for {
		var err error
		conn, err = d.Dial("unix", filepath.Join(dir, sockName))
		if err == nil {
			break
		}
		// The owner takes the lock before publishing its socket. A stale
		// socket can also remain until the new owner replaces it.
		remaining := time.Until(deadline)
		if remaining <= 0 || (!errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.ECONNREFUSED)) {
			return fmt.Errorf("singleinstance: reach running instance: %w", err)
		}
		time.Sleep(min(10*time.Millisecond, remaining))
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("singleinstance: set deadline: %w", err)
	}
	if err := writeLine(conn, cmdRaise); err != nil {
		return fmt.Errorf("singleinstance: send raise request: %w", err)
	}
	reply, err := readCommand(conn)
	if err != nil {
		return fmt.Errorf("singleinstance: read reply: %w", err)
	}
	if reply != replyOK {
		return fmt.Errorf("singleinstance: running instance rejected the request")
	}
	return nil
}

// readCommand reads one short newline-terminated request line, refusing
// anything longer than maxCommandLen.
func readCommand(conn net.Conn) (string, error) {
	var buf [maxCommandLen]byte
	n := 0
	var one [1]byte
	for {
		if _, err := io.ReadFull(conn, one[:]); err != nil {
			return "", err
		}
		if one[0] == '\n' {
			return string(buf[:n]), nil
		}
		if n == len(buf) {
			return "", errors.New("singleinstance: command too long")
		}
		buf[n] = one[0]
		n++
	}
}

// writeLine writes one newline-terminated reply line.
func writeLine(conn net.Conn, s string) error {
	_, err := io.WriteString(conn, s+"\n")
	return err
}
