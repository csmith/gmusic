package player

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const navidromeMissingFileMessage = "Internal Server Error: " +
	"open /music/music/3OH!3/Streets of Gold/13 See You Go.flac: no such file or directory"

// navidromeMissingFileEnvelope is the real-world shape the server returns
// for a track whose file vanished from disk.
const navidromeMissingFileEnvelope = `{"subsonic-response":{"status":"failed","error":{"code":0,"message":"` +
	navidromeMissingFileMessage + `"}}}`

func TestSubsonicFailureMessageParsing(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantMsg string
		wantOK  bool
	}{
		{
			name:    "navidrome missing file",
			body:    navidromeMissingFileEnvelope,
			wantMsg: navidromeMissingFileMessage,
			wantOK:  true,
		},
		{
			name:    "failed with message and code",
			body:    `{"subsonic-response":{"status":"failed","error":{"code":70,"message":"not found"}}}`,
			wantMsg: "not found",
			wantOK:  true,
		},
		{
			name:    "failed without message falls back to code",
			body:    `{"subsonic-response":{"status":"failed","error":{"code":70}}}`,
			wantMsg: "server error (code 70)",
			wantOK:  true,
		},
		{
			name:    "failed without error object",
			body:    `{"subsonic-response":{"status":"failed"}}`,
			wantMsg: "server reported a failure without details",
			wantOK:  true,
		},
		{
			name:    "ok envelope is still not audio",
			body:    `{"subsonic-response":{"status":"ok"}}`,
			wantMsg: "server returned JSON instead of audio",
			wantOK:  true,
		},
		{
			name:    "whitespace padding tolerated",
			body:    "\n\t {\"subsonic-response\":{\"status\":\"failed\",\"error\":{\"code\":0,\"message\":\"boom\"}}} \n",
			wantMsg: "boom",
			wantOK:  true,
		},
		{
			name:   "truncated json is not an envelope",
			body:   `{"subsonic-response":{"status":"fai`,
			wantOK: false,
		},
		{
			name:   "empty body",
			body:   "",
			wantOK: false,
		},
		{
			name:   "audio head",
			body:   "RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00",
			wantOK: false,
		},
		{
			name:   "non-subsonic json object",
			body:   `{"error":"arbitrary gateway text"}`,
			wantOK: false,
		},
		{
			name:   "empty json object",
			body:   `{}`,
			wantOK: false,
		},
	}
	for _, tt := range tests {
		t.Run(
			tt.name,
			func(t *testing.T) {
				msg, ok := subsonicFailureMessage([]byte(tt.body))
				require.Equal(t, tt.wantOK, ok, "ok (msg=%q)", msg)
				if ok {
					assert.Equal(t, tt.wantMsg, msg)
				}
			},
		)
	}
}

func TestIsJSONHead(t *testing.T) {
	for _, tt := range []struct {
		head string
		want bool
	}{
		{`{"subsonic-response":1}`, true},
		{"  \r\n\t {\"a\":1}", true},
		{"RIFFxxxxWAVE", false},
		{"ID3\x04\x00", false},
		{"fLaC", false},
		{"OggS", false},
		{"", false},
		{"\xef\xbb\xbf{}", true}, // BOM
	} {
		assert.Equal(t, tt.want, isJSONHead([]byte(tt.head)), "isJSONHead(%q)", tt.head)
	}
}

func jsonFailureServer(t *testing.T, status int, contentType, body string, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", contentType)
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
			},
		),
	)
	t.Cleanup(ts.Close)
	return ts
}

func TestDownloaderRefusesToCacheSubsonicJSONFailure(t *testing.T) {
	const inner = "Internal Server Error: open /music/13 See You Go.flac: no such file or directory"
	body := fmt.Sprintf(`{"subsonic-response":{"status":"failed","error":{"code":0,"message":%q}}}`, inner)
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusOK, "application/json", body, &hits)

	d, c := newTestDownloader(t, ts.Client(), 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	require.ErrorContains(t, err, inner, "want inner server error")
	_, permanent := errors.AsType[permanentError](err)
	assert.True(t, permanent, "JSON failure must be permanent (no retry); got %T", err)
	assert.Equal(t, int64(1), hits.Load(), "hits (permanent failure must not retry)")
	_, cached := c.peek(cacheKey(url))
	assert.False(t, cached, "JSON failure response must not be cached")
	assert.Empty(t, tmpFiles(t, c), "temporary files left behind")
}

