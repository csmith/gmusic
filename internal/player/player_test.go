package player

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- harness ----

type testEnv struct {
	p        *Player
	mpv      *fakeMPV
	proc     *fakeProcess
	args     []string
	cacheDir string
	socket   string
}

type testConfig struct {
	Opts  Options
	Seams *seams
	MPV   *fakeMPV
	Env   *testEnv
}

// newTestPlayer wires a fully fake environment: no mpv executable, in-memory
// IPC over net.Pipe, fast tunings. adjust may tweak options, seams and the
// fake before the player is constructed.
func newTestPlayer(t *testing.T, adjust func(cfg *testConfig)) *testEnv {
	t.Helper()
	cacheDir := t.TempDir()
	mpv, client := newFakeMPV(t)
	proc := newFakeProcess()
	env := &testEnv{mpv: mpv, proc: proc, cacheDir: cacheDir}
	cfg := &testConfig{
		Opts: Options{CacheDir: cacheDir, MPVPath: "fake-mpv", Volume: 100},
		MPV:  mpv,
		Env:  env,
	}
	cfg.Seams = &seams{
		startProc: func(ctx context.Context, exe string, args []string) (mpvProcess, error) {
			env.args = append([]string(nil), args...)
			return proc, nil
		},
		dialIPC: func(ctx context.Context, socket string) (ipcConn, error) {
			env.socket = socket
			return &unixIPC{c: client, dec: json.NewDecoder(client)}, nil
		},
		client: &http.Client{Timeout: 2 * time.Second},
		tune: tuning{
			dlTimeout:    2 * time.Second,
			dlAttempts:   2,
			dlBackoff:    time.Millisecond,
			dlBackoffMax: 4 * time.Millisecond,
			cmdTimeout:   2 * time.Second,
			initTimeout:  2 * time.Second,
			dialTimeout:  2 * time.Second,
		},
	}
	if adjust != nil {
		adjust(cfg)
	}
	p, err := newPlayer(context.Background(), cfg.Opts, *cfg.Seams)
	if err != nil {
		t.Fatalf("newPlayer: %v", err)
	}
	env.p = p
	t.Cleanup(func() { p.Close() })
	return env
}

func waitFor(t *testing.T, p *Player, desc string, cond func(State) bool) State {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		st := p.Snapshot()
		if cond(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; state=%+v", desc, st)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func waitForCacheHit(t *testing.T, p *Player, url string) string {
	t.Helper()
	key := cacheKey(url)
	path := p.cache.path(key)
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return path
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for cache file %s", path)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func sampleQueue(base string, n int) []Track {
	tracks := make([]Track, n)
	for i := range tracks {
		tracks[i] = Track{
			ID: fmt.Sprintf("t%d", i), Title: fmt.Sprintf("Track %d", i),
			Artist: "Artist", Album: "Album", Duration: 180,
			URL: fmt.Sprintf("%s/track%d.mp3", base, i),
		}
	}
	return tracks
}

// ---- construction / process flags ----

func TestMpvArgsAndSocketInXDGDir(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	env := newTestPlayer(t, nil)

	want := []string{
		"--idle=yes", "--no-video", "--no-terminal", "--ytdl=no",
		"--keep-open=no", "--no-audio-display", "--config=no", "--cache=yes",
		"--demuxer-max-bytes=" + demuxerMaxBytesDefault,
		"--demuxer-max-back-bytes=" + demuxerMaxBackBytesDefault,
		"--cache-secs=" + cacheSecsDefault,
		"--demuxer-readahead-secs=" + demuxerReadaheadSecsDefault,
		"--replaygain=track", "--replaygain-clip=no", "--replaygain-fallback=0",
	}
	for _, w := range want {
		found := slices.Contains(env.args, w)
		if !found {
			t.Errorf("mpv args missing %q; got %v", w, env.args)
		}
	}
	if !strings.Contains(env.args[len(env.args)-1], "--input-ipc-server="+env.socket) {
		t.Errorf("mpv args missing --input-ipc-server; got %v", env.args)
	}
	if filepath.Dir(env.socket) != xdg {
		t.Errorf("socket %q not in XDG_RUNTIME_DIR %q", env.socket, xdg)
	}
}

func TestMpvArgsHonorConfiguredReadahead(t *testing.T) {
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Seams.tune.cacheSecs = "60"
		cfg.Seams.tune.demuxerReadaheadSecs = "45"
	})
	for _, w := range []string{"--cache-secs=60", "--demuxer-readahead-secs=45"} {
		found := slices.Contains(env.args, w)
		if !found {
			t.Errorf("mpv args missing %q; got %v", w, env.args)
		}
	}
}

