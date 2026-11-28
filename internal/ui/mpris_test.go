package ui

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
		{
			ID:    "tr-0",
			Title: "Zero",
			URL:   "https://srv/rest/stream?t=a&s=b",
		},
		{
			ID:       "tr-1",
			Title:    "One",
			Artist:   "Artist",
			Album:    "Album",
			Duration: 180,
			URL:      "https://srv/rest/stream?t=a&s=b",
		},
		{
			ID:    "tr-2",
			Title: "Two",
			URL:   "https://srv/rest/stream?t=a&s=b",
		},
	}
}

func TestMediaStatusMapsIdleApp(t *testing.T) {
	a := newTestApp(t, config.Config{})
	require.False(t, a.media.Active(), "media server must stay inert unless Run started it")

	// No player at all: nothing is playable and there is no state.
	setPS(a, false, player.State{})
	st := (&mediaAdapter{app: a}).Status()
	assert.Equal(t, media.Stopped, st.State, "status without player")
	assert.False(t, st.CanPlay, "status without player must offer no capabilities")
	assert.False(t, st.CanPause, "status without player must offer no capabilities")
	assert.False(t, st.CanNext, "status without player must offer no capabilities")
	assert.False(t, st.CanPrevious, "status without player must offer no capabilities")
	assert.Empty(t, st.Track.ID, "status without player published a track")

	// Player ready but idle.
	setPS(a, true, player.State{})
	st = (&mediaAdapter{app: a}).Status()
	assert.Equal(t, media.Stopped, st.State, "idle state")
	assert.True(t, st.CanPlay, "idle player must still offer play (it no-ops)")
	assert.True(t, st.CanPause, "idle player must still offer pause (it no-ops)")
	assert.False(t, st.CanNext, "idle player must not offer next")
	assert.False(t, st.CanPrevious, "idle player must not offer previous")
}

func TestMediaStatusMapsPlaybackStates(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}

	setPS(
		a,
		true,
		player.State{
			Queue: queue(), Index: 1,
			Playing: true, Paused: true,
			Position: 12.5, Duration: 180.25, Volume: 40,
		},
	)
	st := adapt.Status()
	assert.Equal(t, media.Paused, st.State, "paused map")

	// Loading without playing is buffering: reported as playing, since a
	// track is on its way out.
	setPS(a, true, player.State{Queue: queue(), Index: 1, Loading: true})
	assert.Equal(t, media.Playing, adapt.Status().State, "buffering map")
	setPS(a, true, player.State{Queue: queue(), Index: 1, Loading: true, Paused: true})
	assert.Equal(t, media.Paused, adapt.Status().State, "paused while buffering map")

	setPS(
		a,
		true,
		player.State{
			Queue: queue(), Index: 1,
			Playing:  true,
			Position: 12.5, Duration: 180.25, Volume: 40,
		},
	)
	st = adapt.Status()
	assert.Equal(t, media.Playing, st.State, "playing map")
	assert.True(t, st.CanNext, "middle of the queue must allow next")
	assert.True(t, st.CanPrevious, "middle of the queue must allow previous")

	// End of the queue: no next, still previous.
	setPS(a, true, player.State{Queue: queue(), Index: 2, Playing: true})
	st = adapt.Status()
	assert.False(t, st.CanNext, "end-of-queue next")
	assert.True(t, st.CanPrevious, "end-of-queue previous")

	// Track metadata comes from the queue entry the player sits on, with
	// mpv's real duration preferred over the table metadata — and never
	// any stream URL.
	setPS(
		a,
		true,
		player.State{
			Queue: queue(), Index: 1, Playing: true,
			Position: 5, Duration: 200.75, Volume: 40,
		},
	)
	st = adapt.Status()
	assert.Equal(t, "tr-1", st.Track.ID, "track must be the queue entry at index 1")
	assert.Equal(t, "One", st.Track.Title, "track must be the queue entry at index 1")
	assert.Equal(t, "Artist", st.Track.Artist, "track must be the queue entry at index 1")
	assert.Equal(t, "Album", st.Track.Album, "track must be the queue entry at index 1")
	assert.Equal(t, 200750*time.Millisecond, st.Track.Duration, "duration must be mpv's")
	assert.Equal(t, 5*time.Second, st.Position, "position")
	assert.InDelta(t, 40, st.Volume, 1e-9, "volume")
}

