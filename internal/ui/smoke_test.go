package ui

import (
	"os"
	"strconv"
	"testing"
	"time"

	"gioui.org/app"
	"gioui.org/io/system"
	"gioui.org/op"
	"gioui.org/unit"
	"github.com/stretchr/testify/assert"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
)

func TestXvfbVisualSmoke(t *testing.T) {
	// Renders the real window on a real display so the painted result can be
	// inspected. It runs only with a display and GMUSIC_XVFB_SMOKE set to the
	// seconds to stay open, e.g.
	//
	//	Xvfb :77 -screen 0 1280x800x24 &
	//	DISPLAY=:77 GMUSIC_XVFB_SMOKE=10 go test ./internal/ui -run TestXvfbVisualSmoke &
	//	sleep 2; DISPLAY=:77 import -window root /tmp/shot-form.png
	//	sleep 6; DISPLAY=:77 import -window root /tmp/shot-online.png
	//
	// The first seconds show the first-run form, then the online browser with
	// a playing track.
	secs, err := strconv.Atoi(os.Getenv("GMUSIC_XVFB_SMOKE"))
	if err != nil || secs < 4 || os.Getenv("DISPLAY") == "" {
		t.Skip("set GMUSIC_XVFB_SMOKE=<seconds> plus DISPLAY to run the visual smoke")
	}

	w := new(app.Window)
	w.Option(
		app.Size(unit.Dp(windowWidthDp), unit.Dp(windowHeightDp)),
		app.Title("gmusic visual smoke"),
	)
	a := newTestApp(t, config.Config{})

	done := make(chan struct{})
	defer func() {
		w.Perform(system.ActionClose)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			assert.Fail(t, "visual smoke window did not close")
		}
	}()
	go func() {
		defer close(done)
		var ops op.Ops
		started := time.Now()
		online := false
		for {
			switch e := w.Event().(type) {
			case app.DestroyEvent:
				return
			case app.FrameEvent:
				// All snapshot/widget mutations stay on the frame goroutine.
				if !online && time.Since(started) >= 3*time.Second {
					goOnline(a)
					a.mu.Lock()
					a.metaByID = map[string]navidrome.Track{
						"t1": {ID: "t1", Rating: 3, Starred: "2024-05-01T10:00:00Z"},
					}
					a.mu.Unlock()
					online = true
				}
				gtx := app.NewContext(&ops, e)
				a.frame(gtx)
				e.Frame(gtx.Ops)
				// Keep the window live: Gio only redraws when something
				// invalidates, and an idle GL window does not preserve its
				// last presented buffer — a stale frame would go black.
				w.Invalidate()
			}
		}
	}()

	time.Sleep(time.Duration(secs) * time.Second)
}
