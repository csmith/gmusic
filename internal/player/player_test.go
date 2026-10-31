package player

import (
	"context"
	"encoding/json"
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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
	require.NoError(t, err, "newPlayer")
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
			require.FailNowf(t, "timed out waiting for %s; state=%+v", desc, st)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func waitForCacheHit(t *testing.T, p *Player, url string) string {
	t.Helper()
	path := p.cache.path(cacheKey(url))
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return path
		}
		if time.Now().After(deadline) {
			require.FailNowf(t, "timed out waiting for cache file %s", path)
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
		assert.Contains(t, env.args, w)
	}
	assert.Contains(t, env.args[len(env.args)-1], "--input-ipc-server="+env.socket)
	assert.Equal(t, xdg, filepath.Dir(env.socket), "socket not in XDG_RUNTIME_DIR")
}

func TestMpvArgsHonorConfiguredReadahead(t *testing.T) {
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Seams.tune.cacheSecs = "60"
			cfg.Seams.tune.demuxerReadaheadSecs = "45"
		},
	)
	for _, w := range []string{"--cache-secs=60", "--demuxer-readahead-secs=45"} {
		assert.Contains(t, env.args, w)
	}
}

func TestMpvArgsEnableReplayGainTrack(t *testing.T) {
	// Clipping prevention lowers the gain instead of distorting, and the
	// 0 dB fallback plays untagged tracks at unity gain.
	env := newTestPlayer(t, nil)
	for _, w := range []string{"--replaygain=track", "--replaygain-clip=no", "--replaygain-fallback=0"} {
		assert.Contains(t, env.args, w)
	}
	assert.Equal(t, 1, countPrefix(env.args, "--replaygain="), "exactly one --replaygain= expected; args = %v", env.args)
}

func TestMpvReplayGainOverridableViaExtraArgs(t *testing.T) {
	// mpv lets later args win, so extraArgs can override the built-in policy.
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Seams.extraArgs = []string{"--replaygain=album", "--ao=null"}
		},
	)
	def := slices.Index(env.args, "--replaygain=track")
	over := lastIndex(env.args, "--replaygain=album")
	assert.GreaterOrEqual(t, def, 0, "args = %v", env.args)
	assert.Greater(t, over, def, "--replaygain=album must come after --replaygain=track; args = %v", env.args)
}

