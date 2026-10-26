package player

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// playNextQueue builds a source queue of n tracks plus m temporary
// play-next tracks with distinct ids and URLs.
func playNextQueue(base string, n, m int) (source, temp []Track) {
	source = sampleQueue(base, n)
	temp = make([]Track, m)
	for i := range temp {
		temp[i] = Track{
			ID:       fmt.Sprintf("x%d", i),
			Title:    fmt.Sprintf("Temp %d", i),
			Artist:   "Artist",
			Album:    "Album",
			Duration: 180,
			URL:      fmt.Sprintf("%s/temp%d.mp3", base, i),
		}
	}
	return source, temp
}

// TestPlayNextRunsBeforeSourceResumes covers the core promise: with a run
// armed during source playback, natural end-of-file plays the run first, in
// order, while the source queue and cursor stay untouched; the drain resumes
// exactly at the preserved cursor.
func TestPlayNextRunsBeforeSourceResumes(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 2)

	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })

	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	st := env.p.Snapshot()
	if !st.HasNext() {
		t.Error("HasNext = false with a pending run")
	}
	if pending := st.PlayNextPending(); len(pending) != 2 || pending[0].ID != "x0" || pending[1].ID != "x1" {
		t.Errorf("PlayNextPending = %+v, want [x0 x1]", pending)
	}
	if _, temp := st.PlayNextCurrent(); temp {
		t.Error("PlayNextCurrent = true while a source track is loaded")
	}
	if cur, tempNow, ok := st.Current(); !ok || tempNow || cur.ID != "t0" {
		t.Errorf("Current = %+v temp=%v ok=%v, want t0/false/true", cur, tempNow, ok)
	}

	// The interrupted source track ends: the run starts without touching
	// the source queue or the cursor.
	env.mpv.EndFile("eof")
	st = waitFor(t, env.p, "temp track playing", func(s State) bool {
		return s.PlaySeq == 2 && s.PlayNextActive && !s.Loading && s.Playing
	})
	if st.Index != 1 {
		t.Errorf("Index = %d during run, want 1 (source cursor preserved)", st.Index)
	}
	if len(st.Queue) != 3 || st.Queue[0].ID != "t0" {
		t.Errorf("Queue mutated by run: %+v", st.Queue)
	}
	if cur, temp, ok := st.Current(); !ok || !temp || cur.ID != "x0" {
		t.Errorf("Current = %+v temp=%v ok=%v, want x0/true/true", cur, temp, ok)
	}
	if pending := st.PlayNextPending(); len(pending) != 1 || pending[0].ID != "x1" {
		t.Errorf("PlayNextPending = %+v, want [x1]", pending)
	}

	env.mpv.EndFile("eof")
	st = waitFor(t, env.p, "second temp track", func(s State) bool {
		return s.PlaySeq == 3 && s.PlayNextPos == 1 && !s.Loading
	})
	if st.Index != 1 {
		t.Errorf("Index = %d during run, want 1", st.Index)
	}

	// The run drains into the source at the cursor.
	env.mpv.EndFile("eof")
	st = waitFor(t, env.p, "source resumed", func(s State) bool {
		return s.PlaySeq == 4 && !s.PlayNextActive && !s.Loading && s.Playing
	})
	if st.Index != 1 {
		t.Errorf("Index = %d after drain, want 1", st.Index)
	}
	if st.PlayNextPos != -1 || len(st.PlayNext) != 0 {
		t.Errorf("run not cleared after drain: pos=%d len=%d", st.PlayNextPos, len(st.PlayNext))
	}
	want := []string{source[0].URL, temp[0].URL, temp[1].URL, source[1].URL}
	if loads := env.mpv.LoadFiles(); len(loads) != 4 {
		t.Fatalf("loadfile targets = %v, want %v", loads, want)
	} else {
		for i, w := range want {
			if loads[i] != w {
				t.Errorf("loads[%d] = %s, want %s (all: %v)", i, loads[i], w, loads)
			}
		}
	}

	// After the run, normal queue behaviour continues.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "advanced to t2", func(s State) bool {
		return s.PlaySeq == 5 && s.Index == 2 && s.Playing
	})
}

// TestPlayNextNextStartsRunImmediately covers the explicit-skip path: Next
// during source playback starts the run at once, advancing the cursor past
// the skipped track; the drain then resumes there.
func TestPlayNextNextStartsRunImmediately(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 1)

	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next: %v", err)
	}
	waitFor(t, env.p, "track 1", func(s State) bool { return s.Index == 1 && s.Playing && !s.Loading })

	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next into run: %v", err)
	}
	st := waitFor(t, env.p, "temp playing", func(s State) bool {
		return s.PlaySeq == 3 && s.PlayNextActive && !s.Loading
	})
	if st.Index != 2 {
		t.Errorf("Index = %d during run, want 2 (skipped track not resumed)", st.Index)
	}
	env.mpv.EndFile("eof")
	st = waitFor(t, env.p, "drained into source", func(s State) bool {
		return s.PlaySeq == 4 && !s.PlayNextActive && s.Index == 2
	})
	loads := env.mpv.LoadFiles()
	want := []string{source[0].URL, source[1].URL, temp[0].URL, source[2].URL}
	if len(loads) != len(want) {
		t.Fatalf("loads = %v, want %v", loads, want)
	}
	for i := range want {
		if loads[i] != want[i] {
			t.Errorf("loads[%d] = %s, want %s", i, loads[i], want[i])
		}
	}
}

