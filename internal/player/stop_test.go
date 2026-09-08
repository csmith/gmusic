package player

import (
	"context"
	"testing"
	"time"
)

func TestStopHaltsPlaybackAndKeepsQueue(t *testing.T) {
	env := newTestPlayer(t, nil)
	tracks := sampleQueue("http://media.invalid", 3)
	if err := env.p.Play(context.Background(), tracks, 1); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing track 1", func(s State) bool {
		return s.Playing && !s.Loading && s.Index == 1
	})

	if err := env.p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	st := waitFor(t, env.p, "stopped", func(s State) bool {
		return !s.Playing && !s.Paused && !s.Loading && s.Position == 0 && s.Duration == 0
	})
	if st.Index != 1 || len(st.Queue) != 3 {
		t.Errorf("after stop: index %d of %d tracks, want queue retained at index 1",
			st.Index, len(st.Queue))
	}

	// Pause after stop must be a no-op, not resurrect the track.
	if err := env.p.Pause(context.Background()); err != nil {
		t.Fatalf("Pause after stop: %v", err)
	}

	// Playback resumes from the retained index: Next goes to track 2.
	if err := env.p.Next(context.Background()); err != nil {
		t.Fatalf("Next after stop: %v", err)
	}
	waitFor(t, env.p, "playing track 2 after resume", func(s State) bool {
		return s.Playing && !s.Loading && s.Index == 2
	})
}

func TestStopBeforePlaybackIsNoop(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop with no queue: %v", err)
	}
	if loads := env.mpv.LoadFiles(); len(loads) != 0 {
		t.Errorf("unexpected loadfile calls: %v", loads)
	}
}

func TestRepeatedStopIsIdempotent(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	for i := 1; i <= 2; i++ {
		if err := env.p.Stop(context.Background()); err != nil {
			t.Fatalf("Stop #%d: %v", i, err)
		}
	}
	st := waitFor(t, env.p, "stopped", func(s State) bool {
		return !s.Playing && !s.Paused && !s.Loading && s.Position == 0
	})
	if st.Index != 0 || len(st.Queue) != 2 {
		t.Errorf("after repeated stops: index %d of %d, want retained 0/2", st.Index, len(st.Queue))
	}
	if st.Error != "" {
		t.Errorf("Error = %q, want empty", st.Error)
	}
}

// A delayed end-file after Stop must neither advance the queue nor surface
// an error — Stop already consumed the track's EOF slot.
func TestDelayedEndFileEventsAfterStopAreInert(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 3), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && s.Index == 0 })

	if err := env.p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitFor(t, env.p, "stopped", func(s State) bool { return !s.Playing })

	env.mpv.EndFile("eof") // late natural end from the stopped track
	env.mpv.EndFile("stop")
	env.mpv.EndFile("eof")
	time.Sleep(50 * time.Millisecond)

	st := env.p.Snapshot()
	if st.Playing || st.Loading || st.Index != 0 || len(st.Queue) != 3 {
		t.Errorf("state after delayed end-files = playing:%v loading:%v index:%d queue:%d, want stopped, retained 0/3",
			st.Playing, st.Loading, st.Index, len(st.Queue))
	}
	if st.Error != "" {
		t.Errorf("Error = %q, want empty (stop/eof end-files must not mark an error)", st.Error)
	}
}

func TestStopAfterPauseReportsStopped(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	if err := env.p.Pause(context.Background()); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	waitFor(t, env.p, "paused", func(s State) bool { return s.Paused })

	if err := env.p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop from paused: %v", err)
	}
	waitFor(t, env.p, "stopped from paused", func(s State) bool {
		return !s.Playing && !s.Paused && s.Position == 0
	})
}

// Stopping while a load is still in flight must not leave the in-flight
// marker behind: the next play has to load, play and EOF-advance normally.
func TestStopDuringLoadingDoesNotStick(t *testing.T) {
	env := newTestPlayer(t, nil)
	tracks := sampleQueue("http://media.invalid", 2)

	if err := env.p.Play(context.Background(), tracks, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	// Stop immediately — the load may still be in flight.
	if err := env.p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitFor(t, env.p, "stopped", func(s State) bool { return !s.Playing && !s.Loading })

	if err := env.p.Play(context.Background(), tracks, 0); err != nil {
		t.Fatalf("re-Play: %v", err)
	}
	waitFor(t, env.p, "playing again", func(s State) bool {
		return s.Playing && !s.Loading && s.Index == 0
	})
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "natural EOF advanced after re-play", func(s State) bool {
		return s.Index == 1
	})
}