func lastIndex(args []string, s string) int {
	for i, arg := range slices.Backward(args) {
		if arg == s {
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
	assert.True(
		t,
		strings.HasPrefix(filepath.Base(filepath.Dir(env.socket)), "gmusic-player-"),
		"socket %q not inside a gmusic-player temp dir",
		env.socket,
	)
}

func TestNewFailsWhenMpvMissing(t *testing.T) {
	s := defaultSeams(defaultTuning()) // real exec starter
	_, err := newPlayer(context.Background(), Options{MPVPath: "/nonexistent/mpv-binary"}, s)
	require.ErrorContains(t, err, "not found")
}

func TestPlayLoadsURLAndReportsState(t *testing.T) {
	env := newTestPlayer(t, nil)
	tracks := sampleQueue("http://media.invalid", 3)

	require.NoError(t, env.p.Play(context.Background(), tracks, 0))
	st := waitFor(
		t,
		env.p,
		"playing",
		func(s State) bool { return s.Playing && !s.Loading && s.Index == 0 && s.Duration == 180 },
	)
	assert.InDelta(t, 100, st.Volume, 0)
	assert.InDelta(t, 180, st.Duration, 0, "duration reported by fake")
	assert.Equal(t, []string{tracks[0].URL}, env.mpv.LoadFiles())
	q := env.p.Snapshot().Queue
	require.Len(t, q, 3)
	assert.Equal(t, "t1", q[1].ID)
}

func TestPauseToggles(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	require.NoError(t, env.p.Pause(context.Background()))
	waitFor(t, env.p, "paused", func(s State) bool { return s.Paused })
	assert.True(t, env.mpv.Paused(), "mpv did not receive pause=true")
	require.NoError(t, env.p.Pause(context.Background()))
	waitFor(t, env.p, "unpaused", func(s State) bool { return !s.Paused })
	assert.False(t, env.mpv.Paused(), "mpv did not receive pause=false")
}

func TestPauseBeforePlaybackIsNoop(t *testing.T) {
	env := newTestPlayer(t, nil)
	require.NoError(t, env.p.Pause(context.Background()))
	assert.Empty(t, env.mpv.LoadFiles())
}

func TestVolumeClampedToUnitRange(t *testing.T) {
	env := newTestPlayer(t, nil)
	require.NoError(t, env.p.SetVolume(context.Background(), 150))
	waitFor(t, env.p, "volume 100", func(s State) bool { return s.Volume == 100 })
	assert.InDelta(t, 100, env.mpv.Volume(), 0)
	require.NoError(t, env.p.SetVolume(context.Background(), -5))
	waitFor(t, env.p, "volume 0", func(s State) bool { return s.Volume == 0 })
	assert.InDelta(t, 0, env.mpv.Volume(), 0)
}

func TestOptionsVolumeZeroStartsMuted(t *testing.T) {
	// Regression: a saved mute must survive a restart. Options.Volume clamps
	// like SetVolume instead of silently defaulting loud.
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
		t.Run(
			tc.name,
			func(t *testing.T) {
				env := newTestPlayer(t, func(cfg *testConfig) { cfg.Opts.Volume = tc.in })
				assert.InDelta(t, tc.want, env.p.Snapshot().Volume, 0, "State.Volume")
				assert.InDelta(t, tc.want, env.mpv.Volume(), 0, "mpv volume applied at startup")
			},
		)
	}
}

func TestNextPreviousMoveThroughQueue(t *testing.T) {
	env := newTestPlayer(t, nil)
	tracks := sampleQueue("http://media.invalid", 3)
	env.p.Play(context.Background(), tracks, 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	require.NoError(t, env.p.Next(context.Background()))
	waitFor(t, env.p, "track 1", func(s State) bool { return s.Index == 1 && s.Playing })
	require.NoError(t, env.p.Previous(context.Background()))
	waitFor(t, env.p, "back to track 0", func(s State) bool { return s.Index == 0 && s.Playing })

	// Next at the end of the queue is a no-op.
	require.NoError(t, env.p.Play(context.Background(), tracks, 2))
	waitFor(t, env.p, "track 2", func(s State) bool { return s.Index == 2 && s.Playing })
	require.NoError(t, env.p.Next(context.Background()))
	assert.Equal(t, 2, env.p.Snapshot().Index, "Next at end must not wrap")
}

func TestPlaySeqTracksPlayOccurrences(t *testing.T) {
	// PlaySeq bumps exactly once per file load actually started, on every path
	// that starts one, and never for pauses, no-op commands or failed loads.
	env := newTestPlayer(t, nil)
	ctx := context.Background()
	tracks := sampleQueue("http://media.invalid", 3)

	require.NoError(t, env.p.Play(ctx, tracks, 0))
	st := waitFor(t, env.p, "first play started", func(s State) bool { return s.Playing && !s.Loading })
	require.Equal(t, uint64(1), st.PlaySeq, "PlaySeq after first play")

	// Pause toggles and repeated snapshots never bump the sequence.
	require.NoError(t, env.p.Pause(ctx))
	require.NoError(t, env.p.Pause(ctx))
	assert.Equal(t, uint64(1), env.p.Snapshot().PlaySeq, "PlaySeq after pause/resume")

	// Next, Previous and a restart of the first track each bump exactly once.
	// The waits include the expected PlaySeq: mid-transition the old track's
	// Playing flag is still up while the index has already moved.
	require.NoError(t, env.p.Next(ctx))
	st = waitFor(
		t,
		env.p,
		"track 1 playing",
		func(s State) bool { return s.PlaySeq == 2 && s.Index == 1 && s.Playing && !s.Loading },
	)
	assert.Equal(t, 1, st.Index)
	require.NoError(t, env.p.Previous(ctx))
	waitFor(
		t,
		env.p,
		"back on track 0",
		func(s State) bool { return s.PlaySeq == 3 && s.Index == 0 && s.Playing && !s.Loading },
	)
	require.NoError(t, env.p.Previous(ctx))
	waitFor(
		t,
		env.p,
		"track 0 restarted",
		func(s State) bool { return s.PlaySeq == 4 && s.Index == 0 && s.Playing && !s.Loading },
	)
	assert.Len(t, env.mpv.LoadFiles(), 4, "restart must actually reload")

	// A natural end-of-file advance is a new play occurrence too.
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"advanced to track 1",
		func(s State) bool { return s.PlaySeq == 5 && s.Index == 1 && s.Playing && !s.Loading },
	)

	// The scrobbler keys now-playing on a successful start, so a load that
	// fails before starting never announces a new sequence.
	env.mpv.mu.Lock()
	env.mpv.failLoadfile = "cannot open"
	env.mpv.mu.Unlock()
	require.Error(t, env.p.Play(ctx, tracks, 2), "Play with failing loadfile")
	waitFor(t, env.p, "failure surfaced", func(s State) bool { return s.Error != "" })
	assert.Equal(t, uint64(5), env.p.Snapshot().PlaySeq, "failed loads must not bump")

	env.mpv.mu.Lock()
	env.mpv.failLoadfile = ""
	env.mpv.mu.Unlock()
	require.NoError(t, env.p.Play(ctx, tracks, 2))
	waitFor(
		t,
		env.p,
		"track 2 playing",
		func(s State) bool { return s.PlaySeq == 6 && s.Index == 2 && s.Playing && !s.Loading && s.Error == "" },
	)

	// Reaching the end of the queue stops playback without a new play.
	env.mpv.EndFile("eof")
	st = waitFor(t, env.p, "end of queue", func(s State) bool { return !s.Playing && !s.Loading })
	assert.Equal(t, uint64(6), st.PlaySeq, "queue end is not a play")
}

func TestPlayRejectsInvalidArguments(t *testing.T) {
	env := newTestPlayer(t, nil)
	require.Error(t, env.p.Play(context.Background(), nil, 0), "empty queue")
	tracks := sampleQueue("http://media.invalid", 2)
	require.Error(t, env.p.Play(context.Background(), tracks, 5), "out-of-range index")
}

func TestNaturalEOFAdvancesQueueAndStopsAtEnd(t *testing.T) {
	env := newTestPlayer(t, nil)
	tracks := sampleQueue("http://media.invalid", 3)
	env.p.Play(context.Background(), tracks, 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"advanced to 1",
		func(s State) bool { return s.Index == 1 && s.Playing && !s.Loading && env.mpv.LoadedCount() == 2 },
	)
	env.mpv.EndFile("eof")
	waitFor(
		t,
		env.p,
		"advanced to 2",
		func(s State) bool { return s.Index == 2 && s.Playing && !s.Loading && env.mpv.LoadedCount() == 3 },
	)
	env.mpv.EndFile("eof")
	st := waitFor(t, env.p, "end of queue", func(s State) bool { return !s.Playing && !s.Loading })
	assert.Equal(t, 2, st.Index)
	assert.Len(t, env.mpv.LoadFiles(), 3, "no spurious loads")
}

func TestIdleDuringInFlightCommandDoesNotBlockEOFAdvance(t *testing.T) {
	// Regression: mpv emits end-file(eof) then idle while a command is in
	// flight. Applying idle ahead of the parked EOF advance used to clear
	// Playing, so playback silently halted.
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

	require.NoError(t, <-errCh, "SetVolume")
	waitFor(
		t,
		env.p,
		"advanced past the ended track",
		func(s State) bool { return s.Index == 1 && env.mpv.LoadedCount() == 2 },
	)
	waitFor(t, env.p, "playing the next track", func(s State) bool { return s.Playing })
}

func TestStopReasonNeverAdvances(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	env.mpv.EndFile("stop")
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, 0, env.p.Snapshot().Index, "Index after end-file(stop)")
	assert.Len(t, env.mpv.LoadFiles(), 1)
}