func TestDownloaderSniffsJSONDespiteAudioContentType(t *testing.T) {
	const inner = "open /music/missing.flac: no such file or directory"
	body := fmt.Sprintf(`{"subsonic-response":{"status":"failed","error":{"code":0,"message":%q}}}`, inner)
	var hits atomic.Int64
	// A lying content type: the body sniff must still catch the envelope.
	ts := jsonFailureServer(t, http.StatusOK, "audio/mpeg", body, &hits)

	d, c := newTestDownloader(t, ts.Client(), 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	require.ErrorContains(t, err, inner, "want inner server error")
	_, cached := c.peek(cacheKey(url))
	assert.False(t, cached, "JSON failure response must not be cached")
}

func TestDownloaderRejectsNonEnvelopeJSONWithoutEchoingIt(t *testing.T) {
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusOK, "application/json", `{"secretGatewayField":"TOPSECRETBODY"}`, &hits)

	d, c := newTestDownloader(t, ts.Client(), 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	require.ErrorContains(t, err, "JSON instead of audio", "want generic JSON-not-audio error")
	assert.NotContains(t, err.Error(), "TOPSECRETBODY", "arbitrary non-Subsonic body must not be echoed")
	assert.NotContains(t, err.Error(), "secretGatewayField", "arbitrary non-Subsonic body must not be echoed")
	_, cached := c.peek(cacheKey(url))
	assert.False(t, cached, "JSON response must not be cached")
}

func TestDownloaderSurfacesInnerErrorOnNon200JSON(t *testing.T) {
	const inner = "downloader failed: file disappeared"
	body := fmt.Sprintf(`{"subsonic-response":{"status":"failed","error":{"code":0,"message":%q}}}`, inner)
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusInternalServerError, "application/json", body, &hits)

	d, c := newTestDownloader(t, ts.Client(), 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	require.ErrorContains(t, err, inner, "want inner server error")
	require.ErrorContains(t, err, "500", "want HTTP status in message")
	_, transient := errors.AsType[transientError](err)
	assert.True(t, transient, "500 with JSON body must stay transient (retryable); got %T", err)
	assert.Equal(t, int64(d.attempts), hits.Load(), "hits")
	_, cached := c.peek(cacheKey(url))
	assert.False(t, cached, "failure response must not be cached")
}

func TestDownloaderRedactsSecretsInServerFailureMessage(t *testing.T) {
	// A hostile or sloppy server message that echoes the authenticated
	// request URL: tokens must never reach the error text.
	body := fmt.Sprintf(
		`{"subsonic-response":{"status":"failed","error":{"code":0,"message":%q}}}`,
		"Internal Server Error: "+
			`Get "https://music.example.com/rest/stream?id=3&t=SECRETTOKEN&s=SECRETALT": `+
			"open /music/x.flac: no such file or directory",
	)
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusOK, "application/json", body, &hits)

	d, _ := newTestDownloader(t, ts.Client(), 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	require.Error(t, err)
	for _, secret := range []string{"SECRETTOKEN", "SECRETALT", "https://", "music.example.com"} {
		assert.NotContains(t, err.Error(), secret, "error leaks a secret")
	}
	assert.Contains(t, err.Error(), "[redacted]", "error should keep the sanitized server message")
	assert.Contains(t, err.Error(), "no such file or directory", "error should keep the sanitized server message")
}

func TestDownloaderStreamsBodyLargerThanSniffBuffer(t *testing.T) {
	// Audio larger than sniffLen must survive the sniffing refactor intact.
	audio := strings.Repeat("AUDIOFRAGMENT", 1000) // 13 KB > 4 KB sniff buffer
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusOK, "audio/mpeg", audio, &hits)

	d, c := newTestDownloader(t, ts.Client(), 1<<20)
	url := ts.URL + "/song"
	require.NoError(t, d.fetch(context.Background(), url, cacheKey(url)), "fetch")
	data, err := os.ReadFile(c.path(cacheKey(url)))
	require.NoError(t, err)
	assert.Equal(t, audio, string(data), "cached content mismatch")
}

