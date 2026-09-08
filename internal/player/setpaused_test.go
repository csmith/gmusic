package player

import (
	"context"
	"testing"
)

// Media keys must be idempotent, unlike the transport's toggle: Pause set
// twice must stay paused (one engine command), and SetPaused(false) on a
// paused player must resume it.
func TestSetPausedPausesIdempotentlyAndResumes(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })

	// Play's own un-pause is the one set so far.
	if n := env.mpv.PauseSets(); n != 1 {
		t.Fatalf("pause sets after Play = %d, want 1", n)
	}
	if err := env.p.SetPaused(context.Background(), true); err != nil {
		t.Fatalf("SetPaused(true): %v", err)
	}
	waitFor(t, env.p, "paused", func(s State) bool { return s.Paused && s.Playing })
	st := env.p.Snapshot()
	if !st.Playing || !st.Paused {
		t.Errorf("state after pause = playing:%v paused:%v, want playing+paused", st.Playing, st.Paused)
	}

	// The idempotence contract: a second Pause key press must not resume.
	if err := env.p.SetPaused(context.Background(), true); err != nil {
		t.Fatalf("second SetPaused(true): %v", err)
	}
	if n := env.mpv.PauseSets(); n != 2 {
		t.Errorf("pause sets after repeated SetPaused(true) = %d, want 2 (already in the requested state)", n)
	}
	waitFor(t, env.p, "still paused", func(s State) bool { return s.Paused })
	if !env.mpv.Paused() {
		t.Error("fake mpv pause property = false, want true")
	}

	if err := env.p.SetPaused(context.Background(), false); err != nil {
		t.Fatalf("SetPaused(false): %v", err)
	}
	waitFor(t, env.p, "resumed", func(s State) bool { return s.Playing && !s.Paused })
	if env.mpv.Paused() {
		t.Error("fake mpv pause property = true, want false after resume")
	}
}

// SetPaused on an idle player must be a no-op: it must not send commands
// and must not conjure playback from a retained queue.
func TestSetPausedIdleIsNoop(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	if err := env.p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitFor(t, env.p, "stopped", func(s State) bool { return !s.Playing && !s.Loading })
	sets := env.mpv.PauseSets() // Play's un-pause + Stop's un-pause

	for _, paused := range []bool{true, false} {
		if err := env.p.SetPaused(context.Background(), paused); err != nil {
			t.Fatalf("SetPaused(%v) while idle: %v", paused, err)
		}
	}
	st := env.p.Snapshot()
	if st.Playing || st.Paused || st.Loading {
		t.Errorf("idle state after SetPaused = %+v, want still stopped", st)
	}
	if got := env.mpv.PauseSets(); got != sets {
		t.Errorf("pause sets = %d, want %d (idle SetPaused must not reach mpv)", got, sets)
	}
}
