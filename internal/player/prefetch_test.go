package player

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hitServer serves fixed bodies for paths and counts requests.
type hitServer struct {
	*httptest.Server
	hits map[string]*atomic.Int64
}

func newHitServer(t *testing.T, bodies map[string]string) *hitServer {
	t.Helper()
	hs := &hitServer{hits: map[string]*atomic.Int64{}}
	mux := http.NewServeMux()
	for path, body := range bodies {
		n := &atomic.Int64{}
		hs.hits[path] = n
		b := body
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			_, _ = w.Write([]byte(b))
		})
	}
	hs.Server = httptest.NewServer(mux)
	t.Cleanup(hs.Server.Close)
	return hs
}

func (hs *hitServer) hitsFor(path string) int64 {
	if n, ok := hs.hits[path]; ok {
		return n.Load()
	}
	return 0
}

func newTestDownloader(t *testing.T, client *http.Client, maxFile, maxTotal int64) (*downloader, *audioCache) {
	t.Helper()
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
	}
	c, err := newAudioCache(t.TempDir(), maxFile, maxTotal)
	if err != nil {
		t.Fatalf("newAudioCache: %v", err)
	}
	d := &downloader{
		client:     client,
		cache:      c,
		maxFile:    maxFile,
		timeout:    2 * time.Second,
		attempts:   3,
		backoff:    time.Millisecond,
		backoffMax: 4 * time.Millisecond,
		redact:     newSanitizer(c.dir),
	}
	return d, c
}

func TestPrefetchDownloadsNextTwoTracks(t *testing.T) {
	hs := newHitServer(t, map[string]string{
		"/track1.mp3": "AAAACONTENT", "/track2.mp3": "BBBBCONTENT",
	})
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = hs.Client()
	})
	tracks := sampleQueue(hs.URL, 4) // tracks 1 and 2 are prefetched
	if err := env.p.Play(context.Background(), tracks, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}

	p1 := waitForCacheHit(t, env.p, tracks[1].URL)
	p2 := waitForCacheHit(t, env.p, tracks[2].URL)
	for path, want := range map[string]string{p1: "AAAACONTENT", p2: "BBBBCONTENT"} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Errorf("cached %s = %q, %v; want %q", path, data, err, want)
		}
	}
	if n := hs.hitsFor("/track0.mp3"); n != 0 {
		t.Errorf("current track should not be downloaded, hits=%d", n)
	}

	// Transition prefers the cached file.
	if err := env.p.Next(context.Background()); err != nil {
		t.Fatalf("Next: %v", err)
	}
	waitFor(t, env.p, "track 1 from cache", func(s State) bool {
		return s.Index == 1 && s.Playing
	})
	loads := env.mpv.LoadFiles()
	if len(loads) < 2 {
		t.Fatalf("loadfile calls = %v", loads)
	}
	wantPath := env.p.cache.path(cacheKey(tracks[1].URL))
	if loads[1] != wantPath {
		t.Errorf("transition loaded %q, want cached %q", loads[1], wantPath)
	}
	if n := hs.hitsFor("/track1.mp3"); n != 1 {
		t.Errorf("track1 hits = %d, want 1 (prefetch only, cache hit at transition)", n)
	}
}

// TestPrefetchWaitsForCurrentStreamToBuffer: a remote stream has the link to
// itself until mpv reports its demuxer idle. A demuxer-idle report that
// arrives before mpv has begun the new load belongs to the previous file and
// must not release the hold.
func TestPrefetchWaitsForCurrentStreamToBuffer(t *testing.T) {
	hs := newHitServer(t, map[string]string{"/track1.mp3": "S1", "/track2.mp3": "S2"})
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = hs.Client()
	})
	env.mpv.SetSlowBuffer(true)
	env.mpv.SetAutoLoad(false)
	tracks := sampleQueue(hs.URL, 3)

	require.NoError(t, env.p.Play(context.Background(), tracks, 0))
	env.mpv.Buffered() // stale: the new file has not started loading yet
	env.mpv.LoadNow()
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	time.Sleep(100 * time.Millisecond)
	assert.Zero(t, hs.hitsFor("/track1.mp3")+hs.hitsFor("/track2.mp3"),
		"nothing may download while the current stream is buffering")

	env.mpv.Buffered()
	waitForCacheHit(t, env.p, tracks[1].URL)
	waitForCacheHit(t, env.p, tracks[2].URL)
}

func TestPrefetchStartsWhenBufferingStreamStops(t *testing.T) {
	hs := newHitServer(t, map[string]string{"/track1.mp3": "S1"})
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = hs.Client()
	})
	env.mpv.SetSlowBuffer(true)
	tracks := sampleQueue(hs.URL, 2)

	require.NoError(t, env.p.Play(context.Background(), tracks, 0))
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	require.NoError(t, env.p.Stop(context.Background()))
	waitForCacheHit(t, env.p, tracks[1].URL)
}