func newJSONFailureEnv(t *testing.T, handler http.HandlerFunc) (*testEnv, *httptest.Server) {
	t.Helper()
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = ts.Client()
		},
	), ts
}

func TestStreamFailureSurfacesInnerServerError(t *testing.T) {
	// The message embeds a token-bearing URL: the surfaced error must keep
	// the cause but drop the credentials.
	served := fmt.Sprintf(
		`{"subsonic-response":{"status":"failed","error":{"code":0,"message":"%s (GET %s)"}}}`,
		navidromeMissingFileMessage,
		"https://music.example.com/rest/stream?id=3&t=SECRETTOKEN&s=SECRETALT",
	)
	env, ts := newJSONFailureEnv(
		t,
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(served))
		},
	)

	require.NoError(
		t,
		env.p.Play(
			context.Background(),
			[]Track{
				{ID: "x", URL: ts.URL + "/x"},
			},
			0,
		),
		"Play",
	)
	waitFor(t, env.p, "playback started", func(s State) bool { return s.Playing })

	env.mpv.EndFile("error")
	st := waitFor(
		t,
		env.p,
		"inner server error",
		func(s State) bool {
			return strings.Contains(s.Error, "no such file or directory")
		},
	)
	for _, secret := range []string{"SECRETTOKEN", "SECRETALT", "https://", "music.example.com"} {
		assert.NotContains(t, st.Error, secret, "State.Error leaks a secret")
	}
	assert.True(
		t,
		strings.HasPrefix(st.Error, "playback failed: "),
		"State.Error = %q, want playback-failed prefix",
		st.Error,
	)
}

func TestFailureProbeCannotOverwriteNewerState(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var badHits atomic.Int64
	mux := http.NewServeMux()
	// Only the failing track is gated; queue-mates must serve instantly so
	// background prefetches never block on (or consume) the gate signal.
	mux.HandleFunc(
		"/bad",
		func(w http.ResponseWriter, r *http.Request) {
			badHits.Add(1)
			entered <- struct{}{}
			<-release
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(navidromeMissingFileEnvelope))
		},
	)
	mux.HandleFunc(
		"/t1",
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("AUDIO1"))
		},
	)
	mux.HandleFunc(
		"/t2",
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("AUDIO2"))
		},
	)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = ts.Client()
		},
	)

	// Track 0 fails; the diagnosis probe hangs on the gated server.
	tracks := []Track{
		{ID: "0", URL: ts.URL + "/bad"},
		{ID: "1", URL: ts.URL + "/t1"},
		{ID: "2", URL: ts.URL + "/t2"},
	}
	require.NoError(t, env.p.Play(context.Background(), tracks, 0), "Play")
	waitFor(t, env.p, "playback started", func(s State) bool { return s.Playing })
	env.mpv.EndFile("error")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "failure probe never reached the server")
	}

	// A newer load (user Next) fully lands while the probe is in flight.
	require.NoError(t, env.p.Next(context.Background()), "Next")
	waitFor(
		t,
		env.p,
		"track 1 playing",
		func(s State) bool {
			return s.Index == 1 && s.Playing && !s.Loading
		},
	)

	// Releasing the probe must not overwrite the successful newer state.
	close(release)
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		require.Empty(t, env.p.Snapshot().Error, "stale diagnosis overwrote newer state")
		time.Sleep(10 * time.Millisecond)
	}
	st := env.p.Snapshot()
	assert.Empty(t, st.Error, "newer state disturbed: %+v", st)
	assert.True(t, st.Playing, "newer state disturbed: %+v", st)
	assert.Equal(t, 1, st.Index, "newer state disturbed: %+v", st)
	assert.Equal(t, int64(1), badHits.Load(), "gated /bad hits (the probe only)")
}