func TestMediaPlayWithoutPlayerSurfacesError(t *testing.T) {
	a := newTestApp(t, config.Config{})
	setPS(a, false, player.State{})

	// Media keys must not panic or hang without a player; the reason shows
	// in the transport bar like a failed button press would.
	require.NoError(t, (&mediaAdapter{app: a}).Play(t.Context()), "Play without player (error surfaces in UI)")
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.Contains(t, a.st.opErr, "player is not available", "opErr must carry the unavailable-player message")
}

func TestMediaStopWhenIdleIsNoOp(t *testing.T) {
	a := newTestApp(t, config.Config{})
	setPS(a, true, player.State{})
	require.NoError(t, (&mediaAdapter{app: a}).Stop(t.Context()), "Stop while stopped")
	assert.False(
		t,
		stateOf(a, func(s *state) bool { return s.opErr != "" }),
		"stop while idle must not surface an error",
	)
}

func TestMediaPlayKeysDoNotRestartTheQueue(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	a.mu.Lock()
	a.st.tracks = []navidrome.Track{
		{ID: "t1", Title: "One"},
		{ID: "t2", Title: "Two"},
	}
	before := a.playSeq
	a.mu.Unlock()

	// Playing: the play key must be a no-op, never a restart from the top.
	setPS(a, true, player.State{Queue: queue(), Index: 0, Playing: true})
	require.NoError(t, adapt.Play(t.Context()), "Play while playing")
	assert.False(
		t,
		stateOf(a, func(s *state) bool { return s.resolving }),
		"play key while playing restarted the queue",
	)

	// Stopped without any player queue (nothing ever played): the play key
	// behaves like the transport Play button, which bumps the play
	// sequence synchronously in playFrom.
	setPS(a, true, player.State{})
	require.NoError(t, adapt.Play(t.Context()), "Play while stopped")
	a.mu.Lock()
	started := a.playSeq != before
	a.mu.Unlock()
	assert.True(t, started, "play key while stopped did not start playback like the play button")
}

func TestMediaPlayActionMatrix(t *testing.T) {
	// After Stop the queue is retained, so Play restarts it at the stopped track
	// instead of replaying the selected playlist.
	queue := player.State{Queue: queue(), Index: 1}
	cases := []struct {
		name string
		ps   player.State
		want mediaPlayAction
	}{
		{
			"idle without queue",
			player.State{},
			mediaPlaySelected,
		},
		{
			"paused mid-queue",
			dup(queue, func(s *player.State) { s.Playing, s.Paused = true, true }),
			mediaPlayResume,
		},
		{
			"playing",
			dup(queue, func(s *player.State) { s.Playing = true }),
			mediaPlayNoop,
		},
		{
			"buffering",
			dup(queue, func(s *player.State) { s.Loading = true }),
			mediaPlayNoop,
		},
		{
			"stopped with retained queue",
			queue,
			mediaPlayRestart,
		},
		{
			"stopped mid queued-only run",
			player.State{
				PlayNext: []player.Track{
					{ID: "x"},
				},
				PlayNextActive: true,
			},
			mediaPlayRestart,
		},
		{
			"armed queued-only run",
			player.State{
				PlayNext: []player.Track{
					{ID: "x"},
				},
			},
			mediaPlayRestart,
		},
		{
			"drained queued-only run",
			player.State{
				PlayNextPos: -1,
				PlayNextPlayed: map[int][]player.Track{
					0: {
						{ID: "x"},
					},
				},
			},
			mediaPlaySelected,
		},
		{
			"paused queued-only run",
			player.State{
				PlayNext: []player.Track{
					{ID: "x"},
				},
				PlayNextActive: true,
				Playing:        true,
				Paused:         true,
			},
			mediaPlayResume,
		},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, mediaPlayActionFor(tc.ps), "%s: action", tc.name)
	}
}

func dup(ps player.State, f func(*player.State)) player.State {
	f(&ps)
	return ps
}

