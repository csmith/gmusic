package ui

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/media"
	"chameth.com/gmusic/internal/navidrome"
	"chameth.com/gmusic/internal/player"
)

// setPS replaces the player snapshot under the app lock (the state
// watchPlayer would have written).
func setPS(a *App, ready bool, ps player.State) {
	a.mu.Lock()
	a.st.playerReady = ready
	a.st.ps = ps
	a.mu.Unlock()
}

func queue() []player.Track {
	return []player.Track{
		{ID: "tr-0", Title: "Zero", URL: "https://srv/rest/stream?t=a&s=b"},
		{ID: "tr-1", Title: "One", Artist: "Artist", Album: "Album", Duration: 180, URL: "https://srv/rest/stream?t=a&s=b"},
		{ID: "tr-2", Title: "Two", URL: "https://srv/rest/stream?t=a&s=b"},
	}
}

func TestMediaStatusMapsIdleApp(t *testing.T) {
	a := newTestApp(t, config.Config{})
	if a.media.Active() {
		t.Fatal("media server must stay inert unless Run started it")
	}

	// No player at all: nothing is playable and there is no state.
	setPS(a, false, player.State{})
	st := (&mediaAdapter{app: a}).Status()
	if st.State != media.Stopped || st.CanPlay || st.CanPause || st.CanNext || st.CanPrevious {
		t.Errorf("status without player = %+v, want stopped with no capabilities", st)
	}
	if st.Track.ID != "" {
		t.Errorf("status without player published track %q", st.Track.ID)
	}

	// Player ready but idle.
	setPS(a, true, player.State{})
	st = (&mediaAdapter{app: a}).Status()
	if st.State != media.Stopped {
		t.Errorf("idle state = %v, want Stopped", st.State)
	}
	if !st.CanPlay || !st.CanPause {
		t.Error("idle player must still offer play/pause (they no-op)")
	}
	if st.CanNext || st.CanPrevious {
		t.Error("idle player must not offer next/previous")
	}
}

func TestMediaStatusMapsPlaybackStates(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}

	setPS(a, true, player.State{
		Queue: queue(), Index: 1,
		Playing: true, Paused: true,
		Position: 12.5, Duration: 180.25, Volume: 40,
	})
	st := adapt.Status()
	if st.State != media.Paused {
		t.Errorf("paused map = %v, want Paused", st.State)
	}

	// Loading without playing is buffering: reported as playing, since a
	// track is on its way out.
	setPS(a, true, player.State{Queue: queue(), Index: 1, Loading: true})
	if st := adapt.Status(); st.State != media.Playing {
		t.Errorf("buffering map = %v, want Playing", st.State)
	}

	setPS(a, true, player.State{
		Queue: queue(), Index: 1,
		Playing:  true,
		Position: 12.5, Duration: 180.25, Volume: 40,
	})
	st = adapt.Status()
	if st.State != media.Playing {
		t.Errorf("playing map = %v, want Playing", st.State)
	}
	if !st.CanNext || !st.CanPrevious {
		t.Error("middle of the queue must allow both skips")
	}

	// End of the queue: no next, still previous.
	setPS(a, true, player.State{Queue: queue(), Index: 2, Playing: true})
	if st := adapt.Status(); st.CanNext || !st.CanPrevious {
		t.Errorf("end-of-queue caps = next:%v prev:%v, want false/true", st.CanNext, st.CanPrevious)
	}

	// Track metadata comes from the queue entry the player sits on, with
	// mpv's real duration preferred over the table metadata — and never
	// any stream URL.
	setPS(a, true, player.State{
		Queue: queue(), Index: 1, Playing: true,
		Position: 5, Duration: 200.75, Volume: 40,
	})
	st = adapt.Status()
	if st.Track.ID != "tr-1" || st.Track.Title != "One" || st.Track.Artist != "Artist" || st.Track.Album != "Album" {
		t.Errorf("track = %+v, want the queue entry at index 1", st.Track)
	}
	if st.Track.Duration.Seconds() != 200.75 {
		t.Errorf("duration = %v, want mpv's 200.75s", st.Track.Duration)
	}
	if st.Position.Seconds() != 5 {
		t.Errorf("position = %v, want 5s", st.Position)
	}
	if st.Volume != 40 {
		t.Errorf("volume = %v, want 40", st.Volume)
	}
}

