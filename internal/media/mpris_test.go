package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeController records transport commands and serves a stopped state.
type fakeController struct {
	calls     chan string
	ratingErr error
	rated     []rated
}

type rated struct {
	id     string
	rating int
}

func newFakeController() *fakeController {
	return &fakeController{calls: make(chan string, 32)}
}

func (f *fakeController) Status() Status {
	return Status{}
}

func (f *fakeController) Play(ctx context.Context) error      { return f.record("play") }
func (f *fakeController) Pause(ctx context.Context) error     { return f.record("pause") }
func (f *fakeController) PlayPause(ctx context.Context) error { return f.record("playpause") }
func (f *fakeController) Stop(ctx context.Context) error      { return f.record("stop") }
func (f *fakeController) Next(ctx context.Context) error      { return f.record("next") }
func (f *fakeController) Previous(ctx context.Context) error  { return f.record("previous") }

func (f *fakeController) SetRating(ctx context.Context, id string, rating int) error {
	f.rated = append(f.rated, rated{id, rating})
	return f.ratingErr
}

func (f *fakeController) record(name string) error {
	f.calls <- name
	return nil
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, nil))
}

func TestTrackObjectPathEncodesID(t *testing.T) {
	cases := map[string]string{
		"Ab09":          mprisObjectPath + "/track/Ab09",
		"tr-4830a":      mprisObjectPath + "/track/tr_2d4830a",
		"ab_c":          mprisObjectPath + "/track/ab_5fc",
		"token?t=sole!": mprisObjectPath + "/track/token_3ft_3dsole_21",
	}
	for in, want := range cases {
		path := trackObjectPath(in)
		assert.Equal(t, want, string(path), "trackObjectPath(%q)", in)
		assert.True(t, path.IsValid(), "trackObjectPath(%q) is not a valid object path", in)
	}
}

func TestTrackIDFromPathRoundTrips(t *testing.T) {
	// IDs that the old lossy encoding collapsed onto one path.
	ids := []string{"a-b", "a_b", "a.b", "a_2db", "ünï", "a/b?c=d&e"}
	seen := map[dbus.ObjectPath]string{}
	for _, id := range ids {
		path := trackObjectPath(id)
		require.NotContains(t, seen, path, "%q and %q share a path", id, seen[path])
		seen[path] = id
		got, ok := trackIDFromPath(path)
		require.True(t, ok, "path %q for %q not accepted", path, id)
		assert.Equal(t, id, got)
	}
}

func TestTrackIDFromPathRejectsForeignPaths(t *testing.T) {
	for _, p := range []string{
		mprisObjectPath,
		mprisObjectPath + "/track/",
		"/org/mpris/MediaPlayer2/TrackList/NoTrack",
		mprisObjectPath + "/track/a_2",   // truncated escape
		mprisObjectPath + "/track/a_zz",  // not hex
		mprisObjectPath + "/track/a_2D",  // not the canonical lowercase
		mprisObjectPath + "/track/a_61b", // escapes a letter kept as-is
	} {
		_, ok := trackIDFromPath(dbus.ObjectPath(p))
		assert.False(t, ok, "%q accepted", p)
	}
}

func TestSetRatingCallsController(t *testing.T) {
	ctrl := newFakeController()
	r := &ratingIface{svc: New("gmusic", ctrl, testLogger())}
	assert.Nil(t, r.SetRating(trackObjectPath("tr-1"), 4))
	assert.Nil(t, r.SetRating(trackObjectPath("tr-1"), 0))
	assert.Equal(
		t,
		[]rated{
			{"tr-1", 4},
			{"tr-1", 0},
		},
		ctrl.rated,
	)
}

func TestSetRatingErrors(t *testing.T) {
	ctrl := newFakeController()
	r := &ratingIface{svc: New("gmusic", ctrl, testLogger())}

	for _, rating := range []int32{-1, 6} {
		derr := r.SetRating(trackObjectPath("tr-1"), rating)
		require.NotNil(t, derr)
		assert.Equal(t, ifaceRating+".Error.InvalidRating", derr.Name)
	}
	derr := r.SetRating(dbus.ObjectPath(mprisObjectPath+"/track/a_zz"), 3)
	require.NotNil(t, derr)
	assert.Equal(t, ifaceRating+".Error.UnknownTrack", derr.Name)
	assert.Empty(t, ctrl.rated, "invalid calls must not reach the controller")

	ctrl.ratingErr = fmt.Errorf("lookup: %w", ErrUnknownTrack)
	derr = r.SetRating(trackObjectPath("tr-1"), 3)
	require.NotNil(t, derr)
	assert.Equal(t, ifaceRating+".Error.UnknownTrack", derr.Name)

	ctrl.ratingErr = errors.New("server refused")
	derr = r.SetRating(trackObjectPath("tr-1"), 3)
	require.NotNil(t, derr)
	assert.Equal(t, ifaceRating+".Error.Failed", derr.Name)
	assert.Equal(t, []any{"server refused"}, derr.Body)
}