// ReplayGain track tags must be enabled with clipping prevention (mpv
// lowers the gain instead of distorting) and a 0 dB fallback so tracks
// without tags play at unity gain.
func TestMpvArgsEnableReplayGainTrack(t *testing.T) {
	env := newTestPlayer(t, nil)
	for _, w := range []string{"--replaygain=track", "--replaygain-clip=no", "--replaygain-fallback=0"} {
		if !slices.Contains(env.args, w) {
			t.Errorf("mpv args missing %q; got %v", w, env.args)
		}
	}
	if n := countPrefix(env.args, "--replaygain="); n != 1 {
		t.Errorf("exactly one --replaygain= expected, got %d; args = %v", n, env.args)
	}
}

// extraArgs are appended after the built-in options and mpv lets later
// args win, so callers can override the ReplayGain policy.
func TestMpvReplayGainOverridableViaExtraArgs(t *testing.T) {
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Seams.extraArgs = []string{"--replaygain=album", "--ao=null"}
	})
	def := slices.Index(env.args, "--replaygain=track")
	over := lastIndex(env.args, "--replaygain=album")
	if def < 0 || over < 0 || over < def {
		t.Errorf("expected --replaygain=track overridden by later --replaygain=album; args = %v", env.args)
	}
}

func lastIndex(args []string, s string) int {
	for i := len(args) - 1; i >= 0; i-- {
		if args[i] == s {
			return i
		}
	}
	return -1
}

func countPrefix(args []string, prefix string) int {
	n := 0
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			n++
		}
	}
	return n
}

func TestSocketFallsBackToPrivateTempDir(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	env := newTestPlayer(t, nil)
	if dir := filepath.Dir(env.socket); !strings.HasPrefix(filepath.Base(dir), "gmusic-player-") {
		t.Errorf("socket %q not inside a gmusic-player temp dir", env.socket)
	}
}

func TestNewFailsWhenMpvMissing(t *testing.T) {
	s := defaultSeams(defaultTuning()) // real exec starter
	_, err := newPlayer(context.Background(), Options{MPVPath: "/nonexistent/mpv-binary"}, s)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected executable-not-found error, got %v", err)
	}
}

// ---- lifecycle: play / pause / volume / next / previous ----

