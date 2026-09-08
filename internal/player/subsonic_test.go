package player

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// navidromeMissingFileEnvelope is the real-world shape the server returns
// for a track whose file vanished from disk.
const navidromeMissingFileEnvelope = `{"subsonic-response":{"status":"failed","error":{"code":0,"message":"Internal Server Error: open /music/music/3OH!3/Streets of Gold/13 See You Go.flac: no such file or directory"}}}`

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
			wantMsg: "Internal Server Error: open /music/music/3OH!3/Streets of Gold/13 See You Go.flac: no such file or directory",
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
		t.Run(tt.name, func(t *testing.T) {
			msg, ok := subsonicFailureMessage([]byte(tt.body))
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (msg=%q)", ok, tt.wantOK, msg)
			}
			if ok && msg != tt.wantMsg {
				t.Errorf("msg = %q, want %q", msg, tt.wantMsg)
			}
		})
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
		if got := isJSONHead([]byte(tt.head)); got != tt.want {
			t.Errorf("isJSONHead(%q) = %v, want %v", tt.head, got, tt.want)
		}
	}
}

// ---- prefetch path: JSON failures are never cached ----

func jsonFailureServer(t *testing.T, status int, contentType, body string, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestDownloaderRefusesToCacheSubsonicJSONFailure(t *testing.T) {
	const inner = "Internal Server Error: open /music/13 See You Go.flac: no such file or directory"
	body := fmt.Sprintf(`{"subsonic-response":{"status":"failed","error":{"code":0,"message":%q}}}`, inner)
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusOK, "application/json", body, &hits)

	d, c := newTestDownloader(t, ts.Client(), 1<<20, 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	if err == nil || !strings.Contains(err.Error(), inner) {
		t.Fatalf("err = %v, want inner server error containing %q", err, inner)
	}
	var perm permanentError
	if !errors.As(err, &perm) {
		t.Errorf("JSON failure must be permanent (no retry); got %T", err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("hits = %d, want 1 (permanent failure must not retry)", n)
	}
	if _, ok := c.peek(cacheKey(url)); ok {
		t.Error("JSON failure response must not be cached")
	}
	if entries, _ := os.ReadDir(c.tmpDir); len(entries) != 0 {
		t.Errorf("tmp dir not clean: %v", entries)
	}
}

func TestDownloaderSniffsJSONDespiteAudioContentType(t *testing.T) {
	const inner = "open /music/missing.flac: no such file or directory"
	body := fmt.Sprintf(`{"subsonic-response":{"status":"failed","error":{"code":0,"message":%q}}}`, inner)
	var hits atomic.Int64
	// A lying content type: the body sniff must still catch the envelope.
	ts := jsonFailureServer(t, http.StatusOK, "audio/mpeg", body, &hits)

	d, c := newTestDownloader(t, ts.Client(), 1<<20, 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	if err == nil || !strings.Contains(err.Error(), inner) {
		t.Fatalf("err = %v, want inner server error %q", err, inner)
	}
	if _, ok := c.peek(cacheKey(url)); ok {
		t.Error("JSON failure response must not be cached")
	}
}

func TestDownloaderRejectsNonEnvelopeJSONWithoutEchoingIt(t *testing.T) {
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusOK, "application/json", `{"secretGatewayField":"TOPSECRETBODY"}`, &hits)

	d, c := newTestDownloader(t, ts.Client(), 1<<20, 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	if err == nil || !strings.Contains(err.Error(), "JSON instead of audio") {
		t.Fatalf("err = %v, want generic JSON-not-audio error", err)
	}
	if strings.Contains(err.Error(), "TOPSECRETBODY") || strings.Contains(err.Error(), "secretGatewayField") {
		t.Errorf("arbitrary non-Subsonic body must not be echoed: %v", err)
	}
	if _, ok := c.peek(cacheKey(url)); ok {
		t.Error("JSON response must not be cached")
	}
}

func TestDownloaderSurfacesInnerErrorOnNon200JSON(t *testing.T) {
	const inner = "downloader failed: file disappeared"
	body := fmt.Sprintf(`{"subsonic-response":{"status":"failed","error":{"code":0,"message":%q}}}`, inner)
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusInternalServerError, "application/json", body, &hits)

	d, c := newTestDownloader(t, ts.Client(), 1<<20, 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	if err == nil || !strings.Contains(err.Error(), inner) {
		t.Fatalf("err = %v, want inner server error %q", err, inner)
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("err = %v, want HTTP status in message", err)
	}
	var trans transientError
	if !errors.As(err, &trans) {
		t.Errorf("500 with JSON body must stay transient (retryable); got %T", err)
	}
	if n := hits.Load(); n != int64(d.attempts) {
		t.Errorf("hits = %d, want %d", n, d.attempts)
	}
	if _, ok := c.peek(cacheKey(url)); ok {
		t.Error("failure response must not be cached")
	}
}

func TestDownloaderRedactsSecretsInServerFailureMessage(t *testing.T) {
	// A hostile or sloppy server message that echoes the authenticated
	// request URL: tokens must never reach the error text.
	inner := "Internal Server Error: Get \"https://music.example.com/rest/stream?id=3&t=SECRETTOKEN&s=SECRETALT\": open /music/x.flac: no such file or directory"
	body := fmt.Sprintf(`{"subsonic-response":{"status":"failed","error":{"code":0,"message":%q}}}`, inner)
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusOK, "application/json", body, &hits)

	d, _ := newTestDownloader(t, ts.Client(), 1<<20, 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, secret := range []string{"SECRETTOKEN", "SECRETALT", "https://", "music.example.com"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaks %q: %v", secret, err)
		}
	}
	if !strings.Contains(err.Error(), "[redacted]") || !strings.Contains(err.Error(), "no such file or directory") {
		t.Errorf("error should keep the sanitized server message: %v", err)
	}
}

func TestDownloaderStreamsBodyLargerThanSniffBuffer(t *testing.T) {
	// Audio larger than sniffLen must survive the sniffing refactor intact.
	audio := strings.Repeat("AUDIOFRAGMENT", 1000) // 13 KB > 4 KB sniff buffer
	var hits atomic.Int64
	ts := jsonFailureServer(t, http.StatusOK, "audio/mpeg", audio, &hits)

	d, c := newTestDownloader(t, ts.Client(), 1<<20, 1<<20)
	url := ts.URL + "/song"
	if err := d.fetch(context.Background(), url, cacheKey(url)); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	data, err := os.ReadFile(c.path(cacheKey(url)))
	if err != nil || string(data) != audio {
		t.Errorf("cached content mismatch (%d bytes, err %v); want %d bytes", len(data), err, len(audio))
	}
}

// ---- player path: a failed direct stream is diagnosed in the background ----

func newJSONFailureEnv(t *testing.T, handler http.HandlerFunc) (*testEnv, *httptest.Server) {
	t.Helper()
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = ts.Client()
	})
	return env, ts
}

