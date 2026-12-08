// Command gmusic is a native Gio desktop client for Navidrome music
// servers: playlist browsing and mpv-backed playback in a single window.
package main

import (
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/csmith/envflag/v2"
	"github.com/csmith/slogflags"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/singleinstance"
	"chameth.com/gmusic/internal/ui"
)

// activationWait bounds how long a second launch waits for the running
// instance to acknowledge the raise request.
const activationWait = 3 * time.Second

func main() {
	// Log level and format are user-configurable via --log.level and
	// --log.format.
	envflag.Parse()
	logger := slogflags.Logger(slogflags.WithSetDefault(true), slogflags.WithWriter(os.Stderr))
	slog.Info("gmusic starting")

	// One window per OS user. A second launch hands the activation request
	// to the running instance and exits before any config is read or any
	// playback machinery is set up.
	inst, err := singleinstance.Acquire()
	if errors.Is(err, singleinstance.ErrActive) {
		if nerr := singleinstance.Notify(activationWait); nerr != nil {
			slog.Warn("gmusic is already running, but it could not be asked to raise its window", "err", nerr)
			os.Exit(1)
		}
		slog.Info("gmusic is already running; asked it to raise its window")
		os.Exit(0)
	}
	if err != nil {
		slog.Error("claiming the single-instance session", "err", err)
		os.Exit(1)
	}
	defer inst.Close()

	store, err := config.Open()
	if err != nil {
		slog.Error("resolving config path", "err", err)
		os.Exit(1)
	}

	cfg, err := store.Load()
	if err != nil {
		slog.Error("loading config", "err", err)
		os.Exit(1)
	}

	st, err := store.LoadState()
	if err != nil {
		slog.Error("loading state", "err", err)
		os.Exit(1)
	}

	app := ui.New(cfg, st, store, logger)
	// Activation requests are consumed as they come; the window may not
	// exist yet, in which case ui.App queues the request until it does.
	if activations := inst.Activations(); activations != nil {
		go func() {
			for range activations {
				app.Raise()
			}
		}()
	}
	app.Run()
}