// recordRestarts replaces a.restartProgramme with a stub reporting each
// restart, and fails on a new programme: a restart must not replace the one
// the player holds. (ui tests never spawn mpv, so the real player must never
// be reached.)
func recordRestarts(t *testing.T, a *App) <-chan struct{} {
	t.Helper()
	restarted := make(chan struct{}, 1)
	a.restartProgramme = func(*player.Player) error {
		restarted <- struct{}{}
		return nil
	}
	a.playQueue = func(*player.Player, []player.Track, int) error {
		assert.Fail(t, "restart handed over a new programme")
		return nil
	}
	return restarted
}

// sinkCommands installs the transport command sink, recording each command
// name and op for later inspection.
type recordedCmd struct {
	name string
	op   func(*player.Player, context.Context) error
}

func sinkCommands(m *mediaAdapter) func() []recordedCmd {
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

func TestMediaPauseAndResumeUseSetPaused(t *testing.T) {
	// Media keys must be idempotent. A pause toggle would invert on
	// a stale-snapshot double press.
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	commands := sinkCommands(adapt)
	setPS(a, true, player.State{Queue: queue(), Index: 0, Playing: true, Paused: true})

	require.NoError(t, adapt.Pause(t.Context()), "Pause")
	require.NoError(t, adapt.Play(t.Context()), "Play while paused")
	require.NoError(t, adapt.PlayPause(t.Context()), "PlayPause while paused")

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
	require.Len(t, cmds, len(want), "commands = %v, want %v", cmdNames(cmds), cmdNames2(want))
	for i := range want {
		assert.Equal(t, want[i].name, cmds[i].name, "command #%d", i)
		assert.Equal(
			t,
			reflect.ValueOf(want[i].op).Pointer(),
			reflect.ValueOf(cmds[i].op).Pointer(),
			"command #%d (%s) did not use the definite SetPaused op",
			i,
			cmds[i].name,
		)
	}

	// While audible, PlayPause pauses through the same definite op.
	setPS(a, true, player.State{Queue: queue(), Index: 0, Playing: true})
	require.NoError(t, adapt.PlayPause(t.Context()), "PlayPause while playing")
	cmds = commands()
	last := cmds[len(cmds)-1]
	assert.Equal(t, "pause", last.name, "PlayPause while playing")
	assert.Equal(
		t,
		reflect.ValueOf(mediaPauseOp).Pointer(),
		reflect.ValueOf(last.op).Pointer(),
		"playpause while playing did not use the definite SetPaused(true) op",
	)
}

func TestMediaPlayPauseResumesPausedQueuedOnlyRun(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	commands := sinkCommands(adapt)
	setPS(a, true, player.State{
		PlayNext: []player.Track{
			{ID: "x"},
		},
		PlayNextActive: true,
		Playing:        true,
		Paused:         true,
	})

	require.NoError(t, adapt.PlayPause(t.Context()), "PlayPause on a paused queued-only run")
	cmds := commands()
	require.Len(t, cmds, 1, "commands = %v", cmdNames(cmds))
	assert.Equal(t, "play", cmds[0].name, "PlayPause on a paused queued-only run")
	assert.Equal(
		t,
		reflect.ValueOf(mediaResumeOp).Pointer(),
		reflect.ValueOf(cmds[0].op).Pointer(),
		"PlayPause on a paused queued-only run did not resume",
	)
}

func cmdNames(cmds []recordedCmd) []string {
	names := make([]string, len(cmds))
	for i, c := range cmds {
		names[i] = c.name
	}
	return names
}

func cmdNames2(
	want []struct {
		name string
		op   func(*player.Player, context.Context) error
	},
) []string {
	names := make([]string, len(want))
	for i, w := range want {
		names[i] = w.name
	}
	return names
}

func TestMediaPlayPauseStartsStoppedQueue(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	restarted := recordRestarts(t, a)
	setPS(a, true, player.State{Queue: queue(), Index: 1})

	require.NoError(t, adapt.PlayPause(t.Context()), "PlayPause while stopped")
	select {
	case <-restarted:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "PlayPause on a stopped queue never started playback")
	}
}