func TestFailureProbeCannotOverwriteNewerQueueReplacement(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc(
		"/bad",
		func(w http.ResponseWriter, r *http.Request) {
			entered <- struct{}{}
			<-release
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(navidromeMissingFileEnvelope))
		},
	)
	mux.HandleFunc(
		"/fresh.mp3",
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("FRESH"))
		},
	)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = ts.Client()
		},
	)

	require.NoError(
		t,
		env.p.Play(
			context.Background(),
			[]Track{
				{ID: "x", URL: ts.URL + "/bad"},
			},
			0,
		),
		"Play",
	)
	waitFor(t, env.p, "playback started", func(s State) bool { return s.Playing })
	env.mpv.EndFile("error")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "failure probe never reached the server")
	}

	// Replacing the queue starts a new load; the in-flight probe is
	// cancelled and its result must never be applied.
	require.NoError(
		t,
		env.p.Play(
			context.Background(),
			[]Track{
				{ID: "f", URL: ts.URL + "/fresh.mp3"},
			},
			0,
		),
		"Play (replacement)",
	)
	waitFor(t, env.p, "replacement playing", func(s State) bool { return s.Playing && s.Index == 0 })
	close(release)
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		require.Empty(t, env.p.Snapshot().Error, "diagnosis from superseded queue leaked into new state")
		time.Sleep(10 * time.Millisecond)
	}
	st := env.p.Snapshot()
	assert.True(t, st.Playing, "replacement state disturbed: %+v", st)
	assert.Empty(t, st.Error, "replacement state disturbed: %+v", st)
}

func TestFailureProbeCancelledByStopEvent(t *testing.T) {
	// A queue-retaining Stop relies on end-file "stop" cancelling the probe.
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc(
		"/bad",
		func(w http.ResponseWriter, r *http.Request) {
			entered <- struct{}{}
			<-release
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(navidromeMissingFileEnvelope))
		},
	)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = ts.Client()
		},
	)

	require.NoError(
		t,
		env.p.Play(
			context.Background(),
			[]Track{
				{ID: "x", URL: ts.URL + "/bad"},
			},
			0,
		),
		"Play",
	)
	waitFor(t, env.p, "playback started", func(s State) bool { return s.Playing })
	env.mpv.EndFile("error")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "failure probe never reached the server")
	}

	// mpv confirms the stop (what a Stop command produces): the probe is
	// cancelled from here on.
	env.mpv.EndFile("stop")
	close(release)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		require.NotContains(t, env.p.Snapshot().Error, "no such file", "diagnosis survived an explicit stop")
		time.Sleep(10 * time.Millisecond)
	}
	assert.NotContains(t, env.p.Snapshot().Error, "no such file", "diagnosis survived an explicit stop")
}

func TestFailureProbeCancelledByPlayerStop(t *testing.T) {
	// An idle player (where mpv parks after a failed load) gets no end-file
	// "stop", so Player.Stop itself must cancel and invalidate the probe.
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc(
		"/bad",
		func(w http.ResponseWriter, r *http.Request) {
			entered <- struct{}{}
			<-release
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(navidromeMissingFileEnvelope))
		},
	)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = ts.Client()
		},
	)

	require.NoError(
		t,
		env.p.Play(
			context.Background(),
			[]Track{
				{ID: "x", URL: ts.URL + "/bad"},
			},
			0,
		),
		"Play",
	)
	waitFor(t, env.p, "playback started", func(s State) bool { return s.Playing })
	env.mpv.EndFile("error")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "failure probe never reached the server")
	}

	// The player is idle now (mpv parks there after the failed load): no
	// end-file "stop" will ever arrive, yet the user stops the session.
	require.NoError(t, env.p.Stop(context.Background()), "Stop")
	waitFor(t, env.p, "stopped", func(s State) bool { return !s.Playing && !s.Loading })
	close(release)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		require.NotContains(t, env.p.Snapshot().Error, "no such file", "late diagnosis refined a stopped session")
		time.Sleep(10 * time.Millisecond)
	}
	assert.NotContains(t, env.p.Snapshot().Error, "no such file", "late diagnosis refined a stopped session")
}