func TestPlayLoadsURLAndReportsState(t *testing.T) {
	env := newTestPlayer(t, nil)
	tracks := sampleQueue("http://media.invalid", 3)

	if err := env.p.Play(context.Background(), tracks, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	st := waitFor(t, env.p, "playing", func(s State) bool {
		return s.Playing && !s.Loading && s.Index == 0 && s.Duration == 180
	})
	if st.Volume != 100 {
		t.Errorf("Volume = %v, want 100", st.Volume)
	}
	if st.Duration != 180 {
		t.Errorf("Duration = %v, want 180 (reported by fake)", st.Duration)
	}
	loads := env.mpv.LoadFiles()
	if len(loads) != 1 || loads[0] != tracks[0].URL {
		t.Errorf("loadfile targets = %v, want [%s]", loads, tracks[0].URL)
	}
	if q := env.p.Snapshot().Queue; len(q) != 3 || q[1].ID != "t1" {
		t.Errorf("Snapshot queue = %+v", q)
	}
}

func TestPauseToggles(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	if err := env.p.Pause(context.Background()); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	waitFor(t, env.p, "paused", func(s State) bool { return s.Paused })
	if !env.mpv.Paused() {
		t.Error("mpv did not receive pause=true")
	}
	if err := env.p.Pause(context.Background()); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	waitFor(t, env.p, "unpaused", func(s State) bool { return !s.Paused })
	if env.mpv.Paused() {
		t.Error("mpv did not receive pause=false")
	}
}

func TestPauseBeforePlaybackIsNoop(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.Pause(context.Background()); err != nil {
		t.Fatalf("Pause with no queue: %v", err)
	}
	if loads := env.mpv.LoadFiles(); len(loads) != 0 {
		t.Errorf("unexpected loadfile calls: %v", loads)
	}
}

func TestVolumeClampedToUnitRange(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.SetVolume(context.Background(), 150); err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	waitFor(t, env.p, "volume 100", func(s State) bool { return s.Volume == 100 })
	if got := env.mpv.Volume(); got != 100 {
		t.Errorf("mpv volume = %v, want 100", got)
	}
	if err := env.p.SetVolume(context.Background(), -5); err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	waitFor(t, env.p, "volume 0", func(s State) bool { return s.Volume == 0 })
	if got := env.mpv.Volume(); got != 0 {
		t.Errorf("mpv volume = %v, want 0", got)
	}
}

// Regression: a saved mute (volume 0) must survive a restart. Options.Volume
// is clamped exactly like SetVolume — 0 stays muted, negatives clamp to 0 —
// instead of silently defaulting loud.
func TestOptionsVolumeZeroStartsMuted(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   float64
		want float64
	}{
		{"zero means muted", 0, 0},
		{"negative clamps to 0", -7, 0},
		{"positive passes through", 37, 37},
		{"above 100 clamps to 100", 250, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestPlayer(t, func(cfg *testConfig) { cfg.Opts.Volume = tc.in })
			if st := env.p.Snapshot(); st.Volume != tc.want {
				t.Errorf("State.Volume = %v, want %v", st.Volume, tc.want)
			}
			if got := env.mpv.Volume(); got != tc.want {
				t.Errorf("mpv volume = %v, want %v (applied at startup)", got, tc.want)
			}
		})
	}
}

func TestNextPreviousMoveThroughQueue(t *testing.T) {
	env := newTestPlayer(t, nil)
	tracks := sampleQueue("http://media.invalid", 3)
	env.p.Play(context.Background(), tracks, 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	if err := env.p.Next(context.Background()); err != nil {
		t.Fatalf("Next: %v", err)
	}
	waitFor(t, env.p, "track 1", func(s State) bool { return s.Index == 1 && s.Playing })
	if err := env.p.Previous(context.Background()); err != nil {
		t.Fatalf("Previous: %v", err)
	}
	waitFor(t, env.p, "back to track 0", func(s State) bool { return s.Index == 0 && s.Playing })

	// Next at the end of the queue is a no-op.
	if err := env.p.Play(context.Background(), tracks, 2); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "track 2", func(s State) bool { return s.Index == 2 && s.Playing })
	if err := env.p.Next(context.Background()); err != nil {
		t.Fatalf("Next at end: %v", err)
	}
	if st := env.p.Snapshot(); st.Index != 2 {
		t.Errorf("Index = %d, want 2 (Next at end must not wrap)", st.Index)
	}
}

