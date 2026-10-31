package player

import (
	"context"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitForStateOn polls a player-state condition and an extra condition
// (typically on the fake's command log) until both hold. The snapshot
// alone cannot distinguish these: Cue shows the saved position before the
// deferred seek has landed.
func waitForStateOn(t *testing.T, env *testEnv, desc string, st func(State) bool, extra func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if st(env.p.Snapshot()) && extra() {
			return
		}
		if time.Now().After(deadline) {
			require.FailNowf(
				t,
				"timed out waiting for %s; state=%+v seeks=%v",
				desc,
				env.p.Snapshot(),
				env.mpv.Seeks(),
			)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestCueLoadsPausedAndSeeksToSavedPosition(t *testing.T) {
	// The pause must be set before loadfile so the file never makes a sound.
	env := newTestPlayer(t, nil)
	q := sampleQueue("http://media.invalid", 3)
	require.NoError(t, env.p.Cue(context.Background(), q, 1, 30), "Cue")
	// waitForStateOn polls the player snapshot and fn (an extra condition,
	// e.g. on the fake's command log) together, for assertions whose truth
	// the snapshot alone cannot distinguish (Cue shows the saved position
	// before the deferred seek has landed).
	waitForStateOn(
		t,
		env,
		"cued seek applied",
		func(s State) bool {
			return s.Index == 1 && s.Playing && s.Paused && !s.Loading && s.Position == 30
		},
		func() bool { return slices.Equal(env.mpv.Seeks(), []float64{30}) },
	)
	st := env.p.Snapshot()
	assert.True(t, env.mpv.Paused(), "mpv pause property after Cue")
	assert.Equal(t, []string{q[1].URL}, env.mpv.LoadFiles(), "loadfile targets")
	assert.Equal(t, []float64{30}, env.mpv.Seeks())
	assert.InDelta(t, 30, st.Position, 0)
	assert.Equal(t, uint64(1), st.PlaySeq, "PlaySeq after cue (a play occurrence)")
}

func TestCueClampsSavedPositionToDuration(t *testing.T) {
	// Parked exactly at EOF, the next resume would advance the queue on its own.
	env := newTestPlayer(t, nil) // fake mpv reports 180s durations
	require.NoError(t, env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, 500), "Cue")
	waitFor(t, env.p, "clamped seek", func(s State) bool { return s.Position == 179 })
	assert.Equal(t, []float64{179}, env.mpv.Seeks())
}

func TestCueAtZeroPositionIssuesNoSeek(t *testing.T) {
	env := newTestPlayer(t, nil)
	require.NoError(t, env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, 0), "Cue")
	waitFor(
		t,
		env.p,
		"cued at start",
		func(s State) bool {
			return s.Playing && s.Paused && !s.Loading && s.Position == 0
		},
	)
	assert.Empty(t, env.mpv.Seeks())
}

func TestCueNegativePositionClampsToStart(t *testing.T) {
	env := newTestPlayer(t, nil)
	require.NoError(t, env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, -5), "Cue")
	waitFor(t, env.p, "cued at start", func(s State) bool { return s.Playing && s.Paused })
	assert.Empty(t, env.mpv.Seeks())
	assert.Zero(t, env.p.Snapshot().Position)
}

func TestPlayReplacesCueWithoutInheritingSeek(t *testing.T) {
	// The armed seek belongs to the cued load, never to the replacement file.
	env := newTestPlayer(t, nil)
	env.mpv.SetAutoLoad(false) // hold the cued load in the accepted state
	require.NoError(t, env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 3), 1, 30), "Cue")
	require.Empty(t, env.mpv.Seeks(), "seeks before file-loaded")

	// The user plays something else while the cued file never loaded.
	require.NoError(t, env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0), "Play")
	env.mpv.SetAutoLoad(true)
	env.mpv.LoadNow() // the replacement file loads
	waitFor(
		t,
		env.p,
		"replacement playing",
		func(s State) bool {
			return s.Playing && !s.Paused && s.Index == 0
		},
	)
	assert.Empty(t, env.mpv.Seeks(), "seeks (stale cued seek dropped)")
}

