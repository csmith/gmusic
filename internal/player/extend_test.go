package player

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtendAppendsWithoutDisturbingPlayback(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, extra := playNextQueue("http://media.invalid", 2, 2)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })
	seq := env.p.Snapshot().PlaySeq

	require.NoError(t, env.p.Extend(ctx, 2, extra))
	st := env.p.Snapshot()
	assert.Equal(t, []string{"t0", "t1", "x0", "x1"}, trackIDs(st.Queue))
	assert.Equal(t, 0, st.Index)
	assert.Equal(t, seq, st.PlaySeq, "no new load")
}

func TestExtendReplacesUpcomingTail(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, extra := playNextQueue("http://media.invalid", 4, 1)

	require.NoError(t, env.p.Play(ctx, source, 1))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })

	require.NoError(t, env.p.Extend(ctx, 2, extra))
	assert.Equal(t, []string{"t0", "t1", "x0"}, trackIDs(env.p.Snapshot().Queue))
}

func TestExtendRejectsPositionsThatAreNotUpcoming(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, extra := playNextQueue("http://media.invalid", 3, 1)

	require.NoError(t, env.p.Play(ctx, source, 1))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })

	require.ErrorIs(t, env.p.Extend(ctx, 1, extra), ErrQueueMoved, "the loaded track")
	require.ErrorIs(t, env.p.Extend(ctx, 4, extra), ErrQueueMoved, "past the end")
	assert.Equal(t, []string{"t0", "t1", "t2"}, trackIDs(env.p.Snapshot().Queue))
}

func TestExtendDuringRunMayReplaceResumeCursor(t *testing.T) {
	// While a play-next track is loaded, Queue[Index] has not played yet, so
	// it is replaceable.
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 1)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })
	require.NoError(t, env.p.PlayNext(ctx, temp))
	require.NoError(t, env.p.Next(ctx))
	waitFor(t, env.p, "temp playing", func(s State) bool { return s.PlayNextActive && s.Playing && !s.Loading })

	replacement := []Track{
		{ID: "r0", URL: "http://media.invalid/r0.mp3"},
	}
	require.NoError(t, env.p.Extend(ctx, 1, replacement))
	st := env.p.Snapshot()
	assert.Equal(t, []string{"t0", "r0"}, trackIDs(st.Queue))
	assertCurrent(t, st, "x0", true)
}

func TestExtendRestartsPlayerThatRanOut(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, extra := playNextQueue("http://media.invalid", 1, 1)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "ran out", func(s State) bool { return !s.Playing && !s.Loading })

	require.NoError(t, env.p.Extend(ctx, 1, extra))
	waitFor(t, env.p, "playing again", func(s State) bool { return s.Playing && !s.Loading })
	st := env.p.Snapshot()
	assert.Equal(t, 1, st.Index)
	assertCurrent(t, st, "x0", false)
}

func TestExtendRestartsPlayerAfterRunDrainedQueue(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 1, 1)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })
	require.NoError(t, env.p.PlayNext(ctx, temp))
	require.NoError(t, env.p.Next(ctx))
	waitFor(t, env.p, "temp playing", func(s State) bool { return s.PlayNextActive && s.Playing && !s.Loading })
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "ran out", func(s State) bool { return !s.PlayNextActive && !s.Playing && !s.Loading })

	require.NoError(t, env.p.Extend(ctx, 1, []Track{
		{ID: "r0", URL: "http://media.invalid/r0.mp3"},
	}))
	waitFor(t, env.p, "playing again", func(s State) bool { return s.Playing && !s.Loading })
	assertCurrent(t, env.p.Snapshot(), "r0", false)
}

func TestExtendLeavesUserStopStopped(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, extra := playNextQueue("http://media.invalid", 1, 1)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })
	require.NoError(t, env.p.Stop(ctx))

	require.NoError(t, env.p.Extend(ctx, 1, extra))
	st := env.p.Snapshot()
	assert.False(t, st.Playing || st.Loading, "stays stopped")
	assert.Equal(t, 0, st.Index)
	assert.Len(t, st.Queue, 2)
}