// PlaySeq must behave as a coalescing-proof play identity: exactly one bump
// per file load actually started, across every path that starts one, and no
// bump for pauses, no-op transport commands or failed loads.
func TestPlaySeqTracksPlayOccurrences(t *testing.T) {
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	tracks := sampleQueue("http://media.invalid", 3)

	if err := env.p.Play(ctx, tracks, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	st := waitFor(t, env.p, "first play started", func(s State) bool {
		return s.Playing && !s.Loading
	})
	if st.PlaySeq != 1 {
		t.Fatalf("PlaySeq after first play = %d, want 1", st.PlaySeq)
	}

	// Pause toggles and repeated snapshots never bump the sequence.
	if err := env.p.Pause(ctx); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if err := env.p.Pause(ctx); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if st := env.p.Snapshot(); st.PlaySeq != 1 {
		t.Errorf("PlaySeq after pause/resume = %d, want 1", st.PlaySeq)
	}

	// Next, Previous and a restart of the first track each bump exactly once.
	// The waits include the expected PlaySeq: during a transition the old
	// track's Playing flag is still up while the index has already moved, so
	// only the sequence proves the new file actually started.
	if err := env.p.Next(ctx); err != nil {
		t.Fatalf("Next: %v", err)
	}
	st = waitFor(t, env.p, "track 1 playing", func(s State) bool {
		return s.PlaySeq == 2 && s.Index == 1 && s.Playing && !s.Loading
	})
	if st.Index != 1 {
		t.Errorf("Index = %d, want 1", st.Index)
	}
	if err := env.p.Previous(ctx); err != nil {
		t.Fatalf("Previous: %v", err)
	}
	waitFor(t, env.p, "back on track 0", func(s State) bool {
		return s.PlaySeq == 3 && s.Index == 0 && s.Playing && !s.Loading
	})
	if err := env.p.Previous(ctx); err != nil {
		t.Fatalf("Previous (restart): %v", err)
	}
	waitFor(t, env.p, "track 0 restarted", func(s State) bool {
		return s.PlaySeq == 4 && s.Index == 0 && s.Playing && !s.Loading
	})
	if loads := env.mpv.LoadFiles(); len(loads) != 4 {
		t.Errorf("loadfile count = %d, want 4 (restart must actually reload)", len(loads))
	}

	// A natural end-of-file advance is a new play occurrence too.
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "advanced to track 1", func(s State) bool {
		return s.PlaySeq == 5 && s.Index == 1 && s.Playing && !s.Loading
	})

	// A load that fails before starting never announces a new sequence:
	// the scrobbler keys now-playing on a successful start for the sequence.
	env.mpv.mu.Lock()
	env.mpv.failLoadfile = "cannot open"
	env.mpv.mu.Unlock()
	if err := env.p.Play(ctx, tracks, 2); err == nil {
		t.Fatal("Play with failing loadfile: got nil error, want error")
	}
	waitFor(t, env.p, "failure surfaced", func(s State) bool { return s.Error != "" })
	if st := env.p.Snapshot(); st.PlaySeq != 5 {
		t.Errorf("PlaySeq after failed load = %d, want 5 (failed loads must not bump)", st.PlaySeq)
	}

	env.mpv.mu.Lock()
	env.mpv.failLoadfile = ""
	env.mpv.mu.Unlock()
	if err := env.p.Play(ctx, tracks, 2); err != nil {
		t.Fatalf("Play after failure cleared: %v", err)
	}
	waitFor(t, env.p, "track 2 playing", func(s State) bool {
		return s.PlaySeq == 6 && s.Index == 2 && s.Playing && !s.Loading && s.Error == ""
	})

	// Reaching the end of the queue stops playback without a new play.
	env.mpv.EndFile("eof")
	st = waitFor(t, env.p, "end of queue", func(s State) bool { return !s.Playing && !s.Loading })
	if st.PlaySeq != 6 {
		t.Errorf("PlaySeq after final EOF = %d, want 6 (queue end is not a play)", st.PlaySeq)
	}
}

func TestPlayRejectsInvalidArguments(t *testing.T) {
	env := newTestPlayer(t, nil)
	if err := env.p.Play(context.Background(), nil, 0); err == nil {
		t.Error("Play with empty queue should fail")
	}
	tracks := sampleQueue("http://media.invalid", 2)
	if err := env.p.Play(context.Background(), tracks, 5); err == nil {
		t.Error("Play with out-of-range index should fail")
	}
}

// ---- EOF / end-file semantics ----