func TestErrorReasonDoesNotAdvanceAndIsSanitized(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	env.mpv.emit(
		map[string]any{
			"event":      "end-file",
			"reason":     "error",
			"file_error": "failed reading https://media.invalid/track0.mp3?token=SECRET",
		},
	)
	st := waitFor(t, env.p, "error surfaced", func(s State) bool { return s.Error != "" })
	assert.Equal(t, 0, st.Index, "Index after end-file(error)")
	assert.NotContains(t, st.Error, "http")
	assert.NotContains(t, st.Error, "SECRET")
}

func TestEOFIgnoredWhileReplacementLoadInFlight(t *testing.T) {
	env := newTestPlayer(t, func(cfg *testConfig) { cfg.MPV.autoLoad = false })
	tracks := sampleQueue("http://media.invalid", 2)
	env.p.Play(context.Background(), tracks, 0) // loadPending stays true (no file-loaded)

	// A natural EOF racing the replacement must be ignored.
	env.mpv.EndFile("eof")
	time.Sleep(80 * time.Millisecond)
	require.Equal(t, 0, env.p.Snapshot().Index, "eof during load must not advance")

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
	waitFor(t, env.p, "advanced to 1", func(s State) bool { return s.Index == 1 && env.mpv.LoadedCount() == 2 })
	time.Sleep(80 * time.Millisecond)
	assert.Equal(t, 1, env.p.Snapshot().Index, "duplicate eof must not skip twice")
}