// TestPlayNextNextAtLastTempDrainsIntoSource covers Next pressed on the last
// temporary track: the run is consumed and the source continues.
func TestPlayNextNextAtLastTempDrainsIntoSource(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 2)

	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	if err := env.p.Next(ctx); err != nil { // skip t0 into the run
		t.Fatalf("Next: %v", err)
	}
	waitFor(t, env.p, "temp x0", func(s State) bool { return s.PlayNextActive && !s.Loading })
	if err := env.p.Next(ctx); err != nil { // within the run
		t.Fatalf("Next: %v", err)
	}
	waitFor(t, env.p, "temp x1", func(s State) bool { return s.PlayNextPos == 1 && !s.Loading })
	if err := env.p.Next(ctx); err != nil { // past the run: source resumes
		t.Fatalf("Next at last temp: %v", err)
	}
	st := waitFor(t, env.p, "source resumed by Next", func(s State) bool {
		return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading
	})
	if len(st.PlayNext) != 0 || st.PlayNextPos != -1 {
		t.Errorf("run not consumed: %+v pos=%d", st.PlayNext, st.PlayNextPos)
	}
}

// TestPlayNextAtEndOfSourceDrainsToIdle covers a run entered from the last
// source track: the cursor rests one past the end (Index == len(Queue)),
// the run plays fully, and the drain idles like end-of-queue.
func TestPlayNextAtEndOfSourceDrainsToIdle(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 2)

	if err := env.p.Play(ctx, source, 1); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing last source track", func(s State) bool { return s.Index == 1 && s.Playing })

	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	// Natural EOF on the last source track: the run takes over, cursor
	// moves one past the end.
	env.mpv.EndFile("eof")
	st := waitFor(t, env.p, "temp playing at end", func(s State) bool {
		return s.PlaySeq == 2 && s.PlayNextActive && !s.Loading
	})
	if st.Index != len(source) {
		t.Errorf("Index = %d, want %d (one past the end)", st.Index, len(source))
	}

	env.mpv.EndFile("eof")
	waitFor(t, env.p, "second temp", func(s State) bool {
		return s.PlaySeq == 3 && s.PlayNextPos == 1 && !s.Loading
	})
	env.mpv.EndFile("eof")
	st = waitFor(t, env.p, "drained to idle", func(s State) bool { return !s.Playing && !s.Loading })
	if st.Index != len(source) {
		t.Errorf("Index = %d after idle drain, want %d", st.Index, len(source))
	}
	if st.PlayNextActive || len(st.PlayNext) != 0 {
		t.Errorf("run not cleared at idle drain: active=%v len=%d", st.PlayNextActive, len(st.PlayNext))
	}
	if loads := env.mpv.LoadFiles(); len(loads) != 3 {
		t.Errorf("loadfile count = %d (%v), want 3 (source plays once, run twice, no replay)", len(loads), loads)
	}
}

// TestPlayNextAtEndOfSourceThenNextAfterIdle: after the drain idled the
// player, Next stays a no-op (nothing left anywhere).
func TestPlayNextDrainedIdleNextIsNoop(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 1, 1)
	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "temp playing", func(s State) bool {
		return s.PlayNextActive && !s.Loading && env.mpv.LoadedCount() == 2
	})
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "idle", func(s State) bool { return !s.Playing && !s.Loading })

	loads := len(env.mpv.LoadFiles())
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next after everything ended: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if now := len(env.mpv.LoadFiles()); now != loads {
		t.Errorf("Next after idle loaded another file (%d → %d)", loads, now)
	}
}

// TestNextAtLastTempWithExhaustedSourceStopsIntoIdle is the regression for
// the confirmed Next bug: skipping the last temporary track while the source
// queue is exhausted used to consume the run and return nil without telling
// mpv anything — the temporary audio kept playing while Playing stayed true
// and no current track was published. Next must really stop the loaded
// playback (stop IPC, stale-EOF/probe handling like Stop) and settle into
// idle: Playing false, no current track, no run left.
func TestNextAtLastTempWithExhaustedSourceStopsIntoIdle(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 1)

	if err := env.p.Play(ctx, source, 1); err != nil { // last source track
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing last source track", func(s State) bool { return s.Index == 1 && s.Playing })
	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	env.mpv.EndFile("eof") // s1 ends → the run starts, cursor rests one past the end
	st := waitFor(t, env.p, "temp playing at end of source", func(s State) bool {
		return s.PlaySeq == 2 && s.PlayNextActive && s.Playing && !s.Loading
	})
	if st.Index != len(source) {
		t.Errorf("Index = %d, want %d (one past the end)", st.Index, len(source))
	}

	loads, stops := len(env.mpv.LoadFiles()), env.mpv.StopCount()
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next at last temp with exhausted source: %v", err)
	}
	// The loaded playback really stopped: exactly one stop went out and no
	// new file was loaded.
	if now := env.mpv.StopCount(); now != stops+1 {
		t.Errorf("stop commands = %d, want %d: Next left mpv playing", now, stops+1)
	}
	if now := len(env.mpv.LoadFiles()); now != loads {
		t.Errorf("loadfile count changed (%d → %d) on skip-to-idle", loads, now)
	}

	// The state is fully idle: Playing false, no current-track metadata.
	st = waitFor(t, env.p, "idle after last temp skipped", func(s State) bool {
		return !s.Playing && !s.Loading && !s.Paused && s.Position == 0 && s.Duration == 0
	})
	if st.PlayNextActive || len(st.PlayNext) != 0 || st.PlayNextPos != -1 {
		t.Errorf("run not cleared: active=%v len=%d pos=%d", st.PlayNextActive, len(st.PlayNext), st.PlayNextPos)
	}
	if _, _, ok := st.Current(); ok {
		t.Errorf("Current still reports %+v while idle", st.Queue)
	}

	// Stale end-files from the stopped playback (the stop command's own
	// end-file "stop" plus a late duplicate "eof") must not disturb the
	// idle state or set an error.
	env.mpv.EndFile("eof")
	env.mpv.EndFile("stop")
	time.Sleep(50 * time.Millisecond)
	st = env.p.Snapshot()
	if st.Playing || st.Loading || st.Error != "" || st.Position != 0 {
		t.Errorf("stale end-files disturbed idle state: playing=%v loading=%v pos=%v error=%q",
			st.Playing, st.Loading, st.Position, st.Error)
	}
	if _, _, ok := st.Current(); ok {
		t.Error("Current resurrected by stale end-files")
	}

	// A further Next stays a no-op: nothing left anywhere.
	loads, stops = len(env.mpv.LoadFiles()), env.mpv.StopCount()
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next once idle: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if now := len(env.mpv.LoadFiles()); now != loads {
		t.Errorf("Next once idle loaded another file (%d → %d)", loads, now)
	}
	if now := env.mpv.StopCount(); now != stops {
		t.Errorf("Next once idle sent stop commands (%d → %d)", stops, now)
	}
}

