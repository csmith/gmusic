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

func trackIDs(tracks []Track) []string {
	ids := make([]string, len(tracks))
	for i, t := range tracks {
		ids[i] = t.ID
	}
	return ids
}

func assertCurrent(t *testing.T, st State, wantID string, wantTemp bool) {
	t.Helper()
	cur, temp, ok := st.Current()
	assert.True(t, ok, "Current ok")
	assert.Equal(t, wantTemp, temp, "Current temp")
	assert.Equal(t, wantID, cur.ID, "Current track")
}

func assertRunCleared(t *testing.T, st State) {
	t.Helper()
	assert.False(t, st.PlayNextActive, "run still active")
	assert.Empty(t, st.PlayNext, "run still holds tracks")
	assert.Equal(t, -1, st.PlayNextPos, "run cursor not reset")
}

func TestPlayNextRunsBeforeSourceResumes(t *testing.T) {
	// Natural end-of-file plays an armed run first, in order, leaving the
	// source queue and cursor untouched; the drain resumes at that cursor.
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 2)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })

	require.NoError(t, env.p.PlayNext(ctx, temp))
	st := env.p.Snapshot()
	assert.True(t, st.HasNext(), "HasNext with a pending run")
	assert.Equal(t, []string{"x0", "x1"}, trackIDs(st.PlayNextPending()))
	_, tempNow := st.PlayNextCurrent()
	assert.False(t, tempNow, "PlayNextCurrent while a source track is loaded")
	assertCurrent(t, st, "t0", false)

	// The interrupted source track ends: the run starts without touching
	// the source queue or the cursor.
	env.mpv.EndFile("eof")
	st = waitFor(
		t,
		env.p,
		"temp track playing",
		func(s State) bool { return s.PlaySeq == 2 && s.PlayNextActive && !s.Loading && s.Playing },
	)
	assert.Equal(t, 1, st.Index, "source cursor preserved during run")
	require.Len(t, st.Queue, 3, "Queue mutated by run")
	assert.Equal(t, "t0", st.Queue[0].ID, "Queue mutated by run")
	assertCurrent(t, st, "x0", true)
	assert.Equal(t, []string{"x1"}, trackIDs(st.PlayNextPending()))

	env.mpv.EndFile("eof")
	st = waitFor(
		t,
		env.p,
		"second temp track",
		func(s State) bool { return s.PlaySeq == 3 && s.PlayNextPos == 1 && !s.Loading },
	)
	assert.Equal(t, 1, st.Index, "Index during run")

	// The run drains into the source at the cursor.
	env.mpv.EndFile("eof")
	st = waitFor(
		t,
		env.p,
		"source resumed",
		func(s State) bool { return s.PlaySeq == 4 && !s.PlayNextActive && !s.Loading && s.Playing },
	)
	assert.Equal(t, 1, st.Index, "Index after drain")
	assert.Equal(t, -1, st.PlayNextPos, "run cursor not cleared after drain")
	assert.Empty(t, st.PlayNext, "run not cleared after drain")
	assert.Equal(t, []string{source[0].URL, temp[0].URL, temp[1].URL, source[1].URL}, env.mpv.LoadFiles())

	// After the run, normal queue behaviour continues.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "advanced to t2", func(s State) bool { return s.PlaySeq == 5 && s.Index == 2 && s.Playing })
}

func TestPlayNextNextStartsRunImmediately(t *testing.T) {
	// Next starts the run at once and moves the cursor past the skipped
	// track, so the drain resumes after it.
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 1)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	require.NoError(t, env.p.Next(ctx))
	waitFor(t, env.p, "track 1", func(s State) bool { return s.Index == 1 && s.Playing && !s.Loading })

	require.NoError(t, env.p.PlayNext(ctx, temp))
	require.NoError(t, env.p.Next(ctx), "Next into run")
	st := waitFor(
		t,
		env.p,
		"temp playing",
		func(s State) bool { return s.PlaySeq == 3 && s.PlayNextActive && !s.Loading },
	)
	assert.Equal(t, 2, st.Index, "skipped track must not be resumed")
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"drained into source",
		func(s State) bool { return s.PlaySeq == 4 && !s.PlayNextActive && s.Index == 2 },
	)
	assert.Equal(t, []string{source[0].URL, source[1].URL, temp[0].URL, source[2].URL}, env.mpv.LoadFiles())
}

func TestPlayNextNextAtLastTempDrainsIntoSource(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 2)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, env.p.PlayNext(ctx, temp))
	require.NoError(t, env.p.Next(ctx)) // skip t0 into the run
	waitFor(t, env.p, "temp x0", func(s State) bool { return s.PlayNextActive && !s.Loading })
	require.NoError(t, env.p.Next(ctx)) // within the run
	waitFor(t, env.p, "temp x1", func(s State) bool { return s.PlayNextPos == 1 && !s.Loading })
	require.NoError(t, env.p.Next(ctx), "Next at last temp") // past the run: source resumes
	st := waitFor(
		t,
		env.p,
		"source resumed by Next",
		func(s State) bool { return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading },
	)
	assert.Empty(t, st.PlayNext, "run not consumed")
	assert.Equal(t, -1, st.PlayNextPos, "run not consumed")
}