func TestNaturalEOFAdvancesQueueAndStopsAtEnd(t *testing.T) {
	env := newTestPlayer(t, nil)
	tracks := sampleQueue("http://media.invalid", 3)
	env.p.Play(context.Background(), tracks, 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	env.mpv.EndFile("eof")
	waitFor(t, env.p, "advanced to 1", func(s State) bool {
		return s.Index == 1 && s.Playing && !s.Loading && env.mpv.LoadedCount() == 2
	})
	env.mpv.EndFile("eof")
	waitFor(t, env.p, "advanced to 2", func(s State) bool {
		return s.Index == 2 && s.Playing && !s.Loading && env.mpv.LoadedCount() == 3
	})
	env.mpv.EndFile("eof")
	st := waitFor(t, env.p, "end of queue", func(s State) bool { return !s.Playing && !s.Loading })
	if st.Index != 2 {
		t.Errorf("Index = %d, want 2", st.Index)
	}
	if loads := env.mpv.LoadFiles(); len(loads) != 3 {
		t.Errorf("loadfile count = %d, want 3 (no spurious loads)", len(loads))
	}
}

// Regression: while a command round-trip is in flight, mpv emits
// end-file(eof) followed by the idle event. The idle event used to be applied
// ahead of the parked EOF advance, clearing Playing so the queue never
// advanced and playback silently halted.
func TestIdleDuringInFlightCommandDoesNotBlockEOFAdvance(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 3), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	env.mpv.holdReplies()
	errCh := make(chan error, 1)
	go func() { errCh <- env.p.SetVolume(context.Background(), 42) }()
	time.Sleep(50 * time.Millisecond) // let the command reach the fake and block
	env.mpv.EndFile("eof")
	env.mpv.emit(map[string]any{"event": "idle"}) // mpv went idle between tracks
	time.Sleep(50 * time.Millisecond)
	env.mpv.releaseReplies()

	if err := <-errCh; err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	waitFor(t, env.p, "advanced past the ended track", func(s State) bool {
		return s.Index == 1 && env.mpv.LoadedCount() == 2
	})
	waitFor(t, env.p, "playing the next track", func(s State) bool { return s.Playing })
}

func TestStopReasonNeverAdvances(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	env.mpv.EndFile("stop")
	time.Sleep(100 * time.Millisecond)
	st := env.p.Snapshot()
	if st.Index != 0 {
		t.Errorf("Index = %d after end-file(stop), want 0", st.Index)
	}
	if loads := env.mpv.LoadFiles(); len(loads) != 1 {
		t.Errorf("loadfile count = %d, want 1", len(loads))
	}
}

func TestErrorReasonDoesNotAdvanceAndIsSanitized(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	env.mpv.emit(map[string]any{
		"event": "end-file", "reason": "error",
		"file_error": "failed reading https://media.invalid/track0.mp3?token=SECRET",
	})
	st := waitFor(t, env.p, "error surfaced", func(s State) bool { return s.Error != "" })
	if st.Index != 0 {
		t.Errorf("Index = %d after end-file(error), want 0", st.Index)
	}
	if strings.Contains(st.Error, "http") || strings.Contains(st.Error, "SECRET") {
		t.Errorf("State.Error leaks URL: %q", st.Error)
	}
}

func TestEOFIgnoredWhileReplacementLoadInFlight(t *testing.T) {
	env := newTestPlayer(t, func(cfg *testConfig) { cfg.MPV.autoLoad = false })
	tracks := sampleQueue("http://media.invalid", 2)
	env.p.Play(context.Background(), tracks, 0) // loadPending stays true (no file-loaded)

	// A natural EOF racing the replacement must be ignored.
	env.mpv.EndFile("eof")
	time.Sleep(80 * time.Millisecond)
	if st := env.p.Snapshot(); st.Index != 0 {
		t.Fatalf("Index = %d, want 0: eof during load must not advance", st.Index)
	}

	env.mpv.fileLoaded() // the replacement lands
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	env.mpv.EndFile("eof") // now a real EOF advances
	waitFor(t, env.p, "advanced", func(s State) bool { return s.Index == 1 })
}

func TestDoubleEOFDoesNotSkipTwice(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 3), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	env.mpv.EndFile("eof")
	env.mpv.EndFile("eof") // duplicate for the same file
	waitFor(t, env.p, "advanced to 1", func(s State) bool {
		return s.Index == 1 && env.mpv.LoadedCount() == 2
	})
	time.Sleep(80 * time.Millisecond)
	if st := env.p.Snapshot(); st.Index != 1 {
		t.Errorf("Index = %d, want 1 (duplicate eof must not skip twice)", st.Index)
	}
}