// TestNextAtLastTempWithNoSourceStopsIntoIdle: the same skip-to-idle bug,
// for a run with no source queue at all.
func TestNextAtLastTempWithNoSourceStopsIntoIdle(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	_, temp := playNextQueue("http://media.invalid", 0, 1)

	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext with no source queue: %v", err)
	}
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next to start run: %v", err)
	}
	waitFor(t, env.p, "temp playing without source", func(s State) bool {
		return s.PlayNextActive && s.Playing && !s.Loading
	})

	loads, stops := len(env.mpv.LoadFiles()), env.mpv.StopCount()
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next at last temp without source: %v", err)
	}
	if now := env.mpv.StopCount(); now != stops+1 {
		t.Errorf("stop commands = %d, want %d: Next left mpv playing", now, stops+1)
	}
	if now := len(env.mpv.LoadFiles()); now != loads {
		t.Errorf("loadfile count changed (%d → %d) on skip-to-idle", loads, now)
	}
	st := waitFor(t, env.p, "idle after last temp without source", func(s State) bool {
		return !s.Playing && !s.Loading && !s.Paused
	})
	if st.PlayNextActive || len(st.PlayNext) != 0 || st.PlayNextPos != -1 {
		t.Errorf("run not cleared: active=%v len=%d pos=%d", st.PlayNextActive, len(st.PlayNext), st.PlayNextPos)
	}
	if _, tempNow, ok := st.Current(); ok || tempNow {
		t.Error("Current still reports a track while idle")
	}
}

// TestPreviousWalksBackThroughRun covers Previous inside the run: it steps
// back through the temporary tracks, then returns to the displaced source
// track, and the run resumes after that source track ends again.
func TestPreviousWalksBackThroughRun(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 3)

	if err := env.p.Play(ctx, source, 1); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Index == 1 && s.Playing })
	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	env.mpv.EndFile("eof") // s1 ends → x0
	waitFor(t, env.p, "x0", func(s State) bool {
		return s.PlayNextActive && s.PlayNextPos == 0 && !s.Loading && env.mpv.LoadedCount() == 2
	})
	env.mpv.EndFile("eof") // x0 ends → x1
	waitFor(t, env.p, "x1", func(s State) bool {
		return s.PlayNextPos == 1 && !s.Loading && env.mpv.LoadedCount() == 3
	})

	// Previous inside the run: back to x0.
	if err := env.p.Previous(ctx); err != nil {
		t.Fatalf("Previous: %v", err)
	}
	st := waitFor(t, env.p, "back to x0", func(s State) bool {
		return s.PlayNextPos == 0 && s.PlayNextActive && !s.Loading
	})
	if st.Index != 2 {
		t.Errorf("Index = %d, want 2 (cursor untouched inside the run)", st.Index)
	}

	// Previous at the run's start: back to the displaced source track; the
	// run stays armed.
	if err := env.p.Previous(ctx); err != nil {
		t.Fatalf("Previous at run start: %v", err)
	}
	st = waitFor(t, env.p, "back to source s1", func(s State) bool {
		return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading && env.mpv.LoadedCount() == 5
	})
	if cur, tempNow, ok := st.Current(); !ok || tempNow || cur.ID != "t1" {
		t.Errorf("Current = %+v temp=%v, want t1/false", cur, tempNow)
	}
	if pending := st.PlayNextPending(); len(pending) != 3 || pending[0].ID != "x0" {
		t.Errorf("run not re-armed at start after Previous: pending = %+v", pending)
	}

	// When that source track ends again, the run resumes from its start.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "run resumed at x0", func(s State) bool {
		return s.PlayNextActive && s.PlayNextPos == 0 && !s.Loading && env.mpv.LoadedCount() == 6
	})
	loads := env.mpv.LoadFiles()
	want := []string{source[1].URL, temp[0].URL, temp[1].URL, temp[0].URL, source[1].URL, temp[0].URL}
	if len(loads) != len(want) {
		t.Fatalf("loads = %v, want %v", loads, want)
	}
	for i := range want {
		if loads[i] != want[i] {
			t.Errorf("loads[%d] = %s, want %s (all %v)", i, loads[i], want[i], loads)
		}
	}
}