func TestPlayNextAtEndOfSourceDrainsToIdle(t *testing.T) {
	// A run entered from the last source track leaves the cursor one past
	// the end (Index == len(Queue)); the drain then idles like end-of-queue.
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 2)

	require.NoError(t, env.p.Play(ctx, source, 1))
	waitFor(t, env.p, "playing last source track", func(s State) bool { return s.Index == 1 && s.Playing })

	require.NoError(t, env.p.PlayNext(ctx, temp))
	env.mpv.EndFile("eof")
	st := waitFor(
		t,
		env.p,
		"temp playing at end",
		func(s State) bool { return s.PlaySeq == 2 && s.PlayNextActive && !s.Loading },
	)
	assert.Equal(t, len(source), st.Index, "cursor one past the end")

	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"second temp",
		func(s State) bool { return s.PlaySeq == 3 && s.PlayNextPos == 1 && !s.Loading },
	)
	env.mpv.EndFile("eof")
	st = waitFor(t, env.p, "drained to idle", func(s State) bool { return !s.Playing && !s.Loading })
	assert.Equal(t, len(source), st.Index, "Index after idle drain")
	assert.False(t, st.PlayNextActive, "run still active at idle drain")
	assert.Empty(t, st.PlayNext, "run not cleared at idle drain")
	assert.Len(t, env.mpv.LoadFiles(), 3, "source plays once, run twice, no replay")
}

func TestPlayNextDrainedIdleNextIsNoop(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 1, 1)
	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, env.p.PlayNext(ctx, temp))
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"temp playing",
		func(s State) bool { return s.PlayNextActive && !s.Loading && env.mpv.LoadedCount() == 2 },
	)
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "idle", func(s State) bool { return !s.Playing && !s.Loading })

	loads := len(env.mpv.LoadFiles())
	require.NoError(t, env.p.Next(ctx), "Next after everything ended")
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, env.mpv.LoadFiles(), loads, "Next after idle loaded another file")
}

func TestNextAtLastTempWithExhaustedSourceStopsIntoIdle(t *testing.T) {
	// Regression: skipping the last temp track with the source exhausted used
	// to consume the run without telling mpv, so the audio kept playing. Next
	// must really stop playback and settle into idle.
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 1)

	require.NoError(t, env.p.Play(ctx, source, 1)) // last source track
	waitFor(t, env.p, "playing last source track", func(s State) bool { return s.Index == 1 && s.Playing })
	require.NoError(t, env.p.PlayNext(ctx, temp))
	env.mpv.EndFile("eof") // s1 ends → the run starts, cursor rests one past the end
	st := waitFor(
		t,
		env.p,
		"temp playing at end of source",
		func(s State) bool { return s.PlaySeq == 2 && s.PlayNextActive && s.Playing && !s.Loading },
	)
	assert.Equal(t, len(source), st.Index, "cursor one past the end")

	loads, stops := len(env.mpv.LoadFiles()), env.mpv.StopCount()
	require.NoError(t, env.p.Next(ctx), "Next at last temp with exhausted source")
	// The loaded playback really stopped: exactly one stop went out and no
	// new file was loaded.
	assert.Equal(t, stops+1, env.mpv.StopCount(), "Next left mpv playing")
	assert.Len(t, env.mpv.LoadFiles(), loads, "loadfile count changed on skip-to-idle")

	// The state is fully idle: Playing false, no current-track metadata.
	st = waitFor(
		t,
		env.p,
		"idle after last temp skipped",
		func(s State) bool { return !s.Playing && !s.Loading && !s.Paused && s.Position == 0 && s.Duration == 0 },
	)
	assertRunCleared(t, st)
	_, _, ok := st.Current()
	assert.False(t, ok, "Current still reports %+v while idle", st.Queue)

	// Stale end-files from the stopped playback (the stop's own end-file
	// plus a late duplicate eof) must not disturb the idle state.
	env.mpv.EndFile("eof")
	env.mpv.EndFile("stop")
	time.Sleep(50 * time.Millisecond)
	st = env.p.Snapshot()
	assert.False(t, st.Playing, "stale end-files restarted playback")
	assert.False(t, st.Loading, "stale end-files started a load")
	assert.Empty(t, st.Error, "stale end-files set an error")
	assert.Zero(t, st.Position, "stale end-files moved the position")
	_, _, ok = st.Current()
	assert.False(t, ok, "Current resurrected by stale end-files")

	// A further Next stays a no-op: nothing left anywhere.
	loads, stops = len(env.mpv.LoadFiles()), env.mpv.StopCount()
	require.NoError(t, env.p.Next(ctx), "Next once idle")
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, env.mpv.LoadFiles(), loads, "Next once idle loaded another file")
	assert.Equal(t, stops, env.mpv.StopCount(), "Next once idle sent stop commands")
}

func TestNextAtLastTempWithNoSourceStopsIntoIdle(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	_, temp := playNextQueue("http://media.invalid", 0, 1)

	require.NoError(t, env.p.PlayNext(ctx, temp), "PlayNext with no source queue")
	require.NoError(t, env.p.Next(ctx), "Next to start run")
	waitFor(
		t,
		env.p,
		"temp playing without source",
		func(s State) bool { return s.PlayNextActive && s.Playing && !s.Loading },
	)

	loads, stops := len(env.mpv.LoadFiles()), env.mpv.StopCount()
	require.NoError(t, env.p.Next(ctx), "Next at last temp without source")
	assert.Equal(t, stops+1, env.mpv.StopCount(), "Next left mpv playing")
	assert.Len(t, env.mpv.LoadFiles(), loads, "loadfile count changed on skip-to-idle")
	st := waitFor(
		t,
		env.p,
		"idle after last temp without source",
		func(s State) bool { return !s.Playing && !s.Loading && !s.Paused },
	)
	assertRunCleared(t, st)
	_, tempNow, ok := st.Current()
	assert.False(t, ok, "Current still reports a track while idle")
	assert.False(t, tempNow, "Current still reports a temp track while idle")
}