func TestPrefetchDownloadsOneTrackAtATime(t *testing.T) {
	gate := make(chan struct{})
	firstEntered := make(chan struct{})
	var secondHits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/track1.mp3", func(w http.ResponseWriter, r *http.Request) {
		closeOnce(firstEntered)
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte("S1"))
	})
	mux.HandleFunc("/track2.mp3", func(w http.ResponseWriter, r *http.Request) {
		secondHits.Add(1)
		_, _ = w.Write([]byte("S2"))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = ts.Client()
	})
	tracks := sampleQueue(ts.URL, 3)

	require.NoError(t, env.p.Play(context.Background(), tracks, 0))
	select {
	case <-firstEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("first prefetch never started")
	}
	time.Sleep(100 * time.Millisecond)
	assert.Zero(t, secondHits.Load(), "the second track must wait for the first")

	close(gate)
	waitForCacheHit(t, env.p, tracks[1].URL)
	waitForCacheHit(t, env.p, tracks[2].URL)
}

func TestPrefetchCancelledOnQueueReplacement(t *testing.T) {
	gate := make(chan struct{})
	slowEntered := make(chan struct{}, 1)
	var slowCanceled atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		closeOnce(slowEntered)
		select {
		case <-gate:
		case <-r.Context().Done():
			slowCanceled.Store(true)
			return
		}
		_, _ = w.Write([]byte("SLOWDATA"))
	})
	mux.HandleFunc("/fast", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("FASTDATA"))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = ts.Client()
	})
	ctx := context.Background()

	queueA := sampleQueue(ts.URL, 4)
	queueA[1].URL = ts.URL + "/slow"
	queueA[2].URL = ts.URL + "/fast"
	if err := env.p.Play(ctx, queueA, 0); err != nil {
		t.Fatalf("Play A: %v", err)
	}
	select {
	case <-slowEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("slow download never started")
	}

	// Replacing the queue must cancel the in-flight prefetch generation and
	// start prefetching the new queue.
	queueB := sampleQueue(ts.URL+"-b", 2)
	queueB[1].URL = ts.URL + "/fast"
	if err := env.p.Play(ctx, queueB, 0); err != nil {
		t.Fatalf("Play B: %v", err)
	}
	close(gate) // if not cancelled, the slow body would complete now

	fastPath := waitForCacheHit(t, env.p, queueB[1].URL)
	data, err := os.ReadFile(fastPath)
	if err != nil || string(data) != "FASTDATA" {
		t.Fatalf("fast prefetch = %q, %v", data, err)
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if slowCanceled.Load() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !slowCanceled.Load() {
		t.Error("in-flight prefetch was not cancelled on queue replacement")
	}
	slowKey := env.p.cache.path(cacheKey(ts.URL + "/slow"))
	if _, statErr := os.Stat(slowKey); !os.IsNotExist(statErr) {
		t.Errorf("cancelled download must not land in the cache: %v", statErr)
	}
	// No tmp litter left behind.
	entries, _ := os.ReadDir(env.p.cache.tmpDir)
	if len(entries) != 0 {
		t.Errorf("tmp dir not clean: %v", entries)
	}
}

// Regression: Close must join in-flight prefetch goroutines (bounded by the
// downloader's context cancellation) so no .part file outlives the player.
func TestCloseJoinsPrefetchAndLeavesNoTmpFiles(t *testing.T) {
	// The handler sends headers (so the downloader opens its .part file) and
	// then stalls until the download context is cancelled — the body never
	// completes on its own during the test.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(ts.Close)

	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = t.TempDir()
		cfg.Seams.client = ts.Client()
	})
	if err := env.p.Play(context.Background(), sampleQueue(ts.URL, 3), 0); err != nil {
		t.Fatalf("Play: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		entries, err := os.ReadDir(env.p.cache.tmpDir)
		if err != nil {
			t.Fatalf("read tmp dir: %v", err)
		}
		if len(entries) > 0 {
			break // a prefetch .part file is open
		}
		if time.Now().After(deadline) {
			t.Fatal("prefetch never created a .part file")
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Close returns only after the prefetch goroutines have unwound and
	// abandoned their partial downloads.
	if err := env.p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	entries, err := os.ReadDir(env.p.cache.tmpDir)
	if err != nil {
		t.Fatalf("read tmp dir after Close: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf(".part files outlived Close: %v", entries)
	}
}

func TestRetryTransientFailuresWithBackoff(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("MUSICDATA"))
	}))
	t.Cleanup(ts.Close)

	d, c := newTestDownloader(t, ts.Client(), 1<<20, 1<<20)
	url := ts.URL + "/song"
	err := d.fetch(context.Background(), url, cacheKey(url))
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got := hits.Load(); got != 3 {
		t.Errorf("hits = %d, want 3 (two 500s then success)", got)
	}
	data, err := os.ReadFile(c.path(cacheKey(url)))
	if err != nil || string(data) != "MUSICDATA" {
		t.Errorf("cached content = %q, %v", data, err)
	}
}

