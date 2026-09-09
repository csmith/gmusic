package ui

import (
	"errors"
	"fmt"
	"testing"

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
		if got := formatDuration(c.seconds); got != c.want {
			t.Errorf("formatDuration(%d) = %q, want %q", c.seconds, got, c.want)
		}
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
		if got := playlistSummary(c.count, c.duration); got != c.want {
			t.Errorf("playlistSummary(%d, %d) = %q, want %q", c.count, c.duration, got, c.want)
		}
	}
}

// TestTrackPositionTag covers the album column's position tag: "#N" when
// the position is known, nothing when it is not.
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
		if got := trackPositionTag(c.n); got != c.want {
			t.Errorf("trackPositionTag(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestSumDurations(t *testing.T) {
	tracks := []navidrome.Track{{Duration: 10}, {Duration: 65}, {}}
	if got := sumDurations(tracks); got != 75 {
		t.Errorf("sumDurations = %d, want 75", got)
	}
	if got := sumDurations(nil); got != 0 {
		t.Errorf("sumDurations(nil) = %d, want 0", got)
	}
}

func TestClamp01(t *testing.T) {
	cases := []struct{ in, want float64 }{
		{-1, 0}, {0, 0}, {0.5, 0.5}, {1, 1}, {1.5, 1},
	}
	for _, c := range cases {
		if got := clamp01(c.in); got != c.want {
			t.Errorf("clamp01(%v) = %v, want %v", c.in, got, c.want)
		}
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
		if got := sliderToVolume(c.in); got != c.want {
			t.Errorf("sliderToVolume(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestVolumePercent(t *testing.T) {
	cases := []struct {
		in   float64
		want int
	}{
		{0, 0}, {69.5, 70}, {100, 100}, {-3, 0}, {142, 100},
	}
	for _, c := range cases {
		if got := volumePercent(c.in); got != c.want {
			t.Errorf("volumePercent(%v) = %d, want %d", c.in, got, c.want)
		}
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
		if (got == "") != c.wantEmpty {
			t.Errorf("validateConnectInput(%q, %q) = %q, wantEmpty=%v", c.url, c.user, got, c.wantEmpty)
		}
	}
}

func TestRedactURLs(t *testing.T) {
	cases := []struct{ in, want string }{
		{"no urls here", "no urls here"},
		{
			"open failed: https://host/rest/stream?id=1&t=secret&s=salt busy",
			"open failed: <url> busy",
		},
		{
			"two: http://a.b/c?x=1 and https://d.e/f",
			"two: <url> and <url>",
		},
		{"trailing https://host/token-at-end", "trailing <url>"},
		{
			"quoted \"https://h/x?y=z\" end",
			"quoted \"<url>\" end",
		},
		{"http without url", "http without url"},
		{"https only word", "https only word"},
	}
	for _, c := range cases {
		if got := redactURLs(c.in); got != c.want {
			t.Errorf("redactURLs(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFriendlyPlayerError(t *testing.T) {
	err := fmt.Errorf("locate mpv: %w", errors.New("executable file not found in $PATH"))
	got := friendlyPlayerError(err)
	if want := "mpv was not found"; len(got) < len(want) || got[:len(want)] != want {
		t.Errorf("friendlyPlayerError(missing mpv) = %q, want prefix %q", got, want)
	}

	err = fmt.Errorf("open failed: https://host/stream?t=secret busy")
	got = friendlyPlayerError(err)
	if got != "open failed: <url> busy" {
		t.Errorf("friendlyPlayerError(url leak) = %q, want redacted", got)
	}
}

func TestNowPlayingText(t *testing.T) {
	empty := player.State{}
	if got := nowPlayingText(empty); got != "Nothing playing" {
		t.Errorf("nowPlayingText(empty) = %q", got)
	}
	q := []player.Track{{Title: "Song", Artist: "Duo"}, {Title: "Next", Artist: ""}}
	if got := nowPlayingText(player.State{Queue: q, Index: 0, Playing: true}); got != "Song — Duo" {
		t.Errorf("nowPlayingText = %q, want %q", got, "Song — Duo")
	}
	if got := nowPlayingText(player.State{Queue: q, Index: 1, Paused: true}); got != "Next" {
		t.Errorf("nowPlayingText(no artist) = %q, want %q", got, "Next")
	}
	// Out-of-range and idle states show nothing rather than a track.
	if got := nowPlayingText(player.State{Queue: q, Index: 5}); got != "Nothing playing" {
		t.Errorf("nowPlayingText(index out of range) = %q", got)
	}
	// A loaded queue keeps its track visible in the transport even when
	// nothing is actively playing or paused.
	if got := nowPlayingText(player.State{Queue: q, Index: 0}); got != "Song — Duo" {
		t.Errorf("nowPlayingText(idle, loaded) = %q", got)
	}
}

func TestNowPlayingID(t *testing.T) {
	ps := player.State{Queue: []player.Track{{ID: "a"}, {ID: "b"}}, Index: 1, Playing: true}
	if got := nowPlayingID(ps); got != "b" {
		t.Errorf("nowPlayingID = %q, want b", got)
	}
	ps.Index = -1
	if got := nowPlayingID(ps); got != "" {
		t.Errorf("nowPlayingID(index -1) = %q, want empty", got)
	}
	ps.Index, ps.Playing = 0, false
	if got := nowPlayingID(ps); got != "" {
		t.Errorf("nowPlayingID(idle) = %q, want empty", got)
	}
	ps.Loading = true
	if got := nowPlayingID(ps); got != "a" {
		t.Errorf("nowPlayingID(loading) = %q, want a", got)
	}
}

func TestProgressRatio(t *testing.T) {
	cases := []struct {
		ps   player.State
		want float32
	}{
		{player.State{}, 0},
		{player.State{Duration: 0, Position: 10}, 0},
		{player.State{Duration: 100, Position: 25}, 0.25},
		{player.State{Duration: 100, Position: 130}, 1}, // buffered past end
		{player.State{Duration: 100, Position: -5}, 0},
	}
	for i, c := range cases {
		if got := progressRatio(c.ps); got != c.want {
			t.Errorf("case %d: progressRatio = %v, want %v", i, got, c.want)
		}
	}
}

func TestTransportErrPrecedence(t *testing.T) {
	s := snapshot{}
	if got := s.transportErr(); got != "" {
		t.Errorf("transportErr(empty) = %q", got)
	}
	s = snapshot{playerErr: "mpv missing", opErr: "play: boom", ps: player.State{Error: "player err"}}
	if got := s.transportErr(); got != "play: boom" {
		t.Errorf("transportErr precedence = %q, want op error", got)
	}
	s.opErr = ""
	if got := s.transportErr(); got != "mpv missing" {
		t.Errorf("transportErr fallback = %q, want player error", got)
	}
	s.playerErr = ""
	if got := s.transportErr(); got != "player err" {
		t.Errorf("transportErr last resort = %q, want player state error", got)
	}
}

func TestItoa64(t *testing.T) {
	cases := map[int64]string{
		0: "0", 1: "1", 9: "9", 12: "12", 12345: "12345",
		-1: "-1", -42: "-42",
		9223372036854775807:  "9223372036854775807",
		-9223372036854775808: "-9223372036854775808",
	}
	for in, want := range cases {
		if got := itoa64(in); got != want {
			t.Errorf("itoa64(%d) = %q, want %q", in, got, want)
		}
	}
	// itoa delegates to the same formatter.
	if got := itoa(365); got != "365" {
		t.Errorf("itoa(365) = %q, want 365", got)
	}
}

// nowPlayingID and nowPlayingTrack follow the effective programme: a
// temporary play-next track while one is current, the source entry
// otherwise — and, while stopped, the parked entry that keeps the
// transport bar and desktop surfaces showing the last track.
func TestNowPlayingTempRun(t *testing.T) {
	ps := player.State{
		Queue:       []player.Track{{ID: "t1", Title: "One", Artist: "Duo"}},
		Index:       0,
		PlayNext:    []player.Track{{ID: "x1", Title: "Temp", Artist: "Guest"}},
		PlayNextPos: 0,
		Playing:     true,
	}

	// While the source track plays (run armed behind it), the source entry
	// is the current one.
	if got := nowPlayingID(ps); got != "t1" {
		t.Errorf("nowPlayingID(source playing) = %q, want t1", got)
	}

	// Run armed with nothing loaded: nothing is current.
	idle := ps
	idle.Playing = false
	if got := nowPlayingID(idle); got != "" {
		t.Errorf("nowPlayingID(armed, idle) = %q, want empty", got)
	}

	// Temp track current: its ID wins over Queue[Index].
	ps.PlayNextActive = true
	if got := nowPlayingID(ps); got != "x1" {
		t.Errorf("nowPlayingID(temp current) = %q, want x1", got)
	}
	tr := nowPlayingTrack(ps)
	if tr == nil || tr.ID != "x1" {
		t.Errorf("nowPlayingTrack(temp current) = %v, want the temp track", tr)
	}

	// Stopped mid-run: the strict gate clears, the parked temp track stays.
	stopped := ps
	stopped.Playing = false
	if got := nowPlayingID(stopped); got != "" {
		t.Errorf("nowPlayingID(stopped mid-run) = %q, want empty", got)
	}
	tr = nowPlayingTrack(stopped)
	if tr == nil || tr.ID != "x1" {
		t.Errorf("nowPlayingTrack(stopped mid-run) = %v, want the interrupted temp track", tr)
	}

	// Stopped on the source: the parked source entry stays visible.
	drained := ps
	drained.PlayNextActive = false
	tr = nowPlayingTrack(drained)
	if tr == nil || tr.ID != "t1" {
		t.Errorf("nowPlayingTrack(stopped, no run) = %v, want the parked source entry", tr)
	}
}

func TestTrackLine(t *testing.T) {
	if got := trackLine("Song", "Duo"); got != "Song — Duo" {
		t.Errorf("trackLine = %q, want %q", got, "Song — Duo")
	}
	if got := trackLine("Song", ""); got != "Song" {
		t.Errorf("trackLine(no artist) = %q, want %q", got, "Song")
	}
}

func TestHasProgramme(t *testing.T) {
	if hasProgramme(player.State{}) {
		t.Error("empty state has no programme")
	}
	if !hasProgramme(player.State{Queue: []player.Track{{}}}) {
		t.Error("queue is a programme")
	}
	if !hasProgramme(player.State{PlayNext: []player.Track{{}}}) {
		t.Error("an armed play-next run is a programme")
	}
}