func TestPreviousWalksBackThroughRun(t *testing.T) {
	// Previous steps back through the temp tracks, then to the displaced
	// source track; the run resumes when that track ends again.
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 3)

	require.NoError(t, env.p.Play(ctx, source, 1))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Index == 1 && s.Playing })
	require.NoError(t, env.p.PlayNext(ctx, temp))
	env.mpv.EndFile("eof") // s1 ends → x0
	waitFor(
		t,
		env.p,
		"x0",
		func(s State) bool {
			return s.PlayNextActive && s.PlayNextPos == 0 && !s.Loading && env.mpv.LoadedCount() == 2
		},
	)
	env.mpv.EndFile("eof") // x0 ends → x1
	waitFor(
		t,
		env.p,
		"x1",
		func(s State) bool { return s.PlayNextPos == 1 && !s.Loading && env.mpv.LoadedCount() == 3 },
	)

	// Previous inside the run: back to x0.
	require.NoError(t, env.p.Previous(ctx))
	st := waitFor(
		t,
		env.p,
		"back to x0",
		func(s State) bool { return s.PlayNextPos == 0 && s.PlayNextActive && !s.Loading },
	)
	assert.Equal(t, 2, st.Index, "cursor untouched inside the run")

	// Previous at the run's start: back to the displaced source track; the
	// run stays armed.
	require.NoError(t, env.p.Previous(ctx), "Previous at run start")
	st = waitFor(
		t,
		env.p,
		"back to source s1",
		func(s State) bool {
			return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading && env.mpv.LoadedCount() == 5
		},
	)
	assertCurrent(t, st, "t1", false)
	pending := st.PlayNextPending()
	require.Len(t, pending, 3, "run not re-armed at start after Previous")
	assert.Equal(t, "x0", pending[0].ID, "run not re-armed at start after Previous")

	// When that source track ends again, the run resumes from its start.
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"run resumed at x0",
		func(s State) bool {
			return s.PlayNextActive && s.PlayNextPos == 0 && !s.Loading && env.mpv.LoadedCount() == 6
		},
	)
	assert.Equal(
		t,
		[]string{source[1].URL, temp[0].URL, temp[1].URL, temp[0].URL, source[1].URL, temp[0].URL},
		env.mpv.LoadFiles(),
	)
}

func TestPreviousAtRunStartWithNoEarlierSourceRestartsTemp(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	_, temp := playNextQueue("http://media.invalid", 0, 2)

	// A run armed with no source at all: Next starts it.
	require.NoError(t, env.p.PlayNext(ctx, temp), "PlayNext with no source queue")
	require.NoError(t, env.p.Next(ctx), "Next to start run")
	assertCurrent(
		t,
		waitFor(
			t,
			env.p,
			"temp playing without source",
			func(s State) bool { return s.PlayNextActive && !s.Loading && s.Playing },
		),
		"x0",
		true,
	)

	// Previous at the run start with nothing before it restarts the track.
	require.NoError(t, env.p.Previous(ctx), "Previous at run start without source")
	waitFor(
		t,
		env.p,
		"x0 restarted",
		func(s State) bool { return s.PlayNextActive && s.PlayNextPos == 0 && env.mpv.LoadedCount() == 2 },
	)
	assert.Equal(t, []string{temp[0].URL, temp[0].URL}, env.mpv.LoadFiles())
}

func TestPlayNextThenDrainWithoutSourceIdles(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	_, temp := playNextQueue("http://media.invalid", 0, 2)

	require.NoError(t, env.p.PlayNext(ctx, temp))
	require.NoError(t, env.p.Next(ctx))
	waitFor(
		t,
		env.p,
		"x0",
		func(s State) bool { return s.PlayNextActive && !s.Loading && env.mpv.LoadedCount() == 1 },
	)
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"x1",
		func(s State) bool { return s.PlayNextPos == 1 && !s.Loading && env.mpv.LoadedCount() == 2 },
	)
	env.mpv.EndFile("eof")
	st := waitFor(t, env.p, "idle after run without source", func(s State) bool { return !s.Playing && !s.Loading })
	assert.False(t, st.PlayNextActive, "run still active")
	assert.Empty(t, st.PlayNext, "run not cleared")
}

func TestPlayAndCueReplaceRun(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 3, 1)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, env.p.PlayNext(ctx, temp))
	require.NoError(t, env.p.Play(ctx, source, 2), "Play replacement")
	st := waitFor(
		t,
		env.p,
		"replacement playing",
		func(s State) bool { return s.Index == 2 && s.Playing && !s.Loading },
	)
	assertRunCleared(t, st)

	require.NoError(t, env.p.PlayNext(ctx, temp))
	require.NoError(t, env.p.Cue(ctx, source, 1, 30))
	st = waitFor(
		t,
		env.p,
		"cued",
		func(s State) bool { return s.Paused && !s.Loading && env.mpv.LoadedCount() == 3 },
	)
	assertRunCleared(t, st)
	// The run is gone: EOF of the cued track (after resume) must advance in
	// the source, not into a stale temp track.
	require.NoError(t, env.p.SetPaused(ctx, false), "resume")
	waitFor(
		t,
		env.p,
		"resumed",
		func(s State) bool { return s.Playing && !s.Paused && !s.Loading && env.mpv.LoadedCount() == 3 },
	)
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "advanced within source", func(s State) bool { return s.Index == 2 && !s.PlayNextActive })
}