func TestCachedFileFailurePurgesAndRetriesStream(t *testing.T) {
	cacheDir := t.TempDir()
	url := "http://media.invalid/x"
	path := cacheTrack(t, cacheDir, url, "<html>login</html>")

	env := newTestPlayer(t, func(cfg *testConfig) { cfg.Opts.CacheDir = cacheDir })
	require.NoError(
		t,
		env.p.Play(
			context.Background(),
			[]Track{
				{ID: "x", URL: url},
			},
			0,
		),
		"Play",
	)
	waitFor(t, env.p, "cached file playing", func(s State) bool { return s.Playing })
	require.Equal(t, []string{path}, env.mpv.LoadFiles(), "loadfile target must be the cached path")

	env.mpv.EndFile("error")
	waitFor(t, env.p, "stream retry loaded", func(s State) bool { return env.mpv.LoadedCount() == 2 && s.Playing })
	assert.Equal(t, []string{path, url}, env.mpv.LoadFiles(), "retry must stream the same track")
	assert.Empty(t, env.p.Snapshot().Error, "a recovered failure must not stay on display")
	_, err := os.Stat(path)
	require.ErrorIs(t, err, fs.ErrNotExist, "failed cache entry not removed")
}

func TestStreamRetryFailureIsDiagnosedAndNotRetriedAgain(t *testing.T) {
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusOK, "application/json", navidromeMissingFileEnvelope, &hits)
	cacheDir := t.TempDir()
	url := ts.URL + "/x"
	path := cacheTrack(t, cacheDir, url, "NOTAUDIO")

	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = cacheDir
			cfg.Seams.client = ts.Client()
		},
	)
	require.NoError(
		t,
		env.p.Play(
			context.Background(),
			[]Track{
				{ID: "x", URL: url},
			},
			0,
		),
		"Play",
	)
	waitFor(t, env.p, "cached file playing", func(s State) bool { return s.Playing })
	env.mpv.EndFile("error")
	waitFor(t, env.p, "stream retry loaded", func(s State) bool { return env.mpv.LoadedCount() == 2 })
	require.Zero(t, hits.Load(), "a cached-file failure must not probe the remote URL")

	env.mpv.EndFile("error")
	waitFor(
		t,
		env.p,
		"diagnosed stream failure",
		func(s State) bool { return strings.Contains(s.Error, navidromeMissingFileMessage) },
	)
	assert.Equal(t, []string{path, url}, env.mpv.LoadFiles(), "a failed retry must not load again")
}

func TestStreamRetryKeepsCuedSeek(t *testing.T) {
	cacheDir := t.TempDir()
	url := "http://media.invalid/x"
	path := cacheTrack(t, cacheDir, url, "NOTAUDIO")

	env := newTestPlayer(t, func(cfg *testConfig) { cfg.Opts.CacheDir = cacheDir })
	env.mpv.SetAutoLoad(false)
	require.NoError(
		t,
		env.p.Cue(
			context.Background(),
			[]Track{
				{ID: "x", URL: url},
			},
			0,
			30,
		),
		"Cue",
	)
	waitFor(t, env.p, "cued load accepted", func(s State) bool { return s.Loading })

	env.mpv.EndFile("error")
	waitFor(t, env.p, "stream retry sent", func(s State) bool { return len(env.mpv.LoadFiles()) == 2 })
	assert.Equal(t, []string{path, url}, env.mpv.LoadFiles())
	env.mpv.LoadNow()
	waitForStateOn(
		t,
		env,
		"cued seek applied to the retry",
		func(s State) bool { return s.Playing && s.Paused && s.Position == 30 },
		func() bool { return len(env.mpv.Seeks()) == 1 },
	)
	assert.Equal(t, []float64{30}, env.mpv.Seeks())
}

func TestStreamRetryDroppedBySupersedingLoad(t *testing.T) {
	cacheDir := t.TempDir()
	q := sampleQueue("http://media.invalid", 2)
	path := cacheTrack(t, cacheDir, q[0].URL, "NOTAUDIO")

	env := newTestPlayer(t, func(cfg *testConfig) { cfg.Opts.CacheDir = cacheDir })
	require.NoError(t, env.p.Play(context.Background(), q, 0), "Play")
	waitFor(t, env.p, "cached file playing", func(s State) bool { return s.Playing })

	// Hold the Next round-trip open so the failure lands behind it: the
	// retry is queued for a load that Next has already replaced.
	env.mpv.holdReplies()
	next := make(chan error, 1)
	go func() { next <- env.p.Next(context.Background()) }()
	waitFor(t, env.p, "next load sent", func(s State) bool { return len(env.mpv.LoadFiles()) == 2 })
	env.mpv.EndFile("error")
	env.mpv.releaseReplies()
	require.NoError(t, <-next, "Next")

	waitFor(t, env.p, "next track playing", func(s State) bool { return s.Index == 1 && s.Playing })
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, []string{path, q[1].URL}, env.mpv.LoadFiles(), "a superseded retry must not load")
}