func TestLoadErrorReplyIsSanitized(t *testing.T) {
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.MPV.failLoadfile = "Loading failed: https://cdn.example/stream.m3u8?token=SUPERSECRET&t=1"
		},
	)
	err := env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	require.Error(t, err, "Play should fail when mpv rejects loadfile")
	for _, secret := range []string{"SUPERSECRET", "https://", "cdn.example"} {
		assert.NotContains(t, err.Error(), secret)
	}
	st := env.p.Snapshot()
	require.NotEmpty(t, st.Error)
	assert.NotContains(t, st.Error, "SUPERSECRET")
	assert.NotContains(t, st.Error, "https://")
	assert.False(t, st.Playing, "playing after load failure")
	assert.False(t, st.Loading, "loading after load failure")
}

func TestUpdatesCoalesced(t *testing.T) {
	env := newTestPlayer(t, nil)
	updates := env.p.Updates()
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	drainOne(t, updates) // at least one token for the play burst

	// Flood position updates; the channel must never hold more than one
	// pending token.
	deadline := time.Now().Add(200 * time.Millisecond)
	i := 0.0
	for time.Now().Before(deadline) {
		i++
		env.mpv.TimePos(i)
		require.LessOrEqual(t, len(updates), 1, "updates channel held more than one pending token")
	}
	waitFor(t, env.p, "final position", func(s State) bool { return s.Position >= 100 })
	// The pending token is observable.
	select {
	case _, ok := <-updates:
		require.True(t, ok, "updates closed unexpectedly")
	default:
	}
}

func drainOne(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case _, ok := <-ch:
		require.True(t, ok, "updates channel closed")
	case <-time.After(3 * time.Second):
		require.FailNow(t, "no update token received")
	}
}

func TestMpvCrashSurfacesSanitizedError(t *testing.T) {
	env := newTestPlayer(t, nil)
	env.p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0)
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })

	env.proc.exit()
	st := waitFor(
		t,
		env.p,
		"crash error",
		func(s State) bool { return s.Error != "" && !s.Playing && !s.Loading },
	)
	assert.Equal(t, "audio engine exited unexpectedly", st.Error)
}