func TestStopKeepsRun(t *testing.T) {
	// Stop keeps the run and its cursor on the interrupted temp track, which
	// PlayNextPending still lists, so Next restarts it instead of skipping on.
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 3)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, env.p.PlayNext(ctx, temp))
	env.mpv.EndFile("eof") // s0 ends → x0
	waitFor(t, env.p, "x0", func(s State) bool { return s.PlaySeq == 2 && s.PlayNextActive && !s.Loading })
	env.mpv.EndFile("eof") // x0 ends → x1
	waitFor(
		t,
		env.p,
		"x1",
		func(s State) bool { return s.PlayNextPos == 1 && !s.Loading && env.mpv.LoadedCount() == 3 },
	)

	require.NoError(t, env.p.Stop(ctx))
	st := waitFor(t, env.p, "stopped", func(s State) bool { return !s.Playing && !s.Loading })
	assert.Len(t, st.PlayNext, 3, "Stop disturbed the run")
	assert.Equal(t, 1, st.PlayNextPos, "Stop disturbed the run cursor")
	// Nothing is loaded, so nothing is "current" — but the run survives.
	_, tempNow := st.PlayNextCurrent()
	assert.False(t, tempNow, "PlayNextCurrent while stopped")
	// The interrupted track is still to come.
	assert.Equal(t, []string{"x1", "x2"}, trackIDs(st.PlayNextPending()), "pending after stop")

	// Next restarts the interrupted track, exactly as the pending list
	// (still starting at x1) promises: no successor is skipped over.
	loads := len(env.mpv.LoadFiles())
	require.NoError(t, env.p.Next(ctx), "Next after stop")
	st = waitFor(
		t,
		env.p,
		"interrupted x1 restarted",
		func(s State) bool {
			return s.PlayNextPos == 1 && s.Playing && !s.Loading && env.mpv.LoadedCount() == loads+1
		},
	)
	assert.Equal(t, []string{"x2"}, trackIDs(st.PlayNextPending()), "pending after restart")
	got := env.mpv.LoadFiles()
	assert.Equal(t, temp[1].URL, got[len(got)-1], "Next after stop must load the interrupted track")

	// The run continues normally from the restart: x2, then the source at
	// the preserved cursor.
	env.mpv.EndFile("eof") // x1 ends → x2
	waitFor(
		t,
		env.p,
		"x2",
		func(s State) bool { return s.PlayNextPos == 2 && !s.Loading && env.mpv.LoadedCount() == loads+2 },
	)
	env.mpv.EndFile("eof") // x2 ends → source resumes
	st = waitFor(
		t,
		env.p,
		"source resumed after restarted run",
		func(s State) bool {
			return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading && env.mpv.LoadedCount() == loads+3
		},
	)
	assert.Empty(t, st.PlayNext, "run not consumed after drain")
	assert.Equal(t, -1, st.PlayNextPos, "run not consumed after drain")
}

func TestPlayNextArmedWhileIdleStartsOnNext(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 1)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"t1",
		func(s State) bool { return s.Index == 1 && !s.Loading && env.mpv.LoadedCount() == 2 },
	)
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "idle at end of queue", func(s State) bool { return !s.Playing && !s.Loading })

	require.NoError(t, env.p.PlayNext(ctx, temp), "PlayNext while idle")
	st := env.p.Snapshot()
	require.False(t, st.Playing, "enqueuing must not start playback")
	require.False(t, st.PlayNextActive, "enqueuing must not start the run")
	assert.True(t, st.HasNext(), "HasNext with an armed run while idle")
	require.NoError(t, env.p.Next(ctx), "Next to start armed run")
	waitFor(
		t,
		env.p,
		"temp playing from idle",
		func(s State) bool { return s.PlayNextActive && s.Playing && !s.Loading && env.mpv.LoadedCount() == 3 },
	)
}

func TestPlayNextPrefetchFollowsRun(t *testing.T) {
	hs := newHitServer(
		t,
		map[string]string{"/temp0.mp3": "AAAACONTENT", "/temp1.mp3": "BBBBCONTENT"},
	)
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = hs.Client()
		},
	)
	ctx := context.Background()
	source, temp := playNextQueue(hs.URL, 2, 2)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, env.p.PlayNext(ctx, temp))
	waitForCacheHit(t, env.p, temp[0].URL) // the run is prefetched, ahead of the source
	waitForCacheHit(t, env.p, temp[1].URL)
}

func TestPlayNextArmedRunPrefetchPrioritizesRunOverSource(t *testing.T) {
	// Appended temp tracks download at once. The two-track prefetch window
	// goes to uncached run tracks first; the source refills it afterwards.
	hs := newHitServer(
		t,
		map[string]string{
			"/track1.mp3": "S1", "/track2.mp3": "S2", "/track3.mp3": "S3",
			"/temp0.mp3": "X0", "/temp1.mp3": "X1", "/temp2.mp3": "X2",
		},
	)
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = hs.Client()
		},
	)
	ctx := context.Background()
	source := sampleQueue(hs.URL, 4)
	_, temp := playNextQueue(hs.URL, 0, 3)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	waitForCacheHit(t, env.p, source[1].URL)
	waitForCacheHit(t, env.p, source[2].URL)
	assert.Zero(t, hs.hitsFor("/track3.mp3"), "the window is the next two tracks; track3 must not download")

	// Arming a run with two uncached tracks consumes the whole window: both
	// download immediately on append and outrank the source.
	require.NoError(t, env.p.PlayNext(ctx, temp[:2]))
	waitForCacheHit(t, env.p, temp[0].URL)
	waitForCacheHit(t, env.p, temp[1].URL)
	assert.Zero(t, hs.hitsFor("/track3.mp3"), "the run's pending tracks outrank the source in the bounded window")

	// With the run's earlier tracks cached, appending one more track
	// restarts the window: the new run track and the source's next track
	// share the two download slots.
	require.NoError(t, env.p.PlayNext(ctx, temp[2:]))
	waitForCacheHit(t, env.p, temp[2].URL)
	waitForCacheHit(t, env.p, source[3].URL)
	assert.Equal(t, int64(1), hs.hitsFor("/track3.mp3"), "the source's window refills once the run's tracks are cached")
}

