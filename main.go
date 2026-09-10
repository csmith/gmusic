// Command gmusic is a native Gio desktop client for Navidrome music
// servers: playlist browsing and mpv-backed playback in a single window.
package main

import (
	"log/slog"
	"os"

	"github.com/csmith/envflag/v2"
	"github.com/csmith/slogflags"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/ui"
)

func main() {
	// Log level and format are user-configurable via --log.level and
	// --log.format.
	envflag.Parse()
	logger := slogflags.Logger(slogflags.WithSetDefault(true), slogflags.WithWriter(os.Stderr))
	slog.Info("gmusic starting")

	path, err := config.DefaultPath()
	if err != nil {
		slog.Error("resolving config path", "err", err)
		os.Exit(1)
	}

	cfg, err := config.Load(path)
	if err != nil {
		slog.Error("loading config", "err", err)
		os.Exit(1)
	}

	app := ui.New(cfg, path, logger)
	app.Run()
}