func TestNoRetryOnPermanentFailure(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(ts.Close)

	d, c := newTestDownloader(t, ts.Client(), 1<<20, 1<<20)
	url := ts.URL + "/denied"
	err := d.fetch(context.Background(), url, cacheKey(url))
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v, want HTTP 403", err)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("hits = %d, want 1 (4xx must not retry)", got)
	}
	if _, ok := c.peek(cacheKey(url)); ok {
		t.Error("failed download must not be cached")
	}
}

func TestSizeBoundEnforcedAndNoTmpLitter(t *testing.T) {
	body := strings.Repeat("x", 20)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)

	d, c := newTestDownloader(t, ts.Client(), 8, 1<<20) // maxFile = 8 bytes
	url := ts.URL + "/big"
	err := d.fetch(context.Background(), url, cacheKey(url))
	if err == nil || !strings.Contains(err.Error(), "prefetch limit") {
		t.Fatalf("err = %v, want prefetch limit error", err)
	}
	if _, ok := c.peek(cacheKey(url)); ok {
		t.Error("oversized download must not be cached")
	}
	entries, _ := os.ReadDir(c.tmpDir)
	if len(entries) != 0 {
		t.Errorf("tmp dir not clean: %v", entries)
	}
}

func TestDownloaderRedactsURLFromNetworkErrors(t *testing.T) {
	d, _ := newTestDownloader(t, nil, 1<<20, 1<<20)
	secret := "token=SECRET123"
	url := "http://127.0.0.1:1/stream?" + secret
	err := d.fetch(context.Background(), url, cacheKey(url))
	if err == nil {
		t.Fatal("expected network error")
	}
	if strings.Contains(err.Error(), "SECRET123") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("network error leaks URL: %v", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("network error should contain redaction marker: %v", err)
	}
}

func TestCacheHitSkipsRedownload(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/x" {
			hits.Add(1)
		}
		_, _ = w.Write([]byte("ONCE"))
	}))
	t.Cleanup(ts.Close)

	// Pre-populate the cache the way a previous session would have.
	cacheDir := t.TempDir()
	c, err := newAudioCache(cacheDir, 1<<20, 1<<30)
	if err != nil {
		t.Fatalf("newAudioCache: %v", err)
	}
	url := ts.URL + "/x"
	key := cacheKey(url)
	tmp, err := c.newTmpFile(key)
	if err != nil {
		t.Fatalf("newTmpFile: %v", err)
	}
	writeFile(t, tmp, "ONCE")
	if err := c.finalize(key, tmp); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	hits.Add(1) // the pre-session download
	// (other tracks will be prefetched by the player; only /x hits matter)

	// The player must skip the download and prefer the cached file at every
	// transition onto that track.
	env := newTestPlayer(t, func(cfg *testConfig) {
		cfg.Opts.CacheDir = cacheDir
		cfg.Seams.client = ts.Client()
	})
	tracks := sampleQueue(ts.URL, 3)
	tracks[1].URL = url
	if err := env.p.Play(context.Background(), tracks, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	path := waitForCacheHit(t, env.p, url) // still there
	if got := hits.Load(); got != 1 {
		t.Errorf("hits = %d, want 1 (already cached, no redownload)", got)
	}
	if err := env.p.Next(context.Background()); err != nil {
		t.Fatalf("Next: %v", err)
	}
	waitFor(t, env.p, "track 1 from cache", func(s State) bool {
		return s.Index == 1 && s.Playing
	})
	loads := env.mpv.LoadFiles()
	if len(loads) < 2 || loads[1] != path {
		t.Errorf("transition should load cached file %q, loads = %v", path, loads)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("hits after transition = %d, want 1", got)
	}
}

func TestPrefetchExhaustedRetriesRecordedAsSilentFailure(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(ts.Close)

	d, c := newTestDownloader(t, ts.Client(), 1<<20, 1<<20)
	url := ts.URL + "/flaky"
	err := d.fetch(context.Background(), url, cacheKey(url))
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("err = %v, want 503", err)
	}
	if got := hits.Load(); got != int64(d.attempts) {
		t.Errorf("hits = %d, want %d (all attempts used)", got, d.attempts)
	}
	if _, ok := c.peek(cacheKey(url)); ok {
		t.Error("nothing should be cached")
	}
}

func closeOnce(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

var _ = fmt.Sprintf // keep fmt for sampleQueue in player_test builds