func TestPlayNextTempTracksPlayFromCachedFiles(t *testing.T) {
	// Prefetched temp tracks play from the local cache, as does the source
	// after the drain. No track is ever downloaded twice.
	hs := newHitServer(
		t,
		map[string]string{
			"/track1.mp3": "S1", "/track2.mp3": "S2",
			"/temp0.mp3": "X0", "/temp1.mp3": "X1",
		},
	)
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = hs.Client()
		},
	)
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
	waitFor(
		t,
		env.p,
		"temp0 playing",
		func(s State) bool {
			return s.PlayNextActive && s.PlayNextPos == 0 && s.Playing && !s.Loading &&
				env.mpv.LoadedCount() == 2
		},
	)
	loads := env.mpv.LoadFiles()
	require.GreaterOrEqual(t, len(loads), 2)
	assert.Equal(t, x0, loads[1], "run start must load the cached temp file")

	// The run advances through its cached tracks.
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"temp1 playing",
		func(s State) bool {
			return s.PlayNextActive && s.PlayNextPos == 1 && s.Playing && !s.Loading &&
				env.mpv.LoadedCount() == 3
		},
	)
	loads = env.mpv.LoadFiles()
	require.GreaterOrEqual(t, len(loads), 3)
	assert.Equal(t, x1, loads[2], "run advance must load the cached temp file")

	// Drain: the source resumes at its preserved cursor, also from cache.
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"source resumed",
		func(s State) bool {
			return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading &&
				env.mpv.LoadedCount() == 4
		},
	)
	s1 := env.p.cache.path(cacheKey(source[1].URL))
	loads = env.mpv.LoadFiles()
	require.GreaterOrEqual(t, len(loads), 4)
	assert.Equal(t, s1, loads[3], "drain must resume the source from its cached file")
	assert.Equal(t, int64(1), hs.hitsFor("/temp0.mp3"), "no re-download at play time")
	assert.Equal(t, int64(1), hs.hitsFor("/temp1.mp3"), "no re-download at play time")
	assert.Equal(t, int64(1), hs.hitsFor("/track1.mp3"), "no re-download at drain time")
}

func TestPlayNextPrefetchWindowFollowsEffectiveOrderThroughDrain(t *testing.T) {
	// The two-track window follows the effective play order: an armed run
	// holds it, an active run covers the source from its resume cursor, and
	// after the drain the source window keeps rolling.
	bodies := map[string]string{}
	for i := 1; i <= 8; i++ {
		bodies[fmt.Sprintf("/track%d.mp3", i)] = fmt.Sprintf("S%d", i)
	}
	bodies["/temp0.mp3"] = "X0"
	bodies["/temp1.mp3"] = "X1"
	hs := newHitServer(t, bodies)
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = hs.Client()
		},
	)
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
	assert.Zero(t, uncached("/track3.mp3", "/track4.mp3"), "the armed run outranks the source")
	assert.Zero(t, uncached(far...))

	// While the run is active the window covers the source from its resume
	// cursor (Index moved to 1 when the run started): tracks 3 and 4 are the
	// next two uncached, still bounded. The LoadedCount gate pins the wait
	// to the new file actually loading: the ended track's Playing flag stays
	// up while a transition is in flight.
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"temp0 playing",
		func(s State) bool {
			return s.PlayNextActive && s.PlayNextPos == 0 && s.Playing && !s.Loading &&
				env.mpv.LoadedCount() == 2
		},
	)
	waitForCacheHit(t, env.p, source[3].URL)
	waitForCacheHit(t, env.p, source[4].URL)
	assert.Zero(
		t,
		uncached("/track5.mp3", "/track6.mp3", "/track7.mp3", "/track8.mp3"),
		"the window stays bounded while the run holds it",
	)

	// The next run advance frees both slots for the source tail.
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"temp1 playing",
		func(s State) bool {
			return s.PlayNextActive && s.PlayNextPos == 1 && s.Playing && !s.Loading &&
				env.mpv.LoadedCount() == 3
		},
	)
	waitForCacheHit(t, env.p, source[5].URL)
	waitForCacheHit(t, env.p, source[6].URL)
	assert.Zero(t, uncached("/track7.mp3", "/track8.mp3"))

	// Drain: the source resumes at its preserved cursor, from cache. Every
	// run-held window kept tracks 7 and 8 out of reach, so the drain's own
	// prefetch restart is the first to pull them.
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"source resumed",
		func(s State) bool {
			return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading &&
				env.mpv.LoadedCount() == 4
		},
	)
	waitForCacheHit(t, env.p, source[7].URL)
	waitForCacheHit(t, env.p, source[8].URL)
	assert.Equal(
		t,
		int64(1),
		hs.hitsFor("/track7.mp3"),
		"the source's window resumes at the drain, reaching the tracks the run held back",
	)
	assert.Equal(t, int64(1), hs.hitsFor("/track8.mp3"))

	// Post-drain source transitions keep the window rolling, and every
	// load still comes from the cache.
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"advanced to track 2",
		func(s State) bool {
			return !s.PlayNextActive && s.Index == 2 && s.Playing && !s.Loading &&
				env.mpv.LoadedCount() == 5
		},
	)
	waitForCacheHit(t, env.p, source[7].URL)
	waitForCacheHit(t, env.p, source[8].URL)
	assert.Equal(t, int64(1), hs.hitsFor("/track7.mp3"), "the source's window resumes after the run drains")
	assert.Equal(t, int64(1), hs.hitsFor("/track8.mp3"))

	// Every loadfile after the initial play targeted a cached local file.
	path := func(u string) string { return env.p.cache.path(cacheKey(u)) }
	assert.Equal(
		t,
		[]string{
			source[0].URL,
			path(temp[0].URL), path(temp[1].URL),
			path(source[1].URL), path(source[2].URL),
		},
		env.mpv.LoadFiles(),
		"transitions must play from the cache, not the network",
	)
	for _, p := range []string{
		"/temp0.mp3", "/temp1.mp3",
		"/track1.mp3", "/track2.mp3", "/track3.mp3", "/track4.mp3", "/track5.mp3", "/track6.mp3",
	} {
		assert.Equal(t, int64(1), hs.hitsFor(p), "each prefetched URL must be fetched exactly once: %s", p)
	}
}

