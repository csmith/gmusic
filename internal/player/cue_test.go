package player

import (
	"context"
	"math"
	"slices"
	"testing"
	"time"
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
			t.Fatalf("timed out waiting for %s; state=%+v seeks=%v",
				desc, env.p.Snapshot(), env.mpv.Seeks())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// Cue is the startup restore: the queue comes up cued paused at the saved
// position, never auto-playing. The pause property must be set BEFORE the
// loadfile so the file cannot make a sound on the way in.
func TestCueLoadsPausedAndSeeksToSavedPosition(t *testing.T) {
	env := newTestPlayer(t, nil)
	q := sampleQueue("http://media.invalid", 3)
	if err := env.p.Cue(context.Background(), q, 1, 30); err != nil {
		t.Fatalf("Cue: %v", err)
	}
	// waitForStateOn polls the player snapshot and fn (an extra condition,
	// e.g. on the fake's command log) together, for assertions whose truth
	// the snapshot alone cannot distinguish (Cue shows the saved position
	// before the deferred seek has landed).
	waitForStateOn(t, env, "cued seek applied", func(s State) bool {
		return s.Index == 1 && s.Playing && s.Paused && !s.Loading && s.Position == 30
	}, func() bool { return slices.Equal(env.mpv.Seeks(), []float64{30}) })
	st := env.p.Snapshot()
	if !env.mpv.Paused() {
		t.Error("mpv pause property = false, want true after Cue")
	}
	if got := env.mpv.LoadFiles(); len(got) != 1 || got[0] != q[1].URL {
		t.Errorf("loadfile targets = %v, want [%s]", got, q[1].URL)
	}
	if got := env.mpv.Seeks(); !slices.Equal(got, []float64{30}) {
		t.Errorf("seeks = %v, want [30]", got)
	}
	if st.Position != 30 {
		t.Errorf("Position = %v, want 30", st.Position)
	}
	if st.PlaySeq != 1 {
		t.Errorf("PlaySeq after cue = %d, want 1 (a play occurrence)", st.PlaySeq)
	}
}

// A saved position at or past the track's end must clamp just inside the
// real duration: parked exactly at EOF, the next resume would instantly
// advance the queue with no user action — the opposite of cued-paused.
func TestCueClampsSavedPositionToDuration(t *testing.T) {
	env := newTestPlayer(t, nil) // fake mpv reports 180s durations
	if err := env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, 500); err != nil {
		t.Fatalf("Cue: %v", err)
	}
	waitFor(t, env.p, "clamped seek", func(s State) bool { return s.Position == 179 })
	if got := env.mpv.Seeks(); !slices.Equal(got, []float64{179}) {
		t.Errorf("seeks = %v, want [179]", got)
	}
}

// Position 0 needs no seek at all: the file already loads at its start.
func TestCueAtZeroPositionIssuesNoSeek(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, 0); err != nil {
		t.Fatalf("Cue: %v", err)
	}
	waitFor(t, env.p, "cued at start", func(s State) bool {
		return s.Playing && s.Paused && !s.Loading && s.Position == 0
	})
	if got := env.mpv.Seeks(); len(got) != 0 {
		t.Errorf("seeks = %v, want none", got)
	}
}

// A negative position is clamped to the start, not passed to mpv.
func TestCueNegativePositionClampsToStart(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, -5); err != nil {
		t.Fatalf("Cue: %v", err)
	}
	waitFor(t, env.p, "cued at start", func(s State) bool { return s.Playing && s.Paused })
	if got := env.mpv.Seeks(); len(got) != 0 {
		t.Errorf("seeks = %v, want none", got)
	}
	st := env.p.Snapshot()
	if st.Position != 0 {
		t.Errorf("Position = %v, want 0", st.Position)
	}
}

// A Play that replaces the cued queue before the file loads must drop the
// armed seek: it belongs to the cued load, never to the replacement file.
func TestPlayReplacesCueWithoutInheritingSeek(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.mpv.SetAutoLoad(false) // hold the cued load in the accepted state
	if err := env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 3), 1, 30); err != nil {
		t.Fatalf("Cue: %v", err)
	}
	if got := env.mpv.Seeks(); len(got) != 0 {
		t.Fatalf("seeks before file-loaded = %v, want none", got)
	}

	// The user plays something else while the cued file never loaded.
	if err := env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	env.mpv.SetAutoLoad(true)
	env.mpv.LoadNow() // the replacement file loads
	waitFor(t, env.p, "replacement playing", func(s State) bool {
		return s.Playing && !s.Paused && s.Index == 0
	})
	if got := env.mpv.Seeks(); len(got) != 0 {
		t.Errorf("seeks = %v, want none (stale cued seek dropped)", got)
	}
}