// TestPreviousAtRunStartWithNoEarlierSourceRestartsTemp: with no source
// queue at all, Previous at the run's first track restarts it.
func TestPreviousAtRunStartWithNoEarlierSourceRestartsTemp(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	_, temp := playNextQueue("http://media.invalid", 0, 2)

	// A run armed with no source at all: Next starts it.
	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext with no source queue: %v", err)
	}
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next to start run: %v", err)
	}
	st := waitFor(t, env.p, "temp playing without source", func(s State) bool {
		return s.PlayNextActive && !s.Loading && s.Playing
	})
	if cur, tempNow, ok := st.Current(); !ok || !tempNow || cur.ID != "x0" {
		t.Errorf("Current = %+v temp=%v ok=%v, want x0/true/true", cur, tempNow, ok)
	}

	// Previous at the run start with nothing before it restarts the track.
	if err := env.p.Previous(ctx); err != nil {
		t.Fatalf("Previous at run start without source: %v", err)
	}
	waitFor(t, env.p, "x0 restarted", func(s State) bool {
		return s.PlayNextActive && s.PlayNextPos == 0 && env.mpv.LoadedCount() == 2
	})
	if loads := env.mpv.LoadFiles(); len(loads) != 2 || loads[0] != temp[0].URL || loads[1] != temp[0].URL {
		t.Errorf("loads = %v, want [%s %s]", loads, temp[0].URL, temp[0].URL)
	}
}

// TestPlayNextThenDrainWithoutSourceIdles: a run with no source queue drains
// to idle instead of erroring.
func TestPlayNextThenDrainWithoutSourceIdles(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	_, temp := playNextQueue("http://media.invalid", 0, 2)

	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next: %v", err)
	}
	waitFor(t, env.p, "x0", func(s State) bool {
		return s.PlayNextActive && !s.Loading && env.mpv.LoadedCount() == 1
	})
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "x1", func(s State) bool {
		return s.PlayNextPos == 1 && !s.Loading && env.mpv.LoadedCount() == 2
	})
	env.mpv.EndFile("eof")
	st := waitFor(t, env.p, "idle after run without source", func(s State) bool {
		return !s.Playing && !s.Loading
	})
	if st.PlayNextActive || len(st.PlayNext) != 0 {
		t.Errorf("run not cleared: active=%v len=%d", st.PlayNextActive, len(st.PlayNext))
	}
}

// TestPlayAndCueReplaceRun: both replacement APIs drop a pending run.
func TestPlayAndCueReplaceRun(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 1)

	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	if err := env.p.Play(ctx, source, 2); err != nil {
		t.Fatalf("Play replacement: %v", err)
	}
	st := waitFor(t, env.p, "replacement playing", func(s State) bool {
		return s.Index == 2 && s.Playing && !s.Loading
	})
	if st.PlayNextActive || len(st.PlayNext) != 0 || st.PlayNextPos != -1 {
		t.Errorf("Play did not clear the run: active=%v len=%d pos=%d", st.PlayNextActive, len(st.PlayNext), st.PlayNextPos)
	}

	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	if err := env.p.Cue(ctx, source, 1, 30); err != nil {
		t.Fatalf("Cue: %v", err)
	}
	st = waitFor(t, env.p, "cued", func(s State) bool { return s.Paused && !s.Loading && env.mpv.LoadedCount() == 3 })
	if st.PlayNextActive || len(st.PlayNext) != 0 || st.PlayNextPos != -1 {
		t.Errorf("Cue did not clear the run: active=%v len=%d pos=%d", st.PlayNextActive, len(st.PlayNext), st.PlayNextPos)
	}
	// The run is gone: EOF of the cued track (after resume) must advance in
	// the source, not into a stale temp track.
	if err := env.p.SetPaused(ctx, false); err != nil {
		t.Fatalf("resume: %v", err)
	}
	waitFor(t, env.p, "resumed", func(s State) bool { return s.Playing && !s.Paused && !s.Loading && env.mpv.LoadedCount() == 3 })
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "advanced within source", func(s State) bool {
		return s.Index == 2 && !s.PlayNextActive
	})
}