func TestPlayNextSnapshotIsACopy(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 2)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, env.p.PlayNext(ctx, temp))
	st := env.p.Snapshot()
	st.PlayNext[0].ID = "corrupted"
	st.PlayNext[0] = Track{}
	assert.Equal(t, "x0", env.p.Snapshot().PlayNext[0].ID, "snapshot aliases engine state")
}

func TestPlayNextAppendsToExistingRun(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 2)

	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, env.p.PlayNext(ctx, temp[:1]))
	extra := []Track{{ID: "x-late", Title: "Late", URL: "http://media.invalid/late.mp3", Duration: 180}}
	require.NoError(t, env.p.PlayNext(ctx, extra), "second PlayNext")
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"x0",
		func(s State) bool { return s.PlayNextActive && !s.Loading && env.mpv.LoadedCount() == 2 },
	)
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"late track",
		func(s State) bool {
			return s.PlayNextActive && s.PlayNextPos == 1 && !s.Loading && env.mpv.LoadedCount() == 3
		},
	)
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"source resumed",
		func(s State) bool {
			return !s.PlayNextActive && s.Index == 1 && !s.Loading && env.mpv.LoadedCount() == 4
		},
	)
}

func TestPlayNextRejectsEmptyTracks(t *testing.T) {
	env := newTestPlayer(t, nil)
	require.Error(t, env.p.PlayNext(context.Background(), nil), "PlayNext(nil)")
	require.Error(t, env.p.PlayNext(context.Background(), []Track{}), "PlayNext([])")
	st := env.p.Snapshot()
	assert.Empty(t, st.PlayNext, "rejected calls created a run")
	assert.Equal(t, -1, st.PlayNextPos, "rejected calls moved the run cursor")
}

func TestPlayNextConcurrentEnqueueRace(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://127.0.0.1:1", 4, 2) // prefetch fails fast; harmless
	require.NoError(t, env.p.Play(ctx, source, 0))

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(
		func() {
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
		},
	)
	wg.Go(
		func() {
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
		},
	)
	time.Sleep(300 * time.Millisecond)
	close(stop)
	wg.Wait()
	require.NoError(t, env.p.Close())
}

func TestStateHelperPredicates(t *testing.T) {
	src := []Track{{ID: "t0", URL: "http://m/0"}, {ID: "t1", URL: "http://m/1"}}
	run := []Track{{ID: "x0", URL: "http://m/x0"}, {ID: "x1", URL: "http://m/x1"}}

	t.Run(
		"fresh player has nothing current",
		func(t *testing.T) {
			var s State
			_, _, ok := s.Current()
			assert.False(t, ok, "Current ok on zero state")
			assert.False(t, s.HasNext(), "HasNext on zero state")
		},
	)
	t.Run(
		"playing source track",
		func(t *testing.T) {
			s := State{Queue: src, Index: 0, Playing: true}
			assertCurrent(t, s, "t0", false)
			assert.True(t, s.HasNext(), "HasNext with a source successor")
		},
	)
	t.Run(
		"stopped with retained queue has no current",
		func(t *testing.T) {
			s := State{Queue: src, Index: 0}
			_, _, ok := s.Current()
			assert.False(t, ok, "Current ok while stopped")
			assert.True(t, s.HasNext(), "HasNext while stopped with source left")
		},
	)
	t.Run(
		"temp track current",
		func(t *testing.T) {
			s := State{Queue: src, Index: 1, Playing: true, PlayNext: run, PlayNextPos: 0, PlayNextActive: true}
			assertCurrent(t, s, "x0", true)
			_, temp := s.PlayNextCurrent()
			assert.True(t, temp, "PlayNextCurrent while temp current")
			assert.Equal(t, []string{"x1"}, trackIDs(s.PlayNextPending()))
			assert.True(t, s.HasNext(), "HasNext with run successor")
		},
	)
	t.Run(
		"temp current at last temp: drain target",
		func(t *testing.T) {
			s := State{Queue: src, Index: 1, Playing: true, PlayNext: run, PlayNextPos: 1, PlayNextActive: true}
			assert.Empty(t, s.PlayNextPending())
			assert.True(t, s.HasNext(), "drain can still resume the source")
			s.Index = len(src) // run entered at the source's end
			assert.False(t, s.HasNext(), "HasNext with nothing left anywhere")
		},
	)
	t.Run(
		"run armed but source loaded",
		func(t *testing.T) {
			s := State{Queue: src, Index: 0, Playing: true, PlayNext: run, PlayNextPos: 0}
			_, temp := s.PlayNextCurrent()
			assert.False(t, temp, "PlayNextCurrent while the source track is loaded")
			assert.Len(t, s.PlayNextPending(), 2, "pending must be the whole run")
		},
	)
	t.Run(
		"run stopped mid-track: interrupted track still pending",
		func(t *testing.T) {
			s := State{Queue: src, Index: 1, PlayNext: run, PlayNextPos: 0, PlayNextActive: true}
			_, temp := s.PlayNextCurrent()
			assert.False(t, temp, "PlayNextCurrent while stopped")
			assert.Equal(t, []string{"x0", "x1"}, trackIDs(s.PlayNextPending()))
		},
	)
	t.Run(
		"cursor out of range is safe",
		func(t *testing.T) {
			s := State{Queue: src, Index: 5, Playing: true}
			_, _, ok := s.Current()
			assert.False(t, ok, "Current ok with out-of-range index")
		},
	)
}