func TestCachedJSONEntryIsPurgedAndStreamsRemotely(t *testing.T) {
	// Older versions could cache a Subsonic JSON failure response as if it
	// were audio. Loading such a track must drop the poisoned entry and
	// stream the remote URL instead (where a failure is properly diagnosed).
	var hits atomic.Int64
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				_, _ = w.Write([]byte("FRESHAUDIO"))
			},
		),
	)
	t.Cleanup(ts.Close)

	cacheDir := t.TempDir()
	c, err := newAudioCache(cacheDir, 1<<20, 1<<20)
	require.NoError(t, err, "newAudioCache")
	url := ts.URL + "/x"
	key := cacheKey(url)
	storeFile(t, c, key, navidromeMissingFileEnvelope)

	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = cacheDir
			cfg.Seams.client = ts.Client()
		},
	)
	require.NoError(
		t,
		env.p.Play(
			context.Background(),
			[]Track{
				{ID: "x", URL: url},
			},
			0,
		),
		"Play",
	)
	waitFor(t, env.p, "remote stream playing", func(s State) bool { return s.Playing })
	assert.Equal(
		t,
		[]string{url},
		env.mpv.LoadFiles(),
		"loadfile target must be the remote URL (poisoned entry ignored)",
	)
	_, err = os.Stat(c.path(key))
	require.ErrorIs(t, err, fs.ErrNotExist, "poisoned cache entry not removed")
}

func TestIsJSONFile(t *testing.T) {
	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "j")
	require.NoError(t, os.WriteFile(jsonPath, []byte(navidromeMissingFileEnvelope), 0o600))
	audioPath := filepath.Join(dir, "a")
	require.NoError(
		t,
		os.WriteFile(audioPath, append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, sniffLen)...), 0o600),
	)
	assert.True(t, isJSONFile(jsonPath), "JSON file not detected")
	assert.False(t, isJSONFile(audioPath), "audio file misdetected as JSON")
	assert.False(t, isJSONFile(filepath.Join(dir, "missing")), "missing file misdetected as JSON")
}

func cacheTrack(t *testing.T, cacheDir, url, content string) string {
	t.Helper()
	c, err := newAudioCache(cacheDir, 1<<20, 1<<20)
	require.NoError(t, err, "newAudioCache")
	key := cacheKey(url)
	storeFile(t, c, key, content)
	return c.path(key)
}

func TestDownloaderContentTypeFilter(t *testing.T) {
	for _, tt := range []struct {
		contentType string
		cached      bool
	}{
		{"text/html; charset=utf-8", false},
		{"application/xhtml+xml", false},
		{"application/json", false},
		{"audio/flac", true},
		{"application/octet-stream", true},
		{"text/plain; charset=utf-8", true},
		{"", true},
	} {
		t.Run(
			tt.contentType,
			func(t *testing.T) {
				var hits atomic.Int64
				ts := jsonFailureServer(t, http.StatusOK, tt.contentType, "fLaC\x00\x00\x00\x22", &hits)
				d, c := newTestDownloader(t, ts.Client(), 1<<20)
				url := ts.URL + "/song"
				err := d.fetch(context.Background(), url, cacheKey(url))
				_, cached := c.peek(cacheKey(url))
				assert.Equal(t, tt.cached, cached, "cached")
				if tt.cached {
					require.NoError(t, err)
				} else {
					_, permanent := errors.AsType[permanentError](err)
					assert.True(t, permanent, "non-audio type must fail permanently; got %v", err)
				}
				assert.Empty(t, tmpFiles(t, c), "temporary files left behind")
			},
		)
	}
}