// TestStopKeepsRun: Stop preserves the run like the source queue; the
// interrupted temp track stays the run's cursor and — since it is still
// reported by PlayNextPending — Next restarts that interrupted track rather
// than skipping to its successor. The run then continues normally.
func TestStopKeepsRun(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 3)

	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	env.mpv.EndFile("eof") // s0 ends → x0
	waitFor(t, env.p, "x0", func(s State) bool {
		return s.PlaySeq == 2 && s.PlayNextActive && !s.Loading
	})
	env.mpv.EndFile("eof") // x0 ends → x1
	waitFor(t, env.p, "x1", func(s State) bool {
		return s.PlayNextPos == 1 && !s.Loading && env.mpv.LoadedCount() == 3
	})

	if err := env.p.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	st := waitFor(t, env.p, "stopped", func(s State) bool { return !s.Playing && !s.Loading })
	if len(st.PlayNext) != 3 || st.PlayNextPos != 1 {
		t.Errorf("Stop disturbed the run: len=%d pos=%d", len(st.PlayNext), st.PlayNextPos)
	}
	// Nothing is loaded, so nothing is "current" — but the run survives.
	if _, temp := st.PlayNextCurrent(); temp {
		t.Error("PlayNextCurrent true while stopped")
	}
	// The interrupted track is still to come.
	if pending := st.PlayNextPending(); len(pending) != 2 || pending[0].ID != "x1" {
		t.Errorf("PlayNextPending after stop = %+v, want [x1 x2]", pending)
	}

	// Next restarts the interrupted track, exactly as the pending list
	// (still starting at x1) promises: no successor is skipped over.
	loads := len(env.mpv.LoadFiles())
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next after stop: %v", err)
	}
	st = waitFor(t, env.p, "interrupted x1 restarted", func(s State) bool {
		return s.PlayNextPos == 1 && s.Playing && !s.Loading && env.mpv.LoadedCount() == loads+1
	})
	if pending := st.PlayNextPending(); len(pending) != 1 || pending[0].ID != "x2" {
		t.Errorf("PlayNextPending after restart = %+v, want [x2]", pending)
	}
	if got := env.mpv.LoadFiles(); got[len(got)-1] != temp[1].URL {
		t.Errorf("Next after stop loaded %s, want the interrupted %s", got[len(got)-1], temp[1].URL)
	}

	// The run continues normally from the restart: x2, then the source at
	// the preserved cursor.
	env.mpv.EndFile("eof") // x1 ends → x2
	waitFor(t, env.p, "x2", func(s State) bool {
		return s.PlayNextPos == 2 && !s.Loading && env.mpv.LoadedCount() == loads+2
	})
	env.mpv.EndFile("eof") // x2 ends → source resumes
	st = waitFor(t, env.p, "source resumed after restarted run", func(s State) bool {
		return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading && env.mpv.LoadedCount() == loads+3
	})
	if len(st.PlayNext) != 0 || st.PlayNextPos != -1 {
		t.Errorf("run not consumed after drain: len=%d pos=%d", len(st.PlayNext), st.PlayNextPos)
	}
}

// TestPlayNextArmedWhileIdleStartsOnNext: a run queued while the player is
// idle (nothing loaded) waits for an explicit Next.
func TestPlayNextArmedWhileIdleStartsOnNext(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 1)

	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "t1", func(s State) bool {
		return s.Index == 1 && !s.Loading && env.mpv.LoadedCount() == 2
	})
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "idle at end of queue", func(s State) bool { return !s.Playing && !s.Loading })

	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext while idle: %v", err)
	}
	st := env.p.Snapshot()
	if st.Playing || st.PlayNextActive {
		t.Fatalf("enqueuing must not start playback: playing=%v active=%v", st.Playing, st.PlayNextActive)
	}
	if !st.HasNext() {
		t.Error("HasNext = false with an armed run while idle")
	}
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next to start armed run: %v", err)
	}
	waitFor(t, env.p, "temp playing from idle", func(s State) bool {
		return s.PlayNextActive && s.Playing && !s.Loading && env.mpv.LoadedCount() == 3
	})
}

// TestPlayNextPrefetchFollowsRun: the prefetcher downloads the run's
// upcoming tracks (not just the source's).
func TestPlayNextPrefetchFollowsRun(t *testing.T) {
	hs := newHitServer(t, map[string]string{
		"/temp0.mp3": "AAAACONTENT", "/temp1.mp3": "BBBBCONTENT",
	})
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = hs.Client()
	})
	ctx := context.Background()
	source, temp := playNextQueue(hs.URL, 2, 2)

	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	waitForCacheHit(t, env.p, temp[0].URL) // the run is prefetched, ahead of the source
	waitForCacheHit(t, env.p, temp[1].URL)
}

// TestPlayNextArmedRunPrefetchPrioritizesRunOverSource: appending temporary
// tracks starts downloading them at once, ahead of the source queue. While
// two uncached run tracks are pending, the bounded prefetch window (the next
// two tracks in effective play order) is spent on the run and the source's
// following track is not fetched; once the run's tracks are cached the
// source's window refills around its own cursor.
func TestPlayNextArmedRunPrefetchPrioritizesRunOverSource(t *testing.T) {
	hs := newHitServer(t, map[string]string{
		"/track1.mp3": "S1", "/track2.mp3": "S2", "/track3.mp3": "S3",
		"/temp0.mp3": "X0", "/temp1.mp3": "X1", "/temp2.mp3": "X2",
	})
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = hs.Client()
	})
	ctx := context.Background()
	source := sampleQueue(hs.URL, 4)
	_, temp := playNextQueue(hs.URL, 0, 3)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	waitForCacheHit(t, env.p, source[1].URL)
	waitForCacheHit(t, env.p, source[2].URL)
	assert.Zero(t, hs.hitsFor("/track3.mp3"),
		"the window is the next two tracks; track3 must not download")

	// Arming a run with two uncached tracks consumes the whole window: both
	// download immediately on append and outrank the source.
	require.NoError(t, env.p.PlayNext(ctx, temp[:2]))
	waitForCacheHit(t, env.p, temp[0].URL)
	waitForCacheHit(t, env.p, temp[1].URL)
	assert.Zero(t, hs.hitsFor("/track3.mp3"),
		"the run's pending tracks outrank the source in the bounded window")

	// With the run's earlier tracks cached, appending one more track
	// restarts the window: the new run track and the source's next track
	// share the two download slots.
	require.NoError(t, env.p.PlayNext(ctx, temp[2:]))
	waitForCacheHit(t, env.p, temp[2].URL)
	waitForCacheHit(t, env.p, source[3].URL)
	assert.Equal(t, int64(1), hs.hitsFor("/track3.mp3"),
		"the source's window refills once the run's tracks are cached")
}