func TestPlayNextLoadFailureSurfacesError(t *testing.T) {
	// Like a source load, a failed temp load surfaces the error without
	// bumping PlaySeq. The cursor stays advanced, so a retry resumes the run.
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, temp := playNextQueue("http://media.invalid", 2, 2)

	require.NoError(t, env.p.Play(ctx, source, 0))
	require.NoError(t, env.p.PlayNext(ctx, temp))
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"temp x0 playing",
		func(s State) bool { return s.PlaySeq == 2 && s.PlayNextActive && s.PlayNextPos == 0 && !s.Loading },
	)

	env.mpv.mu.Lock()
	env.mpv.failLoadfile = "cannot open"
	env.mpv.mu.Unlock()
	require.Error(t, env.p.Next(ctx), "Next with failing loadfile")
	st := waitFor(t, env.p, "failure surfaced", func(s State) bool { return s.Error != "" })
	assert.Equal(t, uint64(2), st.PlaySeq, "failed load must not bump")
	assert.Equal(t, 1, st.PlayNextPos, "cursor advanced with the attempt")
	assert.False(t, st.Loading, "Loading still true after failed load")

	// Recovering: the run continues past the failed track.
	env.mpv.mu.Lock()
	env.mpv.failLoadfile = ""
	env.mpv.mu.Unlock()
	require.NoError(t, env.p.Next(ctx), "Next after failure cleared")
	waitFor(
		t,
		env.p,
		"drained into source",
		func(s State) bool {
			return !s.PlayNextActive && s.Index == 1 && s.Playing && !s.Loading && s.Error == ""
		},
	)
}

// runPlayedThrough plays source from its start with run queued, up to the
// source track after the run has drained.
func runPlayedThrough(t *testing.T, env *testEnv, source, run []Track) State {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing && !s.Loading })
	require.NoError(t, env.p.PlayNext(ctx, run))
	for range run {
		seq := env.p.Snapshot().PlaySeq
		env.mpv.EndFile("eof")
		waitFor(t, env.p, "run track", func(s State) bool { return s.PlaySeq == seq+1 && s.Playing && !s.Loading })
	}
	seq := env.p.Snapshot().PlaySeq
	env.mpv.EndFile("eof")
	return waitFor(t, env.p, "source resumed", func(s State) bool { return s.PlaySeq == seq+1 && s.Playing && !s.Loading })
}

func stepPrevious(t *testing.T, env *testEnv) State {
	t.Helper()
	seq := env.p.Snapshot().PlaySeq
	require.NoError(t, env.p.Previous(context.Background()))
	return waitFor(t, env.p, "previous", func(s State) bool { return s.PlaySeq == seq+1 && s.Playing && !s.Loading })
}

func TestPlayedKeepsDrainedRunInPlayOrder(t *testing.T) {
	env := newTestPlayer(t, nil)
	source, run := playNextQueue("http://media.invalid", 3, 2)

	st := runPlayedThrough(t, env, source, run)
	assertRunCleared(t, st)
	assertCurrent(t, st, "t1", false)
	assert.Equal(t, []string{"t0", "x0", "x1"}, trackIDs(st.Played()))

	seq := st.PlaySeq
	env.mpv.EndFile("eof")
	st = waitFor(t, env.p, "t2", func(s State) bool { return s.PlaySeq == seq+1 && !s.Loading })
	assert.Equal(t, []string{"t0", "x0", "x1", "t1"}, trackIDs(st.Played()))
}

func TestPreviousWalksThePlayedList(t *testing.T) {
	env := newTestPlayer(t, nil)
	source, run := playNextQueue("http://media.invalid", 3, 2)
	st := runPlayedThrough(t, env, source, run)

	for len(st.Played()) > 0 {
		played := trackIDs(st.Played())
		st = stepPrevious(t, env)
		cur, _, ok := st.Current()
		require.True(t, ok)
		assert.Equal(t, played[len(played)-1], cur.ID, "Previous goes to the list's last track")
		assert.Equal(t, played[:len(played)-1], trackIDs(st.Played()))
	}
	assertCurrent(t, st, "t0", false)
}

func TestPreviousIntoDrainedRunThenForwardAgain(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, run := playNextQueue("http://media.invalid", 3, 2)
	runPlayedThrough(t, env, source, run)

	st := stepPrevious(t, env)
	assertCurrent(t, st, "x1", true)
	assert.Equal(t, 1, st.Index, "the source still resumes where it was")

	seq := st.PlaySeq
	require.NoError(t, env.p.Next(ctx))
	st = waitFor(t, env.p, "back on the source", func(s State) bool { return s.PlaySeq == seq+1 && !s.Loading })
	assertCurrent(t, st, "t1", false)
	assertRunCleared(t, st)
	assert.Equal(t, []string{"t0", "x0", "x1"}, trackIDs(st.Played()), "no duplicates from replaying the run")
}