func TestCloseCleansUpAndRejectsFurtherCalls(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "") // force fallback temp dir so we can check cleanup
	cacheDir := t.TempDir()
	env := newTestPlayer(t, func(cfg *testConfig) { cfg.Opts.CacheDir = cacheDir })
	p := env.p

	// The fallback socket dir must be registered for removal.
	require.NotEmpty(t, p.cleanupDirs, "no cleanup dirs registered")
	sockDir := p.cleanupDirs[len(p.cleanupDirs)-1]
	require.True(t, strings.HasPrefix(filepath.Base(sockDir), "gmusic-player-"), "unexpected cleanup dir %q", sockDir)

	require.NoError(t, p.Close())
	require.NoError(t, p.Close(), "second Close must be idempotent")

	select {
	case <-env.proc.Done():
	default:
		assert.Fail(t, "mpv process not stopped after Close")
	}
	assert.NoDirExists(t, sockDir, "fallback socket dir")
	assert.NoFileExists(t, p.socketPath, "socket file")
	ctx := context.Background()
	require.ErrorIs(t, p.Pause(ctx), ErrClosed)
	require.ErrorIs(t, p.Play(ctx, sampleQueue("http://x", 1), 0), ErrClosed)
	// Drain buffered tokens until the channel is closed by shutdown.
	for {
		select {
		case _, ok := <-p.Updates():
			if !ok {
				break
			}
			continue
		case <-time.After(3 * time.Second):
			require.FailNow(t, "Updates channel not closed after Close")
		}
		break
	}
	// Snapshot still works and the cache dir (caller-provided) is preserved.
	assert.NotZero(t, p.Snapshot().Volume, "Snapshot after Close lost state")
	assert.DirExists(t, filepath.Join(cacheDir, "files"), "caller-provided cache dir removed")
}

func TestConcurrentAPIRace(t *testing.T) {
	env := newTestPlayer(t, func(cfg *testConfig) { cfg.Opts.CacheDir = t.TempDir() })
	tracks := sampleQueue("http://127.0.0.1:1", 6) // prefetch will fail fast; harmless
	ctx := context.Background()
	require.NoError(t, env.p.Play(ctx, tracks, 0))

	stop := make(chan struct{})
	var wg sync.WaitGroup
	hammer := func(f func()) {
		wg.Go(
			func() {
				for {
					select {
					case <-stop:
						return
					default:
					}
					f()
					time.Sleep(time.Millisecond)
				}
			},
		)
	}
	hammer(func() { _ = env.p.Next(ctx) })
	hammer(func() { _ = env.p.Previous(ctx) })
	hammer(func() { _ = env.p.Pause(ctx) })
	hammer(func() { _ = env.p.SetVolume(ctx, float64(len(env.mpv.LoadFiles())%101)) })
	hammer(func() { _ = env.p.Snapshot() })
	wg.Go(func() { churnMPV(ctx, env, tracks, stop) })
	go drainUpdates(env.p, stop)

	time.Sleep(400 * time.Millisecond)
	close(stop)
	wg.Wait()
	require.NoError(t, env.p.Close(), "Close after churn")
}

func churnMPV(ctx context.Context, env *testEnv, tracks []Track, stop <-chan struct{}) {
	for i := 1; ; i++ {
		select {
		case <-stop:
			return
		default:
		}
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
}

func drainUpdates(p *Player, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case _, ok := <-p.Updates():
			if !ok {
				return
			}
		}
	}
}

func TestRealUnixSocketTransport(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "player.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "unix", sockPath)
	require.NoError(t, err, "listen")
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
	require.NoError(t, err, "newPlayer")
	env.p = p
	t.Cleanup(func() { p.Close() })

	var mpv *fakeMPV
	select {
	case f, ok := <-fch:
		require.True(t, ok, "fake mpv never accepted the connection")
		mpv = f
	case <-time.After(3 * time.Second):
		require.FailNow(t, "timeout waiting for fake mpv accept")
	}
	env.mpv = mpv
	t.Cleanup(func() { mpv.conn.Close() })

	// Socket must have been tightened to owner-only.
	fi, err := os.Stat(sockPath)
	require.NoError(t, err, "stat socket")
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	require.NoError(t, p.Play(context.Background(), sampleQueue("http://media.invalid", 2), 0))
	waitFor(t, p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, p.SetVolume(context.Background(), 42))
	waitFor(t, p, "volume 42", func(s State) bool { return s.Volume == 42 })
}