func TestCueReplacesPlayingQueuePaused(t *testing.T) {
	// mpv's pause property survives loadfile; Play works around it the other way.
	env := newTestPlayer(t, nil)
	require.NoError(t, env.p.Play(context.Background(), sampleQueue("http://media.invalid", 3), 0), "Play")
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })

	require.NoError(t, env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 3), 2, 10), "Cue")
	waitForStateOn(
		t,
		env,
		"replaced and cued paused",
		func(s State) bool {
			return s.Index == 2 && s.Playing && s.Paused && !s.Loading
		},
		func() bool { return slices.Equal(env.mpv.Seeks(), []float64{10}) },
	)
	st := env.p.Snapshot()
	assert.True(t, env.mpv.Paused(), "mpv pause property after Cue")
	assert.Equal(t, uint64(2), st.PlaySeq, "PlaySeq (one per accepted load)")
	assert.InDelta(t, 10, st.Position, 0)
}

func TestCueValidatesArguments(t *testing.T) {
	env := newTestPlayer(t, nil)
	require.Error(t, env.p.Cue(context.Background(), nil, 0, 0), "Cue with empty queue")
	require.Error(
		t,
		env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 2), 2, 0),
		"Cue with out-of-range index",
	)
}

func TestCueRefusesToLoadWhenPauseCannotBeSet(t *testing.T) {
	// A load on an unconfirmed pause could start playing on its own.
	env := newTestPlayer(t, nil)
	env.mpv.SetFailSetPause("error setting property")
	require.Error(
		t,
		env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 2), 1, 30),
		"Cue with rejected pause set",
	)
	assert.Empty(t, env.mpv.LoadFiles(), "loadfile targets (no load without a guaranteed pause)")
	assert.False(t, env.mpv.Paused(), "mpv pause property (rejection leaves it untouched)")
	st := env.p.Snapshot()
	assert.Empty(t, st.Queue, "state after failed Cue must stay idle: %+v", st)
	assert.False(t, st.Playing, "state after failed Cue must stay idle: %+v", st)
	assert.False(t, st.Paused, "state after failed Cue must stay idle: %+v", st)
	assert.False(t, st.Loading, "state after failed Cue must stay idle: %+v", st)
	assert.Zero(t, st.PlaySeq, "state after failed Cue must stay idle: %+v", st)

	// Once mpv cooperates again, the same Cue works and stays paused.
	env.mpv.SetFailSetPause("")
	q := sampleQueue("http://media.invalid", 2)
	require.NoError(t, env.p.Cue(context.Background(), q, 1, 30), "Cue after clearing the rejection")
	waitForStateOn(
		t,
		env,
		"retried cued seek applied",
		func(s State) bool {
			return s.Index == 1 && s.Playing && s.Paused && !s.Loading
		},
		func() bool { return slices.Equal(env.mpv.Seeks(), []float64{30}) },
	)
	assert.True(t, env.mpv.Paused(), "mpv pause property after retried Cue")
}

func TestCueSkipsSeekWhenDurationInvalid(t *testing.T) {
	// Without a valid duration a seek is unbounded and could land past the end.
	env := newTestPlayer(t, nil)
	env.mpv.SetDuration(0) // success reply with an invalid duration
	require.NoError(t, env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, 30), "Cue")
	waitFor(
		t,
		env.p,
		"cued at start with invalid duration",
		func(s State) bool {
			return s.Playing && s.Paused && !s.Loading && s.Position == 0
		},
	)
	assert.Empty(t, env.mpv.Seeks(), "seeks (duration unknown)")
	assert.Zero(t, env.p.Snapshot().Duration)
}

func TestCueSkipsSeekWhenDurationQueryFails(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.mpv.SetFailDuration(true)
	require.NoError(t, env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, 30), "Cue")
	waitFor(
		t,
		env.p,
		"cued at start with failed duration query",
		func(s State) bool {
			return s.Playing && s.Paused && !s.Loading && s.Position == 0
		},
	)
	assert.Empty(t, env.mpv.Seeks(), "seeks (duration unavailable)")
}

func TestCueNonFinitePositionCuesAtStart(t *testing.T) {
	// NaN slips past naive range checks; infinity would seek unbounded.
	for name, pos := range map[string]float64{"NaN": math.NaN(), "+Inf": math.Inf(1)} {
		t.Run(
			name,
			func(t *testing.T) {
				env := newTestPlayer(t, nil)
				require.NoError(t, env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, pos), "Cue")
				waitFor(
					t,
					env.p,
					"cued at start",
					func(s State) bool {
						return s.Playing && s.Paused && !s.Loading && s.Position == 0
					},
				)
				assert.Empty(t, env.mpv.Seeks())
				assert.Zero(t, env.p.Snapshot().Position)
			},
		)
	}
}