func TestPreviousIntoDrainedRunKeepsArmedTracks(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, run := playNextQueue("http://media.invalid", 3, 1)
	runPlayedThrough(t, env, source, run)
	armed := Track{ID: "y0", URL: "http://media.invalid/y0.mp3"}
	require.NoError(t, env.p.PlayNext(ctx, []Track{armed}))

	st := stepPrevious(t, env)
	assertCurrent(t, st, "x0", true)
	assert.Equal(t, []string{"y0"}, trackIDs(st.PlayNextPending()))

	seq := st.PlaySeq
	env.mpv.EndFile("eof")
	st = waitFor(t, env.p, "armed track", func(s State) bool { return s.PlaySeq == seq+1 && !s.Loading })
	assertCurrent(t, st, "y0", true)
	assert.Equal(t, []string{"t0", "x0"}, trackIDs(st.Played()))
}

func TestPreviousFromLaterRunReachesDrainedRunAtSameCursor(t *testing.T) {
	// Past the end of the queue the cursor can't move, so a new run starts at
	// the index where the last one drained.
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, run := playNextQueue("http://media.invalid", 1, 1)
	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.PlaySeq == 1 && s.Playing && !s.Loading })
	require.NoError(t, env.p.PlayNext(ctx, run))
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "x0", func(s State) bool { return s.PlaySeq == 2 && s.Playing && !s.Loading })
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "ran out", func(s State) bool { return !s.Playing && !s.PlayNextActive })

	require.NoError(t, env.p.PlayNext(ctx, []Track{{ID: "y0", URL: "http://media.invalid/y0.mp3"}}))
	require.NoError(t, env.p.Next(ctx))
	st := waitFor(t, env.p, "y0", func(s State) bool { return s.PlaySeq == 3 && s.Playing && !s.Loading })
	assertCurrent(t, st, "y0", true)
	assert.Equal(t, []string{"t0", "x0"}, trackIDs(st.Played()))

	st = stepPrevious(t, env)
	assertCurrent(t, st, "x0", true)
	assert.Equal(t, []string{"t0"}, trackIDs(st.Played()))
	assert.Equal(t, []string{"y0"}, trackIDs(st.PlayNextPending()))
}

func TestSkippingOutOfRunKeepsItPlayed(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, run := playNextQueue("http://media.invalid", 2, 1)
	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.PlaySeq == 1 && s.Playing && !s.Loading })
	require.NoError(t, env.p.PlayNext(ctx, run))
	require.NoError(t, env.p.Next(ctx))
	waitFor(t, env.p, "x0", func(s State) bool { return s.PlaySeq == 2 && s.Playing && !s.Loading })

	require.NoError(t, env.p.Next(ctx))
	st := waitFor(t, env.p, "t1", func(s State) bool { return s.PlaySeq == 3 && s.Playing && !s.Loading })
	assert.Equal(t, []string{"t0", "x0"}, trackIDs(st.Played()))
}

func TestRunDrainedAtQueueEndPrecedesExtendedTracks(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, run := playNextQueue("http://media.invalid", 1, 1)
	require.NoError(t, env.p.Play(ctx, source, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.PlaySeq == 1 && s.Playing && !s.Loading })
	require.NoError(t, env.p.PlayNext(ctx, run))
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "x0", func(s State) bool { return s.PlaySeq == 2 && s.Playing && !s.Loading })
	env.mpv.EndFile("eof")
	st := waitFor(t, env.p, "ran out", func(s State) bool { return !s.Playing && !s.PlayNextActive })
	assert.Equal(t, []string{"t0", "x0"}, trackIDs(st.Played()))

	extra := Track{ID: "n0", URL: "http://media.invalid/n0.mp3"}
	require.NoError(t, env.p.Extend(ctx, len(source), []Track{extra}))
	st = waitFor(t, env.p, "n0", func(s State) bool { return s.PlaySeq == 3 && s.Playing && !s.Loading })
	assertCurrent(t, st, "n0", false)
	assert.Equal(t, []string{"t0", "x0"}, trackIDs(st.Played()))
}

func TestPlayAndCueDropPlayedRuns(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	source, run := playNextQueue("http://media.invalid", 3, 1)

	runPlayedThrough(t, env, source, run)
	seq := env.p.Snapshot().PlaySeq
	require.NoError(t, env.p.Play(ctx, source, 2))
	st := waitFor(t, env.p, "replaced", func(s State) bool { return s.PlaySeq == seq+1 && !s.Loading })
	assert.Equal(t, []string{"t0", "t1"}, trackIDs(st.Played()))

	runPlayedThrough(t, env, source, run)
	seq = env.p.Snapshot().PlaySeq
	require.NoError(t, env.p.Cue(ctx, source, 2, 0))
	st = waitFor(t, env.p, "cued", func(s State) bool { return s.PlaySeq == seq+1 && !s.Loading })
	assert.Equal(t, []string{"t0", "t1"}, trackIDs(st.Played()))
}

func TestPreviousReturnsIntoDrainedQueuedOnlyRun(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	_, run := playNextQueue("http://media.invalid", 0, 2)
	require.NoError(t, env.p.PlayNext(ctx, run))
	require.NoError(t, env.p.Next(ctx))
	waitFor(t, env.p, "x0", func(s State) bool { return s.PlaySeq == 1 && s.Playing && !s.Loading })
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "x1", func(s State) bool { return s.PlaySeq == 2 && s.Playing && !s.Loading })
	env.mpv.EndFile("eof")

	st := waitFor(t, env.p, "ran out", func(s State) bool { return !s.Playing && !s.PlayNextActive })
	assert.Empty(t, st.Queue)
	assert.Empty(t, st.PlayNext)
	assert.False(t, st.HasNext())
	assert.Equal(t, []string{"x0", "x1"}, trackIDs(st.Played()))

	st = stepPrevious(t, env)
	assertCurrent(t, st, "x1", true)
	assert.Equal(t, []string{"x0"}, trackIDs(st.Played()))
}