// TestPlayNextTempTracksPlayFromCachedFiles: temporary tracks prefetched by
// the armed run are played from the local cache — mpv is handed the cached
// file path, exactly like upcoming playlist tracks — and after the run
// drains the source resumes from the cache at its preserved cursor. No
// track is ever re-downloaded.
func TestPlayNextTempTracksPlayFromCachedFiles(t *testing.T) {
	hs := newHitServer(t, map[string]string{
		"/track1.mp3": "S1", "/track2.mp3": "S2",
		"/temp0.mp3": "X0", "/temp1.mp3": "X1",
	})
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = hs.Client()
	})
	ctx := context.Background()
	source, temp := playNextQueue(hs.URL, 2, 2)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	// Let the source's next track land first: a prefetch still in flight
	// when the append or a transition restarts the window is re-requested.
	waitForCacheHit(t, env.p, source[1].URL)
	require.NoError(t, env.p.PlayNext(ctx, temp))
	x0 := waitForCacheHit(t, env.p, temp[0].URL)
	x1 := waitForCacheHit(t, env.p, temp[1].URL)
	require.Equal(t, int64(1), hs.hitsFor("/temp0.mp3"), "append-time prefetch only")
	require.Equal(t, int64(1), hs.hitsFor("/temp1.mp3"), "append-time prefetch only")

	// The source track's natural end starts the run from the cache. The
	// LoadedCount gate pins the wait to the new file actually loading: the
	// ended track's Playing flag stays up while the transition is in flight.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "temp0 playing", func(s State) bool {
		return s.PlayNextActive && s.PlayNextPos == 0 && s.Playing && !s.Loading &&
			env.mpv.LoadedCount() == 2
	})
	loads := env.mpv.LoadFiles()
	require.GreaterOrEqual(t, len(loads), 2)
	assert.Equal(t, x0, loads[1], "run start must load the cached temp file")

	// The run advances through its cached tracks.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "temp1 playing", func(s State) bool {
		return s.PlayNextActive && s.PlayNextPos == 1 && s.Playing && !s.Loading &&
			env.mpv.LoadedCount() == 3
	})
	loads = env.mpv.LoadFiles()
	require.GreaterOrEqual(t, len(loads), 3)
	assert.Equal(t, x1, loads[2], "run advance must load the cached temp file")

	// Drain: the source resumes at its preserved cursor, also from cache.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "source resumed", func(s State) bool {
		return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading &&
			env.mpv.LoadedCount() == 4
	})
	s1 := env.p.cache.path(cacheKey(source[1].URL))
	loads = env.mpv.LoadFiles()
	require.GreaterOrEqual(t, len(loads), 4)
	assert.Equal(t, s1, loads[3], "drain must resume the source from its cached file")
	assert.Equal(t, int64(1), hs.hitsFor("/temp0.mp3"), "no re-download at play time")
	assert.Equal(t, int64(1), hs.hitsFor("/temp1.mp3"), "no re-download at play time")
	assert.Equal(t, int64(1), hs.hitsFor("/track1.mp3"), "no re-download at drain time")
}

// TestPlayNextPrefetchWindowFollowsEffectiveOrderThroughDrain: the bounded
// two-track window tracks the effective play order across the whole run —
// an armed run pins it on its pending tracks; an active run covers the run's
// successors first, then the source from its resume cursor; after the drain
// the source's window resumes and keeps extending on source transitions.
func TestPlayNextPrefetchWindowFollowsEffectiveOrderThroughDrain(t *testing.T) {
	bodies := map[string]string{}
	for i := 1; i <= 8; i++ {
		bodies[fmt.Sprintf("/track%d.mp3", i)] = fmt.Sprintf("S%d", i)
	}
	bodies["/temp0.mp3"] = "X0"
	bodies["/temp1.mp3"] = "X1"
	hs := newHitServer(t, bodies)
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = hs.Client()
	})
	ctx := context.Background()
	source := sampleQueue(hs.URL, 9) // t0 plays; t7/t8 stay beyond every window
	_, temp := playNextQueue(hs.URL, 0, 2)
	uncached := func(paths ...string) int64 {
		var total int64
		for _, p := range paths {
			total += hs.hitsFor(p)
		}
		return total
	}
	far := []string{"/track5.mp3", "/track6.mp3", "/track7.mp3", "/track8.mp3"}

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	waitForCacheHit(t, env.p, source[1].URL)
	waitForCacheHit(t, env.p, source[2].URL)
	assert.Zero(t, uncached(far...), "window covers only the next two source tracks")

	// The armed run pins the window on its pending tracks.
	require.NoError(t, env.p.PlayNext(ctx, temp))
	waitForCacheHit(t, env.p, temp[0].URL)
	waitForCacheHit(t, env.p, temp[1].URL)
	assert.Zero(t, uncached("/track3.mp3", "/track4.mp3"),
		"the armed run outranks the source")
	assert.Zero(t, uncached(far...))

	// While the run is active the window covers the source from its resume
	// cursor (Index moved to 1 when the run started): tracks 3 and 4 are the
	// next two uncached, still bounded. The LoadedCount gate pins the wait
	// to the new file actually loading: the ended track's Playing flag stays
	// up while a transition is in flight.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "temp0 playing", func(s State) bool {
		return s.PlayNextActive && s.PlayNextPos == 0 && s.Playing && !s.Loading &&
			env.mpv.LoadedCount() == 2
	})
	waitForCacheHit(t, env.p, source[3].URL)
	waitForCacheHit(t, env.p, source[4].URL)
	assert.Zero(t, uncached("/track5.mp3", "/track6.mp3", "/track7.mp3", "/track8.mp3"),
		"the window stays bounded while the run holds it")

	// The next run advance frees both slots for the source tail.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "temp1 playing", func(s State) bool {
		return s.PlayNextActive && s.PlayNextPos == 1 && s.Playing && !s.Loading &&
			env.mpv.LoadedCount() == 3
	})
	waitForCacheHit(t, env.p, source[5].URL)
	waitForCacheHit(t, env.p, source[6].URL)
	assert.Zero(t, uncached("/track7.mp3", "/track8.mp3"))

	// Drain: the source resumes at its preserved cursor, from cache. The
	// drain's own prefetch restart is the first window that reaches tracks 7
	// and 8 — every run-held window kept them out of reach — and it pulls
	// both with its two slots.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "source resumed", func(s State) bool {
		return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading &&
			env.mpv.LoadedCount() == 4
	})
	waitForCacheHit(t, env.p, source[7].URL)
	waitForCacheHit(t, env.p, source[8].URL)
	assert.Equal(t, int64(1), hs.hitsFor("/track7.mp3"),
		"the source's window resumes at the drain, reaching the tracks the run held back")
	assert.Equal(t, int64(1), hs.hitsFor("/track8.mp3"))

	// Post-drain source transitions keep the window rolling, and every
	// load still comes from the cache.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "advanced to track 2", func(s State) bool {
		return !s.PlayNextActive && s.Index == 2 && s.Playing && !s.Loading &&
			env.mpv.LoadedCount() == 5
	})
	waitForCacheHit(t, env.p, source[7].URL)
	waitForCacheHit(t, env.p, source[8].URL)
	assert.Equal(t, int64(1), hs.hitsFor("/track7.mp3"),
		"the source's window resumes after the run drains")
	assert.Equal(t, int64(1), hs.hitsFor("/track8.mp3"))

	// Every loadfile after the initial play targeted a cached local file.
	path := func(u string) string { return env.p.cache.path(cacheKey(u)) }
	assert.Equal(t, []string{
		source[0].URL,
		path(temp[0].URL), path(temp[1].URL),
		path(source[1].URL), path(source[2].URL),
	}, env.mpv.LoadFiles(), "transitions must play from the cache, not the network")
	for _, p := range []string{
		"/temp0.mp3", "/temp1.mp3",
		"/track1.mp3", "/track2.mp3", "/track3.mp3", "/track4.mp3", "/track5.mp3", "/track6.mp3",
	} {
		assert.Equal(t, int64(1), hs.hitsFor(p),
			"each prefetched URL must be fetched exactly once: %s", p)
	}
}

