package player

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetPausedPausesIdempotentlyAndResumes(t *testing.T) {
	// Media keys must be idempotent, unlike the transport's toggle.
	env := newTestPlayer(t, nil)
	require.NoError(t, env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0), "Play")
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })

	// Play's own un-pause is the one set so far.
	require.Equal(t, 1, env.mpv.PauseSets(), "pause sets after Play")
	require.NoError(t, env.p.SetPaused(context.Background(), true), "SetPaused(true)")
	waitFor(t, env.p, "paused", func(s State) bool { return s.Paused && s.Playing })
	st := env.p.Snapshot()
	assert.True(t, st.Playing, "state after pause must be playing")
	assert.True(t, st.Paused, "state after pause must be paused")

	// The idempotence contract: a second Pause key press must not resume.
	require.NoError(t, env.p.SetPaused(context.Background(), true), "second SetPaused(true)")
	assert.Equal(
		t,
		2,
		env.mpv.PauseSets(),
		"pause sets after repeated SetPaused(true) (already in the requested state)",
	)
	waitFor(t, env.p, "still paused", func(s State) bool { return s.Paused })
	assert.True(t, env.mpv.Paused(), "fake mpv pause property")

	require.NoError(t, env.p.SetPaused(context.Background(), false), "SetPaused(false)")
	waitFor(t, env.p, "resumed", func(s State) bool { return s.Playing && !s.Paused })
	assert.False(t, env.mpv.Paused(), "fake mpv pause property after resume")
}

func TestSetPausedIdleIsNoop(t *testing.T) {
	// It must not conjure playback from a retained queue.
	env := newTestPlayer(t, nil)
	require.NoError(t, env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0), "Play")
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, env.p.Stop(context.Background()), "Stop")
	waitFor(t, env.p, "stopped", func(s State) bool { return !s.Playing && !s.Loading })
	sets := env.mpv.PauseSets() // Play's un-pause + Stop's un-pause

	for _, paused := range []bool{true, false} {
		require.NoError(t, env.p.SetPaused(context.Background(), paused), "SetPaused(%v) while idle", paused)
	}
	st := env.p.Snapshot()
	assert.False(t, st.Playing, "idle state after SetPaused must stay stopped")
	assert.False(t, st.Paused, "idle state after SetPaused must stay stopped")
	assert.False(t, st.Loading, "idle state after SetPaused must stay stopped")
	assert.Equal(t, sets, env.mpv.PauseSets(), "pause sets (idle SetPaused must not reach mpv)")
}
