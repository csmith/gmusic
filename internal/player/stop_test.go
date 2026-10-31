package player

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStopHaltsPlaybackAndKeepsQueue(t *testing.T) {
	env := newTestPlayer(t, nil)
	tracks := sampleQueue("http://media.invalid", 3)
	require.NoError(t, env.p.Play(context.Background(), tracks, 1), "Play")
	waitFor(
		t,
		env.p,
		"playing track 1",
		func(s State) bool {
			return s.Playing && !s.Loading && s.Index == 1
		},
	)

	require.NoError(t, env.p.Stop(context.Background()), "Stop")
	st := waitFor(
		t,
		env.p,
		"stopped",
		func(s State) bool {
			return !s.Playing && !s.Paused && !s.Loading && s.Position == 0 && s.Duration == 0
		},
	)
	assert.Equal(t, 1, st.Index, "after stop: queue must be retained at index 1")
	assert.Len(t, st.Queue, 3, "after stop: queue must be retained")

	// Pause after stop must be a no-op, not resurrect the track.
	require.NoError(t, env.p.Pause(context.Background()), "Pause after stop")

	// Playback resumes from the retained index: Next goes to track 2.
	require.NoError(t, env.p.Next(context.Background()), "Next after stop")
	waitFor(
		t,
		env.p,
		"playing track 2 after resume",
		func(s State) bool {
			return s.Playing && !s.Loading && s.Index == 2
		},
	)
}

func TestStopBeforePlaybackIsNoop(t *testing.T) {
	env := newTestPlayer(t, nil)
	require.NoError(t, env.p.Stop(context.Background()), "Stop with no queue")
	assert.Empty(t, env.mpv.LoadFiles(), "unexpected loadfile calls")
}

func TestRepeatedStopIsIdempotent(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	for i := 1; i <= 2; i++ {
		require.NoError(t, env.p.Stop(context.Background()), "Stop #%d", i)
	}
	st := waitFor(
		t,
		env.p,
		"stopped",
		func(s State) bool {
			return !s.Playing && !s.Paused && !s.Loading && s.Position == 0
		},
	)
	assert.Equal(t, 0, st.Index, "after repeated stops: index must be retained")
	assert.Len(t, st.Queue, 2, "after repeated stops: queue must be retained")
	assert.Empty(t, st.Error)
}

func TestDelayedEndFileEventsAfterStopAreInert(t *testing.T) {
	// Stop already consumed the track's EOF slot.
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 3), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && s.Index == 0 })

	require.NoError(t, env.p.Stop(context.Background()), "Stop")
	waitFor(t, env.p, "stopped", func(s State) bool { return !s.Playing })

	env.mpv.EndFile("eof") // late natural end from the stopped track
	env.mpv.EndFile("stop")
	env.mpv.EndFile("eof")
	time.Sleep(50 * time.Millisecond)

	st := env.p.Snapshot()
	assert.False(t, st.Playing, "state after delayed end-files must stay stopped")
	assert.False(t, st.Loading, "state after delayed end-files must stay stopped")
	assert.Equal(t, 0, st.Index, "state after delayed end-files must retain the index")
	assert.Len(t, st.Queue, 3, "state after delayed end-files must retain the queue")
	assert.Empty(t, st.Error, "stop/eof end-files must not mark an error")
}

func TestStopAfterPauseReportsStopped(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, env.p.Pause(context.Background()), "Pause")
	waitFor(t, env.p, "paused", func(s State) bool { return s.Paused })

	require.NoError(t, env.p.Stop(context.Background()), "Stop from paused")
	waitFor(
		t,
		env.p,
		"stopped from paused",
		func(s State) bool {
			return !s.Playing && !s.Paused && s.Position == 0
		},
	)
}

func TestStopDuringLoadingDoesNotStick(t *testing.T) {
	// The in-flight load marker must not survive: the next play loads, plays
	// and EOF-advances normally.
	env := newTestPlayer(t, nil)
	tracks := sampleQueue("http://media.invalid", 2)

	require.NoError(t, env.p.Play(context.Background(), tracks, 0), "Play")
	// Stop immediately — the load may still be in flight.
	require.NoError(t, env.p.Stop(context.Background()), "Stop")
	waitFor(t, env.p, "stopped", func(s State) bool { return !s.Playing && !s.Loading })

	require.NoError(t, env.p.Play(context.Background(), tracks, 0), "re-Play")
	waitFor(
		t,
		env.p,
		"playing again",
		func(s State) bool {
			return s.Playing && !s.Loading && s.Index == 0
		},
	)
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"natural EOF advanced after re-play",
		func(s State) bool {
			return s.Index == 1
		},
	)
}