// TestPlayNextSnapshotIsACopy: mutating a snapshot's PlayNext must not
// corrupt the engine's run.
func TestPlayNextSnapshotIsACopy(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 2)

	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	st := env.p.Snapshot()
	st.PlayNext[0].ID = "corrupted"
	st.PlayNext[0] = Track{}
	if fresh := env.p.Snapshot(); fresh.PlayNext[0].ID != "x0" {
		t.Errorf("snapshot aliases engine state: %+v", fresh.PlayNext[0])
	}
}

// TestPlayNextAppendsToExistingRun: repeated calls extend the run in order.
func TestPlayNextAppendsToExistingRun(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 2)

	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	if err := env.p.PlayNext(ctx, temp[:1]); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	extra := []Track{{ID: "x-late", Title: "Late", URL: "http://media.invalid/late.mp3", Duration: 180}}
	if err := env.p.PlayNext(ctx, extra); err != nil {
		t.Fatalf("second PlayNext: %v", err)
	}
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "x0", func(s State) bool {
		return s.PlayNextActive && !s.Loading && env.mpv.LoadedCount() == 2
	})
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "late track", func(s State) bool {
		return s.PlayNextActive && s.PlayNextPos == 1 && !s.Loading && env.mpv.LoadedCount() == 3
	})
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "source resumed", func(s State) bool {
		return !s.PlayNextActive && s.Index == 1 && !s.Loading && env.mpv.LoadedCount() == 4
	})
}

// TestPlayNextRejectsEmptyTracks keeps the API strict about no-ops.
func TestPlayNextRejectsEmptyTracks(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.PlayNext(context.Background(), nil); err == nil {
		t.Error("PlayNext(nil): got nil error, want error")
	}
	if err := env.p.PlayNext(context.Background(), []Track{}); err == nil {
		t.Error("PlayNext([]): got nil error, want error")
	}
	if st := env.p.Snapshot(); len(st.PlayNext) != 0 || st.PlayNextPos != -1 {
		t.Errorf("rejected calls created a run: %+v pos=%d", st.PlayNext, st.PlayNextPos)
	}
}

// TestPlayNextConcurrentEnqueueRace hammers PlayNext alongside playback to
// give the race detector a workout on the published run state.
func TestPlayNextConcurrentEnqueueRace(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://127.0.0.1:1", 4, 2) // prefetch fails fast; harmless
	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_ = env.p.PlayNext(ctx, temp)
			_ = env.p.Next(ctx)
			env.mpv.TimePos(float64(i % 100))
			if i%3 == 0 {
				env.mpv.EndFile("eof")
			}
			time.Sleep(time.Millisecond)
		}
	})
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			case _, ok := <-env.p.Updates():
				if !ok {
					return
				}
				_ = env.p.Snapshot().HasNext()
			}
		}
	})
	time.Sleep(300 * time.Millisecond)
	close(stop)
	wg.Wait()
	if err := env.p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestStateHelperPredicates locks in the State helper contract for UI