func TestIntrospectionListsRatingInterface(t *testing.T) {
	node := introspection(mprisObjectPath)
	var methods []introspect.Method
	for _, iface := range node.Interfaces {
		if iface.Name == ifaceRating {
			methods = iface.Methods
		}
	}
	require.Len(t, methods, 1)
	assert.Equal(t, "SetRating", methods[0].Name)
	assert.Equal(
		t,
		[]introspect.Arg{
			{Name: "trackid", Type: "o", Direction: "in"},
			{Name: "rating", Type: "i", Direction: "in"},
		},
		methods[0].Args,
	)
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
	assert.NotContains(t, m, "mpris:url", "stream URLs embed auth tokens")
	assert.NotContains(t, m, "mpris:artUrl", "no local cover file")
	assert.NotContains(t, m, "xesam:userRating", "unrated")
	id, ok := m["mpris:trackid"].Value().(dbus.ObjectPath)
	require.True(t, ok, "mpris:trackid = %v, want an object path", m["mpris:trackid"].Value())
	assert.False(t, containsSecretShape(string(id)), "mpris:trackid = %q looks like a URL or token", id)
	assert.Equal(t, int64(2*time.Minute/time.Microsecond), m["mpris:length"].Value(), "mpris:length in microseconds")
	assert.Equal(t, []string{"artist"}, m["xesam:artist"].Value())

	assert.Empty(t, metadataFor(Track{}))
}

func TestMetadataRatingAndArt(t *testing.T) {
	m := metadataFor(Track{ID: "tr-1", Rating: 4, ArtPath: "/home/u/.cache/gmusic/art/a b.jpg"})
	assert.InDelta(t, 0.8, m["xesam:userRating"].Value(), 1e-9)
	assert.Equal(t, "file:///home/u/.cache/gmusic/art/a%20b.jpg", m["mpris:artUrl"].Value())

	// Only absolute local paths become URLs: anything else is left out.
	m = metadataFor(Track{ID: "tr-1", ArtPath: "https://music.example.com/rest/getCoverArt?t=abc"})
	assert.NotContains(t, m, "mpris:artUrl")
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
	assert.Equal(t, "Playing", p["PlaybackStatus"].Value())
	assert.InDelta(t, 1.0, p["Volume"].Value(), 1e-9, "volume is clamped")
	assert.Equal(t, int64(2500000), p["Position"].Value(), "position in microseconds")
	assert.Equal(t, false, p["CanSeek"].Value(), "no seek support")
	assert.Equal(t, true, p["CanControl"].Value())

	zero := statusProps(Status{})
	assert.Equal(t, "Stopped", zero["PlaybackStatus"].Value())
	assert.InDelta(t, 0.0, zero["Volume"].Value(), 1e-9)
	assert.Equal(t, "Paused", statusProps(Status{State: Paused})["PlaybackStatus"].Value())

	root := rootProps("gmusic")
	assert.Equal(t, "gmusic", root["Identity"].Value())
	assert.Equal(t, false, root["CanQuit"].Value())
}

func TestChangedPropsSkipsPositionAndUnchanged(t *testing.T) {
	before := statusProps(Status{State: Playing, Volume: 30, Position: time.Second})
	after := statusProps(Status{State: Playing, Volume: 30, Position: 2 * time.Second})
	assert.Empty(t, changedProps(before, after), "position-only change must emit nothing")

	after["Volume"] = dbus.MakeVariant(0.4)
	after["Metadata"] = dbus.MakeVariant(metadataFor(Track{ID: "x"}))
	got := changedProps(before, after)
	require.Len(t, got, 2, "want exactly Volume and Metadata")
	assert.Contains(t, got, "Volume")
	assert.Contains(t, got, "Metadata")
	assert.NotContains(t, got, "Position", "Position must never be signalled")
}

func TestServerWithoutStartIsInert(t *testing.T) {
	// No Start call anywhere: construction, updates and close must be safe
	// no-ops (this is the path every ui test exercises).
	srv := New("gmusic", newFakeController(), testLogger())
	srv.Update()
	assert.False(t, srv.Active(), "server active before Start")
	srv.Close()
	assert.False(t, srv.Active(), "server active after Close")
}

func TestServerCloseIsIdempotent(t *testing.T) {
	srv := New("gmusic", newFakeController(), testLogger())
	srv.Close()
	srv.Close()
	srv.Update()
}