func TestMediaPlayWithoutPlayerSurfacesError(t *testing.T) {
	a := newTestApp(t, config.Config{})
	setPS(a, false, player.State{})

	// Media keys must not panic or hang without a player; the reason shows
	// in the transport bar like a failed button press would.
	if err := (&mediaAdapter{app: a}).Play(t.Context()); err != nil {
		t.Fatalf("Play without player = %v, want nil (error surfaces in UI)", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !strings.Contains(a.st.opErr, "player is not available") {
		t.Errorf("opErr = %q, want the unavailable-player message", a.st.opErr)
	}
}

func TestMediaStopWhenIdleIsNoOp(t *testing.T) {
	a := newTestApp(t, config.Config{})
	setPS(a, true, player.State{})
	if err := (&mediaAdapter{app: a}).Stop(t.Context()); err != nil {
		t.Fatalf("Stop while stopped = %v, want nil", err)
	}
	if stateOf(a, func(s *state) bool { return s.opErr != "" }) {
		t.Error("stop while idle must not surface an error")
	}
}

func TestMediaPlayKeysDoNotRestartTheQueue(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	a.mu.Lock()
	a.st.tracks = []navidrome.Track{{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}}
	before := a.playSeq
	a.mu.Unlock()

	// Playing: the play key must be a no-op, never a restart from the top.
	setPS(a, true, player.State{Queue: queue(), Index: 0, Playing: true})
	if err := adapt.Play(t.Context()); err != nil {
		t.Fatalf("Play while playing = %v, want nil", err)
	}
	if stateOf(a, func(s *state) bool { return s.resolving }) {
		t.Error("play key while playing restarted the queue")
	}

	// Stopped without any player queue (nothing ever played): the play key
	// behaves like the transport Play button, which bumps the play
	// sequence synchronously in playFrom.
	setPS(a, true, player.State{})
	if err := adapt.Play(t.Context()); err != nil {
		t.Fatalf("Play while stopped = %v, want nil", err)
	}
	a.mu.Lock()
	started := a.playSeq != before
	a.mu.Unlock()
	if !started {
		t.Error("play key while stopped did not start playback like the play button")
	}
}

// After Stop the queue is retained: the play key must restart the player
// queue at the stopped track instead of replaying the selected playlist.
// The decision matrix is pure (no player invocation — the ui test double is
// never meant to have its methods called); the execution path re-reads the
// state under the lock and hands the snapshot back to player.Play.
func TestMediaPlayActionMatrix(t *testing.T) {
	queue := player.State{Queue: queue(), Index: 1}
	cases := []struct {
		name string
		ps   player.State
		want mediaPlayAction
	}{
		{"idle without queue", player.State{}, mediaPlaySelected},
		{"paused mid-queue", dup(queue, func(s *player.State) { s.Playing, s.Paused = true, true }), mediaPlayResume},
		{"playing", dup(queue, func(s *player.State) { s.Playing = true }), mediaPlayNoop},
		{"buffering", dup(queue, func(s *player.State) { s.Loading = true }), mediaPlayNoop},
		{"stopped with retained queue", queue, mediaPlayRestart},
		// Unreachable in practice (Paused implies a loaded track), but the
		// safe answer is a no-op, never a replay.
		{"paused without queue", player.State{Playing: true, Paused: true}, mediaPlayNoop},
	}
	for _, tc := range cases {
		if got := mediaPlayActionFor(tc.ps); got != tc.want {
			t.Errorf("%s: action = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func dup(ps player.State, f func(*player.State)) player.State {
	f(&ps)
	return ps
}

// ---- media-key execution paths ----

// handover is what a recorded playQueue call received.
type handover struct {
	queue []player.Track
	index int
}

// recordHandovers replaces a.playQueue with a stub reporting every queue
// handed to the player. (ui tests never spawn mpv, so the real player.Play
// must never be reached.)
func recordHandovers(a *App) <-chan handover {
	handed := make(chan handover, 1)
	a.playQueue = func(p *player.Player, queue []player.Track, index int) error {
		handed <- handover{queue: queue, index: index}
		return nil
	}
	return handed
}

// sinkCommands installs the transport command sink, recording each command
// name and op for later inspection.
type recordedCmd struct {
	name string
	op   func(*player.Player, context.Context) error
}

func sinkCommands(a *App, m *mediaAdapter) func() []recordedCmd {
	var cmds []recordedCmd
	m.transport = func(name string, op func(*player.Player, context.Context) error) {
		cmds = append(cmds, recordedCmd{name: name, op: op})
	}
	return func() []recordedCmd { return cmds }
}

// playSeqOf reads the play sequence counter under the lock.
func playSeqOf(a *App) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.playSeq
}

// TestMediaPauseAndResumeUseSetPaused pins the review contract: media keys
// must be idempotent, so Pause and the resume side of Play/PlayPause map onto
// the engine's definite SetPaused — never the transport's Pause toggle, which
// a stale-snapshot double press would invert.
func TestMediaPauseAndResumeUseSetPaused(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	commands := sinkCommands(a, adapt)
	setPS(a, true, player.State{Queue: queue(), Index: 0, Playing: true, Paused: true})

	if err := adapt.Pause(t.Context()); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if err := adapt.Play(t.Context()); err != nil {
		t.Fatalf("Play while paused: %v", err)
	}
	if err := adapt.PlayPause(t.Context()); err != nil {
		t.Fatalf("PlayPause while paused: %v", err)
	}

	// While paused, PlayPause resumes — it delegates to Play, so the pause
	// side of the key must never reach an already-paused player either.
	want := []struct {
		name string
		op   func(*player.Player, context.Context) error
	}{
		{"pause", mediaPauseOp},
		{"play", mediaResumeOp},
		{"play", mediaResumeOp},
	}
	cmds := commands()
	if len(cmds) != len(want) {
		t.Fatalf("commands = %v, want %v", cmdNames(cmds), cmdNames2(want))
	}
	for i := range want {
		if cmds[i].name != want[i].name {
			t.Errorf("command #%d = %q, want %q", i, cmds[i].name, want[i].name)
		}
		if reflect.ValueOf(cmds[i].op).Pointer() != reflect.ValueOf(want[i].op).Pointer() {
			t.Errorf("command #%d (%s) did not use the definite SetPaused op", i, cmds[i].name)
		}
	}

	// While audible, PlayPause pauses through the same definite op.
	setPS(a, true, player.State{Queue: queue(), Index: 0, Playing: true})
	if err := adapt.PlayPause(t.Context()); err != nil {
		t.Fatalf("PlayPause while playing: %v", err)
	}
	cmds = commands()
	last := cmds[len(cmds)-1]
	if last.name != "playpause" {
		t.Errorf("PlayPause while playing issued %q, want \"playpause\"", last.name)
	}
	if reflect.ValueOf(last.op).Pointer() != reflect.ValueOf(mediaPauseOp).Pointer() {
		t.Error("playpause while playing did not use the definite SetPaused(true) op")
	}
}

func cmdNames(cmds []recordedCmd) []string {
	names := make([]string, len(cmds))
	for i, c := range cmds {
		names[i] = c.name
	}
	return names
}

func cmdNames2(want []struct {
	name string
	op   func(*player.Player, context.Context) error
}) []string {
	names := make([]string, len(want))
	for i, w := range want {
		names[i] = w.name
	}
	return names
}

// PlayPause on a stopped player with a retained queue must start playback
// again from the stopped track — not replay the selected playlist and not
// toggle into a resume of nothing.
func TestMediaPlayPauseStartsStoppedQueue(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	handed := recordHandovers(a)
	retained := queue()
	setPS(a, true, player.State{Queue: retained, Index: 1})

	if err := adapt.PlayPause(t.Context()); err != nil {
		t.Fatalf("PlayPause while stopped: %v", err)
	}
	select {
	case h := <-handed:
		if h.index != 1 || !equalQueues(h.queue, retained) {
			t.Errorf("handover = index %d queue %v, want the retained queue at index 1", h.index, h.queue)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PlayPause on a stopped queue never started playback")
	}
}

// Play on a stopped player with a retained queue (after Stop, or at the end
// of the queue) restarts the player's own queue at the current track, with
// the same sequencing as the transport's playFrom: playSeq advanced (making
// any still-in-flight resolution stale) and resolving cleared.
func TestMediaPlayRestartsRetainedQueueAtCurrentTrack(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	handed := recordHandovers(a)
	retained := queue()
	setPS(a, true, player.State{Queue: retained, Index: 2})
	a.mu.Lock()
	a.st.resolving = true // a transport play resolution is still in flight
	before := a.playSeq
	a.mu.Unlock()

	if err := adapt.Play(t.Context()); err != nil {
		t.Fatalf("Play while stopped: %v", err)
	}
	select {
	case h := <-handed:
		if h.index != 2 || !equalQueues(h.queue, retained) {
			t.Errorf("handover = index %d queue %v, want the retained queue at index 2", h.index, h.queue)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("restart never handed the retained queue to the player")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.playSeq != before+1 {
		t.Errorf("playSeq = %d, want %d (restart must be sequenced like playFrom)", a.playSeq, before+1)
	}
	if a.st.resolving {
		t.Error("restart left resolving set: the superseded resolution would still hand over")
	}
}

// A restart whose request has been superseded — a newer transport play
// (playSeq moved on) or a reconnect (gen moved on) — must not hand the
// retained queue over: the newer action owns the player.
func TestMediaRestartDropsSupersededHandover(t *testing.T) {
	a := newTestApp(t, config.Config{})
	handed := recordHandovers(a)
	q := queue()
	p := a.st.player // the test double; the stub never touches it

	// A newer transport play bumped playSeq past this restart's sequence.
	a.mu.Lock()
	supersededSeq, gen := a.playSeq+7, a.st.gen
	a.mu.Unlock()
	a.handQueueRestart(p, q, 1, supersededSeq, gen)

	// A reconnect bumped the generation past this restart's capture.
	a.mu.Lock()
	seq, oldGen := a.playSeq, a.st.gen+3
	a.mu.Unlock()
	a.handQueueRestart(p, q, 1, seq, oldGen)

	select {
	case h := <-handed:
		t.Fatalf("superseded restart handed over anyway: index %d", h.index)
	case <-time.After(150 * time.Millisecond):
	}
}

// Stop must invalidate a play resolution still in flight, even though the
// player snapshot still looks idle: otherwise the queue the resolver is
// about to hand over starts right after the user stopped.
func TestMediaStopInvalidatesInFlightPlay(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	commands := sinkCommands(a, adapt)
	setPS(a, true, player.State{}) // idle-looking: the resolution has not handed over
	a.mu.Lock()
	a.st.resolving = true
	before := a.playSeq
	a.mu.Unlock()

	if err := adapt.Stop(t.Context()); err != nil {
		t.Fatalf("Stop during resolution: %v", err)
	}
	cmds := commands()
	if len(cmds) != 1 || cmds[0].name != "stop" {
		t.Fatalf("commands = %v, want [stop]", cmdNames(cmds))
	}
	if reflect.ValueOf(cmds[0].op).Pointer() != reflect.ValueOf((*player.Player).Stop).Pointer() {
		t.Error("stop command did not use Player.Stop")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.playSeq != before+1 {
		t.Errorf("playSeq = %d, want %d (stop must invalidate the resolution)", a.playSeq, before+1)
	}
	if a.st.resolving {
		t.Error("stop left resolving set")
	}
}

// Stop while playing must be sequenced too: the playSeq bump drops any play
// resolution whose handover would otherwise resurrect the stopped playback.
func TestMediaStopWhilePlayingBumpsPlaySeq(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	commands := sinkCommands(a, adapt)
	setPS(a, true, player.State{Queue: queue(), Index: 0, Playing: true})
	before := playSeqOf(a)

	if err := adapt.Stop(t.Context()); err != nil {
		t.Fatalf("Stop while playing: %v", err)
	}
	if cmds := commands(); len(cmds) != 1 || cmds[0].name != "stop" {
		t.Fatalf("commands = %v, want [stop]", cmdNames(cmds))
	}
	if got := playSeqOf(a); got != before+1 {
		t.Errorf("playSeq = %d, want %d", got, before+1)
	}
}

// Stop on a genuinely idle player (nothing playing, nothing resolving) is a
// no-op: no command, no sequencing churn.
func TestMediaStopWhenIdleDoesNothing(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	commands := sinkCommands(a, adapt)
	setPS(a, true, player.State{Queue: queue(), Index: 0})
	before := playSeqOf(a)

	if err := adapt.Stop(t.Context()); err != nil {
		t.Fatalf("Stop while idle: %v", err)
	}
	if cmds := commands(); len(cmds) != 0 {
		t.Errorf("commands = %v, want none", cmdNames(cmds))
	}
	if got := playSeqOf(a); got != before {
		t.Errorf("playSeq = %d, want untouched %d", got, before)
	}
}

// equalQueues compares two queues by ID and URL, the fields that identify a
// handover (the retained queue is the player's own slice, shared 1:1).
func equalQueues(a, b []player.Track) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].URL != b[i].URL {
			return false
		}
	}
	return true
}

// MPRIS capabilities and metadata must follow the effective programme: a
// pending play-next run offers Next (HasNext) and Previous, a run current
// with source remaining still offers Next, and the published track is the
// temporary one while it plays.
func TestMediaStatusMapsPlayNextRun(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	run := []player.Track{
		{ID: "x1", Title: "Temp One", Artist: "Guest", Album: "Mix", Duration: 100},
		{ID: "x2", Title: "Temp Two", Duration: 100},
	}

	// Idle player, run armed: Next will start the run; nothing loaded yet,
	// so no metadata is published.
	setPS(a, true, player.State{PlayNext: run})
	st := adapt.Status()
	if !st.CanNext || !st.CanPrevious {
		t.Errorf("armed run caps = next:%v prev:%v, want true/true", st.CanNext, st.CanPrevious)
	}
	if st.Track.ID != "" {
		t.Errorf("armed run published track %q before anything loaded", st.Track.ID)
	}

	// Temp track current with source remaining behind the cursor: Next
	// moves within the run.
	setPS(a, true, player.State{
		Queue:          []player.Track{{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}},
		Index:          1,
		PlayNext:       run,
		PlayNextPos:    0,
		PlayNextActive: true,
		Playing:        true,
		Duration:       42,
		Position:       7,
	})
	st = adapt.Status()
	if !st.CanNext {
		t.Error("run current with pending temp track: CanNext = false")
	}
	if !st.CanPrevious {
		t.Error("run current: Previous must stay available")
	}
	if st.Track.ID != "x1" || st.Track.Title != "Temp One" || st.Track.Artist != "Guest" {
		t.Errorf("status track = %+v, want the current temporary track", st.Track)
	}

	// Last temp track current, source cursor past the end (run entered
	// from the last source track): nothing after the run.
	setPS(a, true, player.State{
		Queue:          []player.Track{{ID: "t1"}},
		Index:          1,
		PlayNext:       run,
		PlayNextPos:    1,
		PlayNextActive: true,
		Playing:        true,
	})
	if st := adapt.Status(); st.CanNext {
		t.Error("last temp track of an exhausted programme: CanNext = true")
	}
}

// Stopping mid-run keeps publishing the interrupted temporary track —
// PlayNextActive survives the stop even though the strict Current() gate
// no longer reports it — mirroring how native players keep showing the
// last track after Stop.
func TestMediaStatusStoppedMidRunKeepsTempTrack(t *testing.T) {
	a := newTestApp(t, config.Config{})
	run := []player.Track{{ID: "x1", Title: "Temp One", Duration: 100}}
	setPS(a, true, player.State{
		Queue:          []player.Track{{ID: "t1", Title: "One"}},
		Index:          0,
		PlayNext:       run,
		PlayNextPos:    0,
		PlayNextActive: true,
		// stopped
	})
	st := (&mediaAdapter{app: a}).Status()
	if st.Track.ID != "x1" {
		t.Errorf("stopped mid-run published track %q, want the interrupted temp track", st.Track.ID)
	}
}