func TestStreamFailureSurfacesInnerServerError(t *testing.T) {
	inner := `Internal Server Error: open /music/music/3OH!3/Streets of Gold/13 See You Go.flac: no such file or directory`
	// The message embeds a token-bearing URL: the surfaced error must keep
	// the cause but drop the credentials.
	served := fmt.Sprintf(`{"subsonic-response":{"status":"failed","error":{"code":0,"message":"%s (GET https://music.example.com/rest/stream?id=3&t=SECRETTOKEN&s=SECRETALT)"}}}`, inner)
	env, ts := newJSONFailureEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(served))
	})

	if err := env.p.Play(context.Background(), []Track{{ID: "x", URL: ts.URL + "/x"}}, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playback started", func(s State) bool { return s.Playing })

	env.mpv.EndFile("error")
	st := waitFor(t, env.p, "inner server error", func(s State) bool {
		return strings.Contains(s.Error, "no such file or directory")
	})
	for _, secret := range []string{"SECRETTOKEN", "SECRETALT", "https://", "music.example.com"} {
		if strings.Contains(st.Error, secret) {
			t.Errorf("State.Error leaks %q: %q", secret, st.Error)
		}
	}
	if !strings.HasPrefix(st.Error, "playback failed: ") {
		t.Errorf("State.Error = %q, want playback-failed prefix", st.Error)
	}
}