func TestMediaPlayRestartsRetainedQueueAtCurrentTrack(t *testing.T) {
	// The restart is sequenced like playFrom: playSeq advances, making in-flight
	// resolutions stale, and resolving clears.
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	restarted := recordRestarts(t, a)
	setPS(a, true, player.State{Queue: queue(), Index: 2})
	a.mu.Lock()
	a.st.resolving = true // a transport play resolution is still in flight
	before := a.playSeq
	a.mu.Unlock()

	require.NoError(t, adapt.Play(t.Context()), "Play while stopped")
	select {
	case <-restarted:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "restart never reached the player")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.Equal(t, before+1, a.playSeq, "restart must be sequenced like playFrom")
	assert.False(t, a.st.resolving, "restart left resolving set: the superseded resolution would still hand over")
}

func TestMediaRestartDropsSupersededHandover(t *testing.T) {
	// A newer transport play (playSeq) or a reconnect (gen) owns the player.
	a := newTestApp(t, config.Config{})
	restarted := recordRestarts(t, a)
	p := a.st.player // the test double; the stub never touches it

	// A newer transport play bumped playSeq past this restart's sequence.
	a.mu.Lock()
	supersededSeq, gen := a.playSeq+7, a.st.gen
	a.mu.Unlock()
	a.handQueueRestart(p, supersededSeq, gen)

	// A reconnect bumped the generation past this restart's capture.
	a.mu.Lock()
	seq, oldGen := a.playSeq, a.st.gen+3
	a.mu.Unlock()
	a.handQueueRestart(p, seq, oldGen)

	select {
	case <-restarted:
		require.FailNow(t, "superseded restart reached the player anyway")
	case <-time.After(150 * time.Millisecond):
	}
}

func TestMediaPlayRestartsStoppedQueuedOnlyRun(t *testing.T) {
	a := newTestApp(t, config.Config{})
	restarted := recordRestarts(t, a)
	setPS(a, true, player.State{
		PlayNext: []player.Track{
			{ID: "x"},
		},
		PlayNextActive: true,
	})

	require.NoError(t, (&mediaAdapter{app: a}).Play(t.Context()), "Play while stopped")
	select {
	case <-restarted:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "restart never reached the player")
	}
}

func TestMediaStopInvalidatesInFlightPlay(t *testing.T) {
	// The player snapshot still looks idle, but the resolver's queue would
	// otherwise start right after the stop.
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	commands := sinkCommands(adapt)
	setPS(a, true, player.State{}) // idle-looking: the resolution has not handed over
	a.mu.Lock()
	a.st.resolving = true
	before := a.playSeq
	a.mu.Unlock()

	require.NoError(t, adapt.Stop(t.Context()), "Stop during resolution")
	cmds := commands()
	require.Equal(t, []string{"stop"}, cmdNames(cmds), "commands")
	assert.Equal(
		t,
		reflect.ValueOf((*player.Player).Stop).Pointer(),
		reflect.ValueOf(cmds[0].op).Pointer(),
		"stop command did not use Player.Stop",
	)
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.Equal(t, before+1, a.playSeq, "stop must invalidate the resolution")
	assert.False(t, a.st.resolving, "stop left resolving set")
}

func TestMediaStopWhilePlayingBumpsPlaySeq(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	commands := sinkCommands(adapt)
	setPS(a, true, player.State{Queue: queue(), Index: 0, Playing: true})
	before := playSeqOf(a)

	require.NoError(t, adapt.Stop(t.Context()), "Stop while playing")
	require.Equal(t, []string{"stop"}, cmdNames(commands()), "commands")
	assert.Equal(t, before+1, playSeqOf(a), "playSeq")
}