// Cue over a playing queue must replace it and come up paused — the same
// mpv pause-property persistence Play works around, in reverse.
func TestCueReplacesPlayingQueuePaused(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.Play(context.Background(), sampleQueue("http://media.invalid", 3), 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })

	if err := env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 3), 2, 10); err != nil {
		t.Fatalf("Cue: %v", err)
	}
	waitForStateOn(t, env, "replaced and cued paused", func(s State) bool {
		return s.Index == 2 && s.Playing && s.Paused && !s.Loading
	}, func() bool { return slices.Equal(env.mpv.Seeks(), []float64{10}) })
	st := env.p.Snapshot()
	if !env.mpv.Paused() {
		t.Error("mpv pause property = false, want true after Cue")
	}
	if st.PlaySeq != 2 {
		t.Errorf("PlaySeq = %d, want 2 (one per accepted load)", st.PlaySeq)
	}
	if st.Position != 10 {
		t.Errorf("Position = %v, want 10", st.Position)
	}
}

func TestCueValidatesArguments(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.Cue(context.Background(), nil, 0, 0); err == nil {
		t.Error("Cue with empty queue: got nil error, want one")
	}
	if err := env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 2), 2, 0); err == nil {
		t.Error("Cue with out-of-range index: got nil error, want one")
	}
}

// If mpv rejects the pause=true property, Cue must fail WITHOUT loading:
// the pause is what guarantees a cued restore never auto-plays, so a load
// that goes out on an unconfirmed pause could start making noise on its own.
func TestCueRefusesToLoadWhenPauseCannotBeSet(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.mpv.SetFailSetPause("error setting property")
	if err := env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 2), 1, 30); err == nil {
		t.Fatal("Cue with rejected pause set: got nil error, want one")
	}
	if got := env.mpv.LoadFiles(); len(got) != 0 {
		t.Errorf("loadfile targets = %v, want none (no load without a guaranteed pause)", got)
	}
	if env.mpv.Paused() {
		t.Error("mpv pause property = true, want false (rejection leaves it untouched)")
	}
	st := env.p.Snapshot()
	if len(st.Queue) != 0 || st.Playing || st.Paused || st.Loading || st.PlaySeq != 0 {
		t.Errorf("state after failed Cue = %+v, want the previous (idle) state untouched", st)
	}

	// Once mpv cooperates again, the same Cue works and stays paused.
	env.mpv.SetFailSetPause("")
	q := sampleQueue("http://media.invalid", 2)
	if err := env.p.Cue(context.Background(), q, 1, 30); err != nil {
		t.Fatalf("Cue after clearing the rejection: %v", err)
	}
	waitForStateOn(t, env, "retried cued seek applied", func(s State) bool {
		return s.Index == 1 && s.Playing && s.Paused && !s.Loading
	}, func() bool { return slices.Equal(env.mpv.Seeks(), []float64{30}) })
	if !env.mpv.Paused() {
		t.Error("mpv pause property = false, want true after retried Cue")
	}
}

// Without a valid duration the player cannot bound a seek: seeking to the
// saved position unbounded could park the file at or past its end, where
// resuming instantly advances the queue. The seek must be skipped and the
// file left cued at its start.
func TestCueSkipsSeekWhenDurationInvalid(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.mpv.SetDuration(0) // success reply carrying an invalid duration
	if err := env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, 30); err != nil {
		t.Fatalf("Cue: %v", err)
	}
	waitFor(t, env.p, "cued at start with invalid duration", func(s State) bool {
		return s.Playing && s.Paused && !s.Loading && s.Position == 0
	})
	if got := env.mpv.Seeks(); len(got) != 0 {
		t.Errorf("seeks = %v, want none (duration unknown)", got)
	}
	if st := env.p.Snapshot(); st.Duration != 0 {
		t.Errorf("Duration = %v, want 0", st.Duration)
	}
}

// A failing duration query must equally skip the seek, never fall through
// to an unbounded one.
func TestCueSkipsSeekWhenDurationQueryFails(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.mpv.SetFailDuration(true)
	if err := env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, 30); err != nil {
		t.Fatalf("Cue: %v", err)
	}
	waitFor(t, env.p, "cued at start with failed duration query", func(s State) bool {
		return s.Playing && s.Paused && !s.Loading && s.Position == 0
	})
	if got := env.mpv.Seeks(); len(got) != 0 {
		t.Errorf("seeks = %v, want none (duration unavailable)", got)
	}
}

// A position that is not a usable finite number must never arm a seek:
// NaN survives naive range checks, and an infinite position would seek
// unbounded. Both cue at the start instead.
func TestCueNonFinitePositionCuesAtStart(t *testing.T) {
	for name, pos := range map[string]float64{"NaN": math.NaN(), "+Inf": math.Inf(1)} {
		t.Run(name, func(t *testing.T) {
			env := newTestPlayer(t, nil)
			if err := env.p.Cue(context.Background(), sampleQueue("http://media.invalid", 1), 0, pos); err != nil {
				t.Fatalf("Cue: %v", err)
			}
			waitFor(t, env.p, "cued at start", func(s State) bool {
				return s.Playing && s.Paused && !s.Loading && s.Position == 0
			})
			if got := env.mpv.Seeks(); len(got) != 0 {
				t.Errorf("seeks = %v, want none", got)
			}
			if st := env.p.Snapshot(); st.Position != 0 {
				t.Errorf("Position = %v, want 0", st.Position)
			}
		})
	}
}