// ---- error sanitization ----

func TestLoadErrorReplyIsSanitized(t *testing.T) {
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.MPV.failLoadfile = "Loading failed: https://cdn.example/stream.m3u8?token=SUPERSECRET&t=1"
	})
	err := env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	if err == nil {
		t.Fatal("Play should fail when mpv rejects loadfile")
	}
	for _, secret := range []string{"SUPERSECRET", "https://", "cdn.example"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("returned error leaks %q: %v", secret, err)
		}
	}
	st := env.p.Snapshot()
	if st.Error == "" {
		t.Fatal("State.Error should be set")
	}
	if strings.Contains(st.Error, "SUPERSECRET") || strings.Contains(st.Error, "https://") {
		t.Errorf("State.Error leaks URL/token: %q", st.Error)
	}
	if st.Playing || st.Loading {
		t.Errorf("state after load failure: playing=%v loading=%v, want false", st.Playing, st.Loading)
	}
}

// ---- updates channel coalescing ----

func TestUpdatesCoalesced(t *testing.T) {
	env := newTestPlayer(t, nil)
	updates := env.p.Updates()
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	drainOne(t, updates) // at least one token for the play burst

	// Flood position updates; the channel must never hold more than one
	// pending token.
	maxPending := 0
	deadline := time.Now().Add(200 * time.Millisecond)
	i := 0.0
	for time.Now().Before(deadline) {
		i++
		env.mpv.TimePos(i)
		if n := len(updates); n > maxPending {
			maxPending = n
			if n > 1 {
				t.Fatalf("updates channel held %d pending tokens (>1)", n)
			}
		}
	}
	waitFor(t, env.p, "final position", func(s State) bool { return s.Position >= 100 })
	if maxPending > 1 {
		t.Errorf("max pending tokens = %d, want <= 1", maxPending)
	}
	// The pending token is observable.
	select {
	case _, ok := <-updates:
		if !ok {
			t.Fatal("updates closed unexpectedly")
		}
	default:
	}
}

func drainOne(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if !ok {
			t.Fatal("updates channel closed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no update token received")
	}
}

// ---- crash handling ----

func TestMpvCrashSurfacesSanitizedError(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	env.proc.exit()
	st := waitFor(t, env.p, "crash error", func(s State) bool {
		return s.Error != "" && !s.Playing && !s.Loading
	})
	if st.Error != "audio engine exited unexpectedly" {
		t.Errorf("Error = %q", st.Error)
	}
}

// ---- close semantics ----

func TestCloseCleansUpAndRejectsFurtherCalls(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "") // force fallback temp dir so we can check cleanup
	cacheDir := t.TempDir()
	env := newTestPlayer(t, func(cfg *testConfig) { cfg.Opts.CacheDir = cacheDir })
	p := env.p

	// The fallback socket dir must be registered for removal.
	if len(p.cleanupDirs) == 0 {
		t.Fatal("no cleanup dirs registered")
	}
	sockDir := p.cleanupDirs[len(p.cleanupDirs)-1]
	if !strings.HasPrefix(filepath.Base(sockDir), "gmusic-player-") {
		t.Fatalf("unexpected cleanup dir %q", sockDir)
	}

	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := p.Close(); err != nil { // idempotent
		t.Fatalf("second Close: %v", err)
	}

	select {
	case <-env.proc.Done():
	default:
		t.Error("mpv process not stopped after Close")
	}
	if _, err := os.Stat(sockDir); !os.IsNotExist(err) {
		t.Errorf("fallback socket dir still exists: %v", err)
	}
	if _, err := os.Stat(p.socketPath); !os.IsNotExist(err) {
		t.Errorf("socket file still exists: %v", err)
	}
	ctx := context.Background()
	if err := p.Pause(ctx); !errors.Is(err, ErrClosed) {
		t.Errorf("Pause after Close = %v, want ErrClosed", err)
	}
	if err := p.Play(ctx, sampleQueue("http://x", 1), 0); !errors.Is(err, ErrClosed) {
		t.Errorf("Play after Close = %v, want ErrClosed", err)
	}
	// Drain buffered tokens until the channel is closed by shutdown.
	for {
		select {
		case _, ok := <-p.Updates():
			if !ok {
				break
			}
			continue
		case <-time.After(3 * time.Second):
			t.Fatal("Updates channel not closed after Close")
		}
		break
	}
	// Snapshot still works and the cache dir (caller-provided) is preserved.
	if st := p.Snapshot(); st.Volume == 0 {
		t.Errorf("Snapshot after Close lost state: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "files")); err != nil {
		t.Errorf("caller-provided cache dir removed: %v", err)
	}
}

