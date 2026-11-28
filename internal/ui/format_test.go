package ui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

func TestFormatDuration(t *testing.T) {
	cases := []struct {
		seconds int
		want    string
	}{
		{0, "0:00"},
		{5, "0:05"},
		{59, "0:59"},
		{60, "1:00"},
		{61, "1:01"},
		{3599, "59:59"},
		{3600, "1:00:00"},
		{3661, "1:01:01"},
		{86399, "23:59:59"},
		{-4, "0:00"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, formatDuration(c.seconds), "formatDuration(%d)", c.seconds)
	}
}

func TestPlaylistSummary(t *testing.T) {
	cases := []struct {
		count, duration int
		want            string
	}{
		{0, 0, "0 tracks · 0:00"},
		{1, 45, "1 track · 0:45"},
		{12, 47 * 60, "12 tracks · 47:00"},
		{2, 3600 + 24, "2 tracks · 1:00:24"},
		{-3, 60, "0 tracks · 1:00"}, // negative server SongCount clamps to zero
		{-1, 0, "0 tracks · 0:00"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, playlistSummary(c.count, c.duration), "playlistSummary(%d, %d)", c.count, c.duration)
	}
}

func TestTrackPositionTag(t *testing.T) {
	cases := []struct {
		n    int
		want string
	}{
		{1, "#1"},
		{3, "#3"},
		{12, "#12"},
		{0, ""}, // position unknown: no tag
		{-1, ""},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, trackPositionTag(c.n), "trackPositionTag(%d)", c.n)
	}
}

func TestSumDurations(t *testing.T) {
	tracks := []navidrome.Track{
		{Duration: 10},
		{Duration: 65},
		{},
	}
	assert.Equal(t, 75, sumDurations(tracks), "sumDurations")
	assert.Equal(t, 0, sumDurations(nil), "sumDurations(nil)")
}

func TestClamp01(t *testing.T) {
	cases := []struct{ in, want float64 }{
		{-1, 0},
		{0, 0},
		{0.5, 0.5},
		{1, 1},
		{1.5, 1},
	}
	for _, c := range cases {
		assert.InDelta(t, c.want, clamp01(c.in), 1e-9, "clamp01(%v)", c.in)
	}
}

func TestSliderToVolume(t *testing.T) {
	cases := []struct {
		in   float32
		want float64
	}{
		{0, 0},
		{0.7, 70},
		{1, 100},
		{-0.5, 0}, // clamped
		{1.5, 100},
	}
	for _, c := range cases {
		assert.InDelta(t, c.want, sliderToVolume(c.in), 1e-9, "sliderToVolume(%v)", c.in)
	}
}

func TestVolumePercent(t *testing.T) {
	cases := []struct {
		in   float64
		want int
	}{
		{0, 0},
		{69.5, 70},
		{100, 100},
		{-3, 0},
		{142, 100},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, volumePercent(c.in), "volumePercent(%v)", c.in)
	}
}

func TestValidateConnectInput(t *testing.T) {
	cases := []struct {
		url, user string
		wantEmpty bool
	}{
		{"https://music.example.com", "chris", true},
		{"  https://music.example.com  ", " chris ", true},
		{"", "chris", false},
		{"   ", "chris", false},
		{"https://music.example.com", "", false},
	}
	for _, c := range cases {
		got := validateConnectInput(c.url, c.user)
		assert.Equal(t, c.wantEmpty, got == "", "validateConnectInput(%q, %q) = %q", c.url, c.user, got)
	}
}

func TestRedactURLs(t *testing.T) {
	cases := []struct{ in, want string }{
		{
			"no urls here",
			"no urls here",
		},
		{
			"open failed: https://host/rest/stream?id=1&t=secret&s=salt busy",
			"open failed: <url> busy",
		},
		{
			"two: http://a.b/c?x=1 and https://d.e/f",
			"two: <url> and <url>",
		},
		{
			"trailing https://host/token-at-end",
			"trailing <url>",
		},
		{
			"quoted \"https://h/x?y=z\" end",
			"quoted \"<url>\" end",
		},
		{
			"http without url",
			"http without url",
		},
		{
			"https only word",
			"https only word",
		},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, redactURLs(c.in), "redactURLs(%q)", c.in)
	}
}

func TestFriendlyPlayerError(t *testing.T) {
	err := fmt.Errorf("locate mpv: %w", errors.New("executable file not found in $PATH"))
	got := friendlyPlayerError(err)
	assert.True(t, strings.HasPrefix(got, "mpv was not found"), "friendlyPlayerError(missing mpv) = %q", got)

	err = errors.New("open failed: https://host/stream?t=secret busy")
	assert.Equal(
		t,
		"open failed: <url> busy",
		friendlyPlayerError(err),
		"friendlyPlayerError(url leak) must be redacted",
	)
}

func TestNowPlayingText(t *testing.T) {
	empty := player.State{}
	assert.Equal(t, "Nothing playing", nowPlayingText(empty), "nowPlayingText(empty)")
	q := []player.Track{
		{Title: "Song", Artist: "Duo"},
		{Title: "Next", Artist: ""},
	}
	assert.Equal(t, "Song — Duo", nowPlayingText(player.State{Queue: q, Index: 0, Playing: true}), "nowPlayingText")
	assert.Equal(t, "Next", nowPlayingText(player.State{Queue: q, Index: 1, Paused: true}), "nowPlayingText(no artist)")
	// Out-of-range and idle states show nothing rather than a track.
	assert.Equal(
		t,
		"Nothing playing",
		nowPlayingText(player.State{Queue: q, Index: 5}),
		"nowPlayingText(index out of range)",
	)
	// A loaded queue keeps its track visible in the transport even when
	// nothing is actively playing or paused.
	assert.Equal(t, "Song — Duo", nowPlayingText(player.State{Queue: q, Index: 0}), "nowPlayingText(idle, loaded)")
}