func TestFailureProbeCannotOverwriteNewerState(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var badHits atomic.Int64
	mux := http.NewServeMux()
	// Only the failing track is gated; queue-mates must serve instantly so
	// background prefetches never block on (or consume) the gate signal.
	mux.HandleFunc("/bad", func(w http.ResponseWriter, r *http.Request) {
		badHits.Add(1)
		entered <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(navidromeMissingFileEnvelope))
	})
	mux.HandleFunc("/t1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("AUDIO1"))
	})
	mux.HandleFunc("/t2", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("AUDIO2"))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = ts.Client()
	})

	// Track 0 fails; the diagnosis probe hangs on the gated server.
	tracks := []Track{
		{ID: "0", URL: ts.URL + "/bad"},
		{ID: "1", URL: ts.URL + "/t1"},
		{ID: "2", URL: ts.URL + "/t2"},
	}
	if err := env.p.Play(context.Background(), tracks, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playback started", func(s State) bool { return s.Playing })
	env.mpv.EndFile("error")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("failure probe never reached the server")
	}

	// A newer load (user Next) fully lands while the probe is in flight.
	if err := env.p.Next(context.Background()); err != nil {
		t.Fatalf("Next: %v", err)
	}
	waitFor(t, env.p, "track 1 playing", func(s State) bool {
		return s.Index == 1 && s.Playing && !s.Loading
	})

	// Releasing the probe must not overwrite the successful newer state.
	close(release)
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if st := env.p.Snapshot(); st.Error != "" {
			t.Fatalf("stale diagnosis overwrote newer state: %q", st.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := env.p.Snapshot(); st.Error != "" || !st.Playing || st.Index != 1 {
		t.Errorf("newer state disturbed: %+v", st)
	}
	if n := badHits.Load(); n != 1 {
		t.Errorf("gated /bad hits = %d, want 1 (the probe only)", n)
	}
}

func TestFailureProbeCannotOverwriteNewerQueueReplacement(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/bad", func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(navidromeMissingFileEnvelope))
	})
	mux.HandleFunc("/fresh.mp3", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("FRESH"))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = ts.Client()
	})

	if err := env.p.Play(context.Background(), []Track{{ID: "x", URL: ts.URL + "/bad"}}, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playback started", func(s State) bool { return s.Playing })
	env.mpv.EndFile("error")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("failure probe never reached the server")
	}

	// Replacing the queue starts a new load; the in-flight probe is
	// cancelled and its result must never be applied.
	if err := env.p.Play(context.Background(), []Track{{ID: "f", URL: ts.URL + "/fresh.mp3"}}, 0); err != nil {
		t.Fatalf("Play (replacement): %v", err)
	}
	waitFor(t, env.p, "replacement playing", func(s State) bool { return s.Playing && s.Index == 0 })
	close(release)
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if st := env.p.Snapshot(); st.Error != "" {
			t.Fatalf("diagnosis from superseded queue leaked into new state: %q", st.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := env.p.Snapshot(); !st.Playing || st.Error != "" {
		t.Errorf("replacement state disturbed: %+v", st)
	}
}

// TestFailureProbeCancelledByStopEvent pins the contract a queue-retaining
// Stop relies on: once mpv reports end-file "stop", an in-flight failure
// diagnosis is cancelled and must never refine the displayed error.
func TestFailureProbeCancelledByStopEvent(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/bad", func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(navidromeMissingFileEnvelope))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = ts.Client()
	})

	if err := env.p.Play(context.Background(), []Track{{ID: "x", URL: ts.URL + "/bad"}}, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playback started", func(s State) bool { return s.Playing })
	env.mpv.EndFile("error")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("failure probe never reached the server")
	}

	// mpv confirms the stop (what a Stop command produces): the probe is
	// cancelled from here on.
	env.mpv.EndFile("stop")
	close(release)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if st := env.p.Snapshot(); strings.Contains(st.Error, "no such file") {
			t.Fatalf("diagnosis survived an explicit stop: %q", st.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := env.p.Snapshot(); strings.Contains(st.Error, "no such file") {
		t.Errorf("diagnosis survived an explicit stop: %q", st.Error)
	}
}

// TestFailureProbeCancelledByPlayerStop covers what the end-file event
// cannot: stopping an already-idle player (mpv parks there after a failed
// load) never produces an end-file "stop", so Player.Stop itself must cancel
// the in-flight diagnosis and invalidate its sequence — a result that already
// raced past cancellation must not refine the error of a stopped session.
func TestFailureProbeCancelledByPlayerStop(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/bad", func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(navidromeMissingFileEnvelope))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = ts.Client()
	})

	if err := env.p.Play(context.Background(), []Track{{ID: "x", URL: ts.URL + "/bad"}}, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "playback started", func(s State) bool { return s.Playing })
	env.mpv.EndFile("error")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("failure probe never reached the server")
	}

	// The player is idle now (mpv parks there after the failed load): no
	// end-file "stop" will ever arrive, yet the user stops the session.
	if err := env.p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitFor(t, env.p, "stopped", func(s State) bool { return !s.Playing && !s.Loading })
	close(release)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if st := env.p.Snapshot(); strings.Contains(st.Error, "no such file") {
			t.Fatalf("late diagnosis refined a stopped session: %q", st.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := env.p.Snapshot(); strings.Contains(st.Error, "no such file") {
		t.Errorf("late diagnosis refined a stopped session: %q", st.Error)
	}
}

func TestFailureProbeNotStartedForCachedFile(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("CACHEDAUDIO"))
	}))
	t.Cleanup(ts.Close)

	// Pre-populate the cache so the transition uses the local file.
	cacheDir := t.TempDir()
	c, err := newAudioCache(cacheDir, 1<<20, 1<<20)
	if err != nil {
		t.Fatalf("newAudioCache: %v", err)
	}
	url := ts.URL + "/x"
	key := cacheKey(url)
	tmp, err := c.newTmpFile(key)
	if err != nil {
		t.Fatalf("newTmpFile: %v", err)
	}
	writeFile(t, tmp, "CACHEDAUDIO")
	if err := c.finalize(key, tmp); err != nil {
		t.Fatalf("finalize: %v", err)
	}

	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = cacheDir
		cfg.Seams.client = ts.Client()
	})
	if err := env.p.Play(context.Background(), []Track{{ID: "x", URL: url}}, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "cached file playing", func(s State) bool { return s.Playing })
	if loads := env.mpv.LoadFiles(); len(loads) != 1 || loads[0] != c.path(key) {
		t.Fatalf("loadfile target = %v, want cached path", loads)
	}

	env.mpv.EndFile("error")
	waitFor(t, env.p, "generic playback failure", func(s State) bool { return s.Error != "" })
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if n := hits.Load(); n > 0 { // no runtime request may hit the server
			t.Fatalf("cached-file failure must not probe the remote URL (hits=%d)", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCachedJSONEntryIsPurgedAndStreamsRemotely(t *testing.T) {
	// Older versions could cache a Subsonic JSON failure response as if it
	// were audio. Loading such a track must drop the poisoned entry and
	// stream the remote URL instead (where a failure is properly diagnosed).
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("FRESHAUDIO"))
	}))
	t.Cleanup(ts.Close)

	cacheDir := t.TempDir()
	c, err := newAudioCache(cacheDir, 1<<20, 1<<20)
	if err != nil {
		t.Fatalf("newAudioCache: %v", err)
	}
	url := ts.URL + "/x"
	key := cacheKey(url)
	tmp, err := c.newTmpFile(key)
	if err != nil {
		t.Fatalf("newTmpFile: %v", err)
	}
	writeFile(t, tmp, navidromeMissingFileEnvelope)
	if err := c.finalize(key, tmp); err != nil {
		t.Fatalf("finalize: %v", err)
	}

	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = cacheDir
		cfg.Seams.client = ts.Client()
	})
	if err := env.p.Play(context.Background(), []Track{{ID: "x", URL: url}}, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, env.p, "remote stream playing", func(s State) bool { return s.Playing })
	loads := env.mpv.LoadFiles()
	if len(loads) != 1 || loads[0] != url {
		t.Errorf("loadfile target = %v, want the remote URL (poisoned entry ignored)", loads)
	}
	if _, err := os.Stat(c.path(key)); !os.IsNotExist(err) {
		t.Errorf("poisoned cache entry not removed: %v", err)
	}
}

func TestIsJSONFile(t *testing.T) {
	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "j")
	if err := os.WriteFile(jsonPath, []byte(navidromeMissingFileEnvelope), 0o600); err != nil {
		t.Fatal(err)
	}
	audioPath := filepath.Join(dir, "a")
	if err := os.WriteFile(audioPath, append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, sniffLen)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if !isJSONFile(jsonPath) {
		t.Error("JSON file not detected")
	}
	if isJSONFile(audioPath) {
		t.Error("audio file misdetected as JSON")
	}
	if isJSONFile(filepath.Join(dir, "missing")) {
		t.Error("missing file misdetected as JSON")
	}
}