// ---- race coverage ----

func TestConcurrentAPIRace(t *testing.T) {
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
	})
	tracks := sampleQueue("http://127.0.0.1:1", 6) // prefetch will fail fast; harmless
	ctx := context.Background()
	if err := env.p.Play(ctx, tracks, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	hammer := func(f func()) {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				f()
				time.Sleep(time.Millisecond)
			}
		})
	}
	hammer(func() { _ = env.p.Next(ctx) })
	hammer(func() { _ = env.p.Previous(ctx) })
	hammer(func() { _ = env.p.Pause(ctx) })
	hammer(func() { _ = env.p.SetVolume(ctx, float64(len(env.mpv.LoadFiles())%101)) })
	hammer(func() { _ = env.p.Snapshot() })
	wg.Go(func() {
		i := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			i++
			env.mpv.TimePos(float64(i % 300))
			if i%7 == 0 {
				env.mpv.EndFile("eof")
			}
			if i%11 == 0 {
				env.mpv.EndFile("stop")
			}
			if i%13 == 0 {
				_ = env.p.Play(ctx, tracks, i%len(tracks))
			}
			time.Sleep(time.Millisecond)
		}
	})
	go func() {
		for {
			select {
			case <-stop:
				return
			case _, ok := <-env.p.Updates():
				if !ok {
					return
				}
			}
		}
	}()

	time.Sleep(400 * time.Millisecond)
	close(stop)
	wg.Wait()
	if err := env.p.Close(); err != nil {
		t.Fatalf("Close after churn: %v", err)
	}
}

// ---- real unix socket transport ----

func TestRealUnixSocketTransport(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "player.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	fch := make(chan *fakeMPV, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(fch)
			return
		}
		fch <- newFakeMPVServing(t, c, false)
	}()

	env := &testEnv{}
	proc := newFakeProcess()
	tune := tuning{
		dlAttempts: 1, dlTimeout: time.Second,
		dlBackoff: time.Millisecond, dlBackoffMax: time.Millisecond,
		cmdTimeout: 2 * time.Second, initTimeout: 2 * time.Second, dialTimeout: 2 * time.Second,
	}
	s := seams{
		startProc:  func(ctx context.Context, exe string, args []string) (mpvProcess, error) { return proc, nil },
		tune:       tune,
		socketPath: sockPath,
	} // dialIPC nil → production unixDialer over a real socket
	p, err := newPlayer(context.Background(), Options{CacheDir: t.TempDir(), Volume: 80}, s)
	if err != nil {
		t.Fatalf("newPlayer: %v", err)
	}
	env.p = p
	t.Cleanup(func() { p.Close() })

	var mpv *fakeMPV
	select {
	case f, ok := <-fch:
		if !ok {
			t.Fatal("fake mpv never accepted the connection")
		}
		mpv = f
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for fake mpv accept")
	}
	env.mpv = mpv
	t.Cleanup(func() { mpv.conn.Close() })

	// Socket must have been tightened to owner-only.
	if fi, err := os.Stat(sockPath); err != nil {
		t.Fatalf("stat socket: %v", err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Errorf("socket perms = %v, want 0600", fi.Mode().Perm())
	}

	if err := p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, p, "playing", func(s State) bool { return s.Playing })
	if err := p.SetVolume(context.Background(), 42); err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	waitFor(t, p, "volume 42", func(s State) bool { return s.Volume == 42 })
}
