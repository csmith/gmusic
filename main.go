// Command gmusic is a native Gio desktop client for Navidrome music
// servers: playlist browsing and mpv-backed playback in a single window.
package main

import (
	"fmt"
	"log/slog"
	"os"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/ui"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	path, err := config.DefaultPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	app := ui.New(cfg, path, logger)
	app.Run()
}