// consumers across the states the player can publish.
func TestStateHelperPredicates(t *testing.T) {
	src := []Track{{ID: "t0", URL: "http://m/0"}, {ID: "t1", URL: "http://m/1"}}
	run := []Track{{ID: "x0", URL: "http://m/x0"}, {ID: "x1", URL: "http://m/x1"}}

	t.Run("fresh player has nothing current", func(t *testing.T) {
		var s State
		if _, _, ok := s.Current(); ok {
			t.Error("Current ok on zero state")
		}
		if s.HasNext() {
			t.Error("HasNext on zero state")
		}
	})
	t.Run("playing source track", func(t *testing.T) {
		s := State{Queue: src, Index: 0, Playing: true}
		cur, temp, ok := s.Current()
		if !ok || temp || cur.ID != "t0" {
			t.Errorf("Current = %+v temp=%v ok=%v", cur, temp, ok)
		}
		if !s.HasNext() {
			t.Error("HasNext = false with a source successor")
		}
	})
	t.Run("stopped with retained queue has no current", func(t *testing.T) {
		s := State{Queue: src, Index: 0}
		if _, _, ok := s.Current(); ok {
			t.Error("Current ok while stopped")
		}
		if !s.HasNext() {
			t.Error("HasNext = false while stopped with source left")
		}
	})
	t.Run("temp track current", func(t *testing.T) {
		s := State{Queue: src, Index: 1, Playing: true, PlayNext: run, PlayNextPos: 0, PlayNextActive: true}
		cur, temp, ok := s.Current()
		if !ok || !temp || cur.ID != "x0" {
			t.Errorf("Current = %+v temp=%v ok=%v", cur, temp, ok)
		}
		if _, temp := s.PlayNextCurrent(); !temp {
			t.Error("PlayNextCurrent = false while temp current")
		}
		pending := s.PlayNextPending()
		if len(pending) != 1 || pending[0].ID != "x1" {
			t.Errorf("PlayNextPending = %+v, want [x1]", pending)
		}
		if !s.HasNext() {
			t.Error("HasNext = false with run successor")
		}
	})
	t.Run("temp current at last temp: drain target", func(t *testing.T) {
		s := State{Queue: src, Index: 1, Playing: true, PlayNext: run, PlayNextPos: 1, PlayNextActive: true}
		pending := s.PlayNextPending()
		if len(pending) != 0 {
			t.Errorf("PlayNextPending = %+v, want none", pending)
		}
		if !s.HasNext() {
			t.Error("HasNext = false: drain can still resume the source")
		}
		s.Index = len(src) // run entered at the source's end
		if s.HasNext() {
			t.Error("HasNext = true with nothing left anywhere")
		}
	})
	t.Run("run armed but source loaded", func(t *testing.T) {
		s := State{Queue: src, Index: 0, Playing: true, PlayNext: run, PlayNextPos: 0}
		if _, temp := s.PlayNextCurrent(); temp {
			t.Error("PlayNextCurrent true while the source track is loaded")
		}
		if pending := s.PlayNextPending(); len(pending) != 2 {
			t.Errorf("PlayNextPending = %+v, want the whole run", pending)
		}
	})
	t.Run("run stopped mid-track: interrupted track still pending", func(t *testing.T) {
		s := State{Queue: src, Index: 1, PlayNext: run, PlayNextPos: 0, PlayNextActive: true}
		if _, temp := s.PlayNextCurrent(); temp {
			t.Error("PlayNextCurrent true while stopped")
		}
		pending := s.PlayNextPending()
		if len(pending) != 2 || pending[0].ID != "x0" {
			t.Errorf("PlayNextPending = %+v, want [x0 x1]", pending)
		}
	})
	t.Run("cursor out of range is safe", func(t *testing.T) {
		s := State{Queue: src, Index: 5, Playing: true}
		if _, _, ok := s.Current(); ok {
			t.Error("Current ok with out-of-range index")
		}
	})
}

// TestPlayNextLoadFailureSurfacesError: a temp track that fails to load
// surfaces the sanitized error like any other load. Mirroring source-queue
// behaviour, the failed load does not bump PlaySeq, while the cursor it was
// advancing stays where the attempt left it, so a retry resumes the run.
func TestPlayNextLoadFailureSurfacesError(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 2)

	if err := env.p.Play(ctx, source, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	if err := env.p.PlayNext(ctx, temp); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "temp x0 playing", func(s State) bool {
		return s.PlaySeq == 2 && s.PlayNextActive && s.PlayNextPos == 0 && !s.Loading
	})

	env.mpv.mu.Lock()
	env.mpv.failLoadfile = "cannot open"
	env.mpv.mu.Unlock()
	if err := env.p.Next(ctx); err == nil {
		t.Fatal("Next with failing loadfile: got nil error, want error")
	}
	st := waitFor(t, env.p, "failure surfaced", func(s State) bool { return s.Error != "" })
	if st.PlaySeq != 2 {
		t.Errorf("PlaySeq = %d, want 2 (failed load must not bump)", st.PlaySeq)
	}
	if st.PlayNextPos != 1 {
		t.Errorf("PlayNextPos = %d, want 1 (cursor advanced with the attempt)", st.PlayNextPos)
	}
	if st.Loading {
		t.Error("Loading still true after failed load")
	}

	// Recovering: the run continues past the failed track.
	env.mpv.mu.Lock()
	env.mpv.failLoadfile = ""
	env.mpv.mu.Unlock()
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next after failure cleared: %v", err)
	}
	waitFor(t, env.p, "drained into source", func(s State) bool {
		return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading && s.Error == ""
	})
}