func TestMediaStopWhenIdleDoesNothing(t *testing.T) {
	a := newTestApp(t, config.Config{})
	adapt := &mediaAdapter{app: a}
	commands := sinkCommands(adapt)
	setPS(a, true, player.State{Queue: queue(), Index: 0})
	before := playSeqOf(a)

	require.NoError(t, adapt.Stop(t.Context()), "Stop while idle")
	assert.Empty(t, cmdNames(commands()), "commands")
	assert.Equal(t, before, playSeqOf(a), "playSeq must stay untouched")
}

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
	assert.True(t, st.CanNext, "armed run next")
	assert.False(t, st.CanPrevious, "armed run has nothing to go back to")
	assert.Empty(t, st.Track.ID, "armed run published a track before anything loaded")

	// Temp track current with source remaining behind the cursor: Next
	// moves within the run.
	setPS(
		a,
		true,
		player.State{
			Queue: []player.Track{
				{ID: "t1", Title: "One"},
				{ID: "t2", Title: "Two"},
			},
			Index:          1,
			PlayNext:       run,
			PlayNextPos:    0,
			PlayNextActive: true,
			Playing:        true,
			Duration:       42,
			Position:       7,
		},
	)
	st = adapt.Status()
	assert.True(t, st.CanNext, "run current with pending temp track: CanNext = false")
	assert.True(t, st.CanPrevious, "run current: Previous must stay available")
	assert.Equal(t, "x1", st.Track.ID, "status track must be the current temporary track")
	assert.Equal(t, "Temp One", st.Track.Title, "status track must be the current temporary track")
	assert.Equal(t, "Guest", st.Track.Artist, "status track must be the current temporary track")

	// Last temp track current, source cursor past the end (run entered
	// from the last source track): nothing after the run.
	setPS(
		a,
		true,
		player.State{
			Queue: []player.Track{
				{ID: "t1"},
			},
			Index:          1,
			PlayNext:       run,
			PlayNextPos:    1,
			PlayNextActive: true,
			Playing:        true,
		},
	)
	assert.False(t, adapt.Status().CanNext, "last temp track of an exhausted programme: CanNext = true")
}

func TestMediaStatusStoppedMidRunKeepsTempTrack(t *testing.T) {
	// PlayNextActive survives the stop even though Current() no longer reports
	// the temporary track.
	a := newTestApp(t, config.Config{})
	setPS(
		a,
		true,
		player.State{
			Queue: []player.Track{
				{ID: "t1", Title: "One"},
			},
			Index: 0,
			PlayNext: []player.Track{
				{ID: "x1", Title: "Temp One", Duration: 100},
			},
			PlayNextPos:    0,
			PlayNextActive: true,
			// stopped
		},
	)
	st := (&mediaAdapter{app: a}).Status()
	assert.Equal(t, "x1", st.Track.ID, "stopped mid-run must publish the interrupted temp track")
}

func TestMediaSetRatingEditsAnyKnownTrack(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	playQueue(a, 1) // t2 plays; t1 is rated anyway
	adapt := &mediaAdapter{app: a}

	require.NoError(t, adapt.SetRating(t.Context(), "t1", 4))
	assert.Equal(
		t,
		[]editRec{
			{kind: "rating", id: "t1", rating: 4},
		},
		s.editLogCopy(),
		"sent before returning",
	)
	meta, row := editRatingOf(a)
	assert.Equal(t, 4, meta, "metadata rating")
	assert.Equal(t, 4, row, "row rating")

	require.NoError(t, adapt.SetRating(t.Context(), "t1", 4), "an unchanged rating succeeds")
	assert.Len(t, s.editLogCopy(), 1, "an unchanged rating is not sent")
}

func TestMediaSetRatingPublishesPlayingTrack(t *testing.T) {
	a, _, _ := newScrobbleApp(t)
	playQueue(a, 0)
	adapt := &mediaAdapter{app: a}

	require.NoError(t, adapt.SetRating(t.Context(), "t1", 3))
	assert.Equal(t, 3, adapt.Status().Track.Rating)
}

func TestMediaSetRatingErrors(t *testing.T) {
	a, s, _ := newScrobbleApp(t)
	adapt := &mediaAdapter{app: a}

	require.ErrorIs(t, adapt.SetRating(t.Context(), "nope", 3), media.ErrUnknownTrack)

	s.setFailRating(true)
	err := adapt.SetRating(t.Context(), "t1", 3)
	require.Error(t, err)
	require.NotErrorIs(t, err, media.ErrUnknownTrack)
	meta, row := editRatingOf(a)
	assert.Equal(t, 0, meta, "reverted metadata rating")
	assert.Equal(t, 0, row, "reverted row rating")
}
