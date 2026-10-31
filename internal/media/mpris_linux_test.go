package media

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// fakeController records transport commands and serves a programmable state.
type fakeController struct {
	mu    sync.Mutex
	st    Status
	calls chan string
}

func newFakeController() *fakeController {
	return &fakeController{calls: make(chan string, 32)}
}

func (f *fakeController) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

func (f *fakeController) Play(ctx context.Context) error      { return f.record("play") }
func (f *fakeController) Pause(ctx context.Context) error     { return f.record("pause") }
func (f *fakeController) PlayPause(ctx context.Context) error { return f.record("playpause") }
func (f *fakeController) Stop(ctx context.Context) error      { return f.record("stop") }
func (f *fakeController) Next(ctx context.Context) error      { return f.record("next") }
func (f *fakeController) Previous(ctx context.Context) error  { return f.record("previous") }

func (f *fakeController) set(st Status) {
	f.mu.Lock()
	f.st = st
	f.mu.Unlock()
}

func (f *fakeController) record(name string) error {
	f.calls <- name
	return nil
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, nil))
}

func TestTrackObjectPathSanitizesID(t *testing.T) {
	cases := map[string]string{
		"tr-4830a":      mprisObjectPath + "/track/tr_4830a",
		"ab_c":          mprisObjectPath + "/track/ab_c",
		"a/b?c=d&e":     mprisObjectPath + "/track/a_b_c_d_e",
		"":              mprisObjectPath + "/track/unknown",
		"token?t=sole!": mprisObjectPath + "/track/token_t_sole_",
	}
	for in, want := range cases {
		if got := string(trackObjectPath(in)); got != want {
			t.Errorf("trackObjectPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMetadataHasNoURLsOrTokens(t *testing.T) {
	// The server constructs trackid and length itself; display strings are
	// published as the app supplied them. Everything the server generates
	// from the track must be free of URL/token material — in particular no
	// mpris:url key, since stream URLs embed auth tokens.
	m := metadataFor(
		Track{
			ID:       "tr-1",
			Title:    "https://music.example.com/rest/stream?t=abc&s=salt", // verbatim display data
			Artist:   "artist",
			Album:    "album",
			Duration: 2 * time.Minute,
		},
	)
	if _, ok := m["mpris:url"]; ok {
		t.Error("metadata contains mpris:url; stream URLs embed auth tokens")
	}
	if _, ok := m["mpris:artUrl"]; ok {
		t.Error("metadata contains mpris:artUrl; the app has no vetted art source")
	}
	id, ok := m["mpris:trackid"].Value().(dbus.ObjectPath)
	if !ok {
		t.Fatalf("mpris:trackid = %v, want an object path", m["mpris:trackid"].Value())
	}
	if containsSecretShape(string(id)) {
		t.Errorf("mpris:trackid = %q looks like a URL or token", id)
	}
	if got := m["mpris:length"].Value(); got != int64(2*time.Minute/time.Microsecond) {
		t.Errorf("mpris:length = %v, want track duration in microseconds", got)
	}
	if got, ok := m["xesam:artist"].Value().([]string); !ok || len(got) != 1 || got[0] != "artist" {
		t.Errorf("xesam:artist = %v, want [artist]", m["xesam:artist"].Value())
	}

	if empty := metadataFor(Track{}); len(empty) != 0 {
		t.Errorf("metadata for no track = %v, want empty", empty)
	}
}

// containsSecretShape reports whether s is URL-shaped or carries the t= /
// s= auth query parameters used by Subsonic stream URLs.
func containsSecretShape(s string) bool {
	for _, marker := range []string{"://", "t=abc", "s=salt"} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

func TestStatusPropsMapping(t *testing.T) {
	p := statusProps(
		Status{
			State:       Playing,
			Track:       Track{ID: "tr-9", Title: "Nine"},
			CanPlay:     true,
			CanPause:    true,
			CanNext:     true,
			CanPrevious: true,
			Volume:      150, // over-range: clamped on the wire
			Position:    2500 * time.Millisecond,
		},
	)
	if got := p["PlaybackStatus"].Value(); got != "Playing" {
		t.Errorf("PlaybackStatus = %v, want Playing", got)
	}
	if got := p["Volume"].Value(); got != 1.0 {
		t.Errorf("Volume = %v, want 1.0 (clamped)", got)
	}
	if got := p["Position"].Value(); got != int64(2500000) {
		t.Errorf("Position = %v, want 2500000 microseconds", got)
	}
	if got := p["CanSeek"].Value(); got != false {
		t.Errorf("CanSeek = %v, want false (no seek support)", got)
	}
	if got := p["CanControl"].Value(); got != true {
		t.Errorf("CanControl = %v, want true", got)
	}

	zero := statusProps(Status{})
	if got := zero["PlaybackStatus"].Value(); got != "Stopped" {
		t.Errorf("PlaybackStatus = %v, want Stopped", got)
	}
	if got := zero["Volume"].Value(); got != 0.0 {
		t.Errorf("Volume = %v, want 0.0", got)
	}
	if got := statusProps(Status{State: Paused})["PlaybackStatus"].Value(); got != "Paused" {
		t.Errorf("PlaybackStatus = %v, want Paused", got)
	}

	root := rootProps("gmusic")
	if got := root["Identity"].Value(); got != "gmusic" {
		t.Errorf("Identity = %v, want gmusic", got)
	}
	if got := root["CanQuit"].Value(); got != false {
		t.Errorf("CanQuit = %v, want false", got)
	}
}

func TestChangedPropsSkipsPositionAndUnchanged(t *testing.T) {
	before := statusProps(Status{State: Playing, Volume: 30, Position: time.Second})
	after := statusProps(Status{State: Playing, Volume: 30, Position: 2 * time.Second})
	if got := changedProps(before, after); len(got) != 0 {
		t.Errorf("position-only change emitted %v, want nothing", got)
	}

	after["Volume"] = dbus.MakeVariant(0.4)
	after["Metadata"] = dbus.MakeVariant(metadataFor(Track{ID: "x"}))
	got := changedProps(before, after)
	if len(got) != 2 {
		t.Fatalf("changed = %v, want exactly Volume and Metadata", got)
	}
	if _, ok := got["Volume"]; !ok {
		t.Error("changed is missing Volume")
	}
	if _, ok := got["Metadata"]; !ok {
		t.Error("changed is missing Metadata")
	}
	if _, ok := got["Position"]; ok {
		t.Error("changed contains Position, which must never be signalled")
	}
}

func TestServerWithoutStartIsInert(t *testing.T) {
	// No Start call anywhere: construction, updates and close must be safe
	// no-ops (this is the path every ui test exercises).
	srv := New("gmusic", newFakeController(), testLogger())
	srv.Update()
	if srv.Active() {
		t.Error("server active before Start")
	}
	srv.Close()
	if srv.Active() {
		t.Error("server active after Close")
	}
}

func TestServerCloseIsIdempotent(t *testing.T) {
	srv := New("gmusic", newFakeController(), testLogger())
	srv.Close()
	srv.Close()
	srv.Update()
}