func TestNowPlayingID(t *testing.T) {
	ps := player.State{
		Queue: []player.Track{
			{ID: "a"},
			{ID: "b"},
		},
		Index:   1,
		Playing: true,
	}
	assert.Equal(t, "b", nowPlayingID(ps), "nowPlayingID")
	ps.Index = -1
	assert.Empty(t, nowPlayingID(ps), "nowPlayingID(index -1)")
	ps.Index, ps.Playing = 0, false
	assert.Empty(t, nowPlayingID(ps), "nowPlayingID(idle)")
	ps.Loading = true
	assert.Equal(t, "a", nowPlayingID(ps), "nowPlayingID(loading)")
}

func TestProgressRatio(t *testing.T) {
	cases := []struct {
		ps   player.State
		want float32
	}{
		{
			player.State{},
			0,
		},
		{
			player.State{Duration: 0, Position: 10},
			0,
		},
		{
			player.State{Duration: 100, Position: 25},
			0.25,
		},
		{
			player.State{Duration: 100, Position: 130},
			1,
		}, // buffered past end
		{
			player.State{Duration: 100, Position: -5},
			0,
		},
	}
	for i, c := range cases {
		assert.InDelta(t, c.want, progressRatio(c.ps), 1e-6, "case %d: progressRatio", i)
	}
}

func TestTransportErrPrecedence(t *testing.T) {
	s := snapshot{}
	assert.Empty(t, s.transportErr(), "transportErr(empty)")
	s = snapshot{
		playerErr: "mpv missing",
		opErr:     "play: boom",
		ps:        player.State{Error: "player err"},
	}
	assert.Equal(t, "play: boom", s.transportErr(), "transportErr precedence")
	s.opErr = ""
	assert.Equal(t, "mpv missing", s.transportErr(), "transportErr fallback")
	s.playerErr = ""
	assert.Equal(t, "player err", s.transportErr(), "transportErr last resort")
}

func TestItoa64(t *testing.T) {
	cases := map[int64]string{
		0: "0", 1: "1", 9: "9", 12: "12", 12345: "12345",
		-1: "-1", -42: "-42",
		9223372036854775807:  "9223372036854775807",
		-9223372036854775808: "-9223372036854775808",
	}
	for in, want := range cases {
		assert.Equal(t, want, itoa64(in), "itoa64(%d)", in)
	}
	// itoa delegates to the same formatter.
	assert.Equal(t, "365", itoa(365), "itoa(365)")
}

func TestNowPlayingTempRun(t *testing.T) {
	// While stopped, the parked entry keeps the transport bar and desktop
	// surfaces showing the last track.
	ps := player.State{
		Queue: []player.Track{
			{ID: "t1", Title: "One", Artist: "Duo"},
		},
		Index: 0,
		PlayNext: []player.Track{
			{ID: "x1", Title: "Temp", Artist: "Guest"},
		},
		PlayNextPos: 0,
		Playing:     true,
	}

	// While the source track plays (run armed behind it), the source entry
	// is the current one.
	assert.Equal(t, "t1", nowPlayingID(ps), "nowPlayingID(source playing)")

	// Run armed with nothing loaded: nothing is current.
	idle := ps
	idle.Playing = false
	assert.Empty(t, nowPlayingID(idle), "nowPlayingID(armed, idle)")

	// Temp track current: its ID wins over Queue[Index].
	ps.PlayNextActive = true
	assert.Equal(t, "x1", nowPlayingID(ps), "nowPlayingID(temp current)")
	tr := nowPlayingTrack(ps)
	if assert.NotNil(t, tr, "nowPlayingTrack(temp current)") {
		assert.Equal(t, "x1", tr.ID, "nowPlayingTrack(temp current) must be the temp track")
	}

	// Stopped mid-run: the strict gate clears, the parked temp track stays.
	stopped := ps
	stopped.Playing = false
	assert.Empty(t, nowPlayingID(stopped), "nowPlayingID(stopped mid-run)")
	tr = nowPlayingTrack(stopped)
	if assert.NotNil(t, tr, "nowPlayingTrack(stopped mid-run)") {
		assert.Equal(t, "x1", tr.ID, "nowPlayingTrack(stopped mid-run) must be the interrupted temp track")
	}

	// Stopped on the source: the parked source entry stays visible.
	drained := ps
	drained.PlayNextActive = false
	tr = nowPlayingTrack(drained)
	if assert.NotNil(t, tr, "nowPlayingTrack(stopped, no run)") {
		assert.Equal(t, "t1", tr.ID, "nowPlayingTrack(stopped, no run) must be the parked source entry")
	}
}

func TestTrackLine(t *testing.T) {
	assert.Equal(t, "Song — Duo", trackLine("Song", "Duo"), "trackLine")
	assert.Equal(t, "Song", trackLine("Song", ""), "trackLine(no artist)")
}

func TestHasProgramme(t *testing.T) {
	assert.False(t, hasProgramme(player.State{}), "empty state has no programme")
	assert.True(
		t,
		hasProgramme(player.State{
			Queue: []player.Track{
				{},
			},
		}),
		"queue is a programme",
	)
	assert.True(
		t,
		hasProgramme(player.State{
			PlayNext: []player.Track{
				{},
			},
		}),
		"an armed play-next run is a programme",
	)
}
