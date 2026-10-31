package player

import (
	"context"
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
		mux.HandleFunc(
			path,
			func(w http.ResponseWriter, r *http.Request) {
				n.Add(1)
				_, _ = w.Write([]byte(body))
			},
		)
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

func newTestDownloader(t *testing.T, client *http.Client, maxFile int64) (*downloader, *audioCache) {
	t.Helper()
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
	}
	c, err := newAudioCache(t.TempDir(), maxFile, 1<<20)
	require.NoError(t, err, "newAudioCache")
	return &downloader{
		client:     client,
		cache:      c,
		maxFile:    maxFile,
		timeout:    2 * time.Second,
		attempts:   3,
		backoff:    time.Millisecond,
		backoffMax: 4 * time.Millisecond,
		redact:     newSanitizer(c.dir),
	}, c
}

func TestPrefetchDownloadsNextTwoTracks(t *testing.T) {
	hs := newHitServer(
		t,
		map[string]string{"/track1.mp3": "AAAACONTENT", "/track2.mp3": "BBBBCONTENT"},
	)
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = hs.Client()
		},
	)
	tracks := sampleQueue(hs.URL, 4) // tracks 1 and 2 are prefetched
	require.NoError(t, env.p.Play(context.Background(), tracks, 0))

	p1 := waitForCacheHit(t, env.p, tracks[1].URL)
	p2 := waitForCacheHit(t, env.p, tracks[2].URL)
	for path, want := range map[string]string{p1: "AAAACONTENT", p2: "BBBBCONTENT"} {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, want, string(data), "cached %s", path)
	}
	assert.Zero(t, hs.hitsFor("/track0.mp3"), "current track should not be downloaded")

	// Transition prefers the cached file.
	require.NoError(t, env.p.Next(context.Background()))
	waitFor(t, env.p, "track 1 from cache", func(s State) bool { return s.Index == 1 && s.Playing })
	loads := env.mpv.LoadFiles()
	require.GreaterOrEqual(t, len(loads), 2, "loadfile calls = %v", loads)
	assert.Equal(t, env.p.cache.path(cacheKey(tracks[1].URL)), loads[1], "transition must load the cached file")
	assert.Equal(t, int64(1), hs.hitsFor("/track1.mp3"), "prefetch only, cache hit at transition")
}

func TestPrefetchWaitsForCurrentStreamToBuffer(t *testing.T) {
	// A remote stream has the link to itself until mpv reports its demuxer
	// idle. An idle report from before the new load began belongs to the
	// previous file and must not release the hold.
	hs := newHitServer(t, map[string]string{"/track1.mp3": "S1", "/track2.mp3": "S2"})
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = hs.Client()
		},
	)
	env.mpv.SetSlowBuffer(true)
	env.mpv.SetAutoLoad(false)
	tracks := sampleQueue(hs.URL, 3)

	require.NoError(t, env.p.Play(context.Background(), tracks, 0))
	env.mpv.Buffered() // stale: the new file has not started loading yet
	env.mpv.LoadNow()
	waitFor(t, env.p, "playing", func(s State) bool { return s.Playing })
	time.Sleep(100 * time.Millisecond)
	assert.Zero(
		t,
		hs.hitsFor("/track1.mp3")+hs.hitsFor("/track2.mp3"),
		"nothing may download while the current stream is buffering",
	)

	env.mpv.Buffered()
	waitForCacheHit(t, env.p, tracks[1].URL)
	waitForCacheHit(t, env.p, tracks[2].URL)
}

func TestPrefetchStartsWhenBufferingStreamStops(t *testing.T) {
	hs := newHitServer(t, map[string]string{"/track1.mp3": "S1"})
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = hs.Client()
		},
	)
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
	mux.HandleFunc(
		"/track1.mp3",
		func(w http.ResponseWriter, r *http.Request) {
			closeOnce(firstEntered)
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte("S1"))
		},
	)
	mux.HandleFunc(
		"/track2.mp3",
		func(w http.ResponseWriter, r *http.Request) {
			secondHits.Add(1)
			_, _ = w.Write([]byte("S2"))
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
	tracks := sampleQueue(ts.URL, 3)

	require.NoError(t, env.p.Play(context.Background(), tracks, 0))
	select {
	case <-firstEntered:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "first prefetch never started")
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
	mux.HandleFunc(
		"/slow",
		func(w http.ResponseWriter, r *http.Request) {
			closeOnce(slowEntered)
			select {
			case <-gate:
			case <-r.Context().Done():
				slowCanceled.Store(true)
				return
			}
			_, _ = w.Write([]byte("SLOWDATA"))
		},
	)
	mux.HandleFunc(
		"/fast",
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("FASTDATA"))
		},
	)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = ts.Client()
			// Only the player's cancellation may end the slow request.
			cfg.Seams.tune.dlTimeout = time.Minute
		},
	)
	ctx := context.Background()

	queueA := sampleQueue(ts.URL, 4)
	queueA[1].URL = ts.URL + "/slow"
	queueA[2].URL = ts.URL + "/fast"
	require.NoError(t, env.p.Play(ctx, queueA, 0), "Play A")
	select {
	case <-slowEntered:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "slow download never started")
	}

	// Replacing the queue must cancel the in-flight prefetch generation and
	// start prefetching the new queue.
	queueB := sampleQueue(ts.URL+"-b", 2)
	queueB[1].URL = ts.URL + "/fast"
	require.NoError(t, env.p.Play(ctx, queueB, 0), "Play B")

	// The server only sees the cancellation once it notices the closed
	// connection, so the slow body stays gated until then: releasing it
	// earlier races the handler's select against that notice.
	assert.Eventually(
		t,
		slowCanceled.Load,
		3*time.Second,
		5*time.Millisecond,
		"in-flight prefetch was not cancelled on queue replacement",
	)
	close(gate) // if not cancelled, the slow body would complete now

	data, err := os.ReadFile(waitForCacheHit(t, env.p, queueB[1].URL))
	require.NoError(t, err)
	require.Equal(t, "FASTDATA", string(data), "fast prefetch")
	slowKey := env.p.cache.path(cacheKey(ts.URL + "/slow"))
	assert.NoFileExists(t, slowKey, "cancelled download must not land in the cache")
	// No tmp litter left behind.
	entries, _ := os.ReadDir(env.p.cache.tmpDir)
	assert.Empty(t, entries, "tmp dir not clean")
}

func TestCloseJoinsPrefetchAndLeavesNoTmpFiles(t *testing.T) {
	// Regression: Close must join in-flight prefetch goroutines so no .part
	// file outlives the player. The handler sends headers, so the downloader
	// opens its .part file, then stalls until the download is cancelled.
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				<-r.Context().Done()
			},
		),
	)
	t.Cleanup(ts.Close)

	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = t.TempDir()
			cfg.Seams.client = ts.Client()
		},
	)
	require.NoError(t, env.p.Play(context.Background(), sampleQueue(ts.URL, 3), 0))

	deadline := time.Now().Add(3 * time.Second)
	for {
		entries, err := os.ReadDir(env.p.cache.tmpDir)
		require.NoError(t, err, "read tmp dir")
		if len(entries) > 0 {
			break // a prefetch .part file is open
		}
		if time.Now().After(deadline) {
			require.FailNow(t, "prefetch never created a .part file")
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Close returns only after the prefetch goroutines have unwound and
	// abandoned their partial downloads.
	require.NoError(t, env.p.Close())
	entries, err := os.ReadDir(env.p.cache.tmpDir)
	require.NoError(t, err, "read tmp dir after Close")
	assert.Empty(t, entries, ".part files outlived Close")
}

func TestRetryTransientFailuresWithBackoff(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				if hits.Add(1) <= 2 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte("MUSICDATA"))
			},
		),
	)
	t.Cleanup(ts.Close)

	d, c := newTestDownloader(t, ts.Client(), 1<<20)
	url := ts.URL + "/song"
	require.NoError(t, d.fetch(context.Background(), url, cacheKey(url)))
	assert.Equal(t, int64(3), hits.Load(), "two 500s then success")
	data, err := os.ReadFile(c.path(cacheKey(url)))
	require.NoError(t, err)
	assert.Equal(t, "MUSICDATA", string(data))
}

func TestNoRetryOnPermanentFailure(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusForbidden)
			},
		),
	)
	t.Cleanup(ts.Close)

	d, c := newTestDownloader(t, ts.Client(), 1<<20)
	url := ts.URL + "/denied"
	require.ErrorContains(t, d.fetch(context.Background(), url, cacheKey(url)), "403")
	assert.Equal(t, int64(1), hits.Load(), "4xx must not retry")
	_, ok := c.peek(cacheKey(url))
	assert.False(t, ok, "failed download must not be cached")
}

func TestSizeBoundEnforcedAndNoTmpLitter(t *testing.T) {
	body := strings.Repeat("x", 20)
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(body))
			},
		),
	)
	t.Cleanup(ts.Close)

	d, c := newTestDownloader(t, ts.Client(), 8) // maxFile = 8 bytes
	url := ts.URL + "/big"
	require.ErrorContains(t, d.fetch(context.Background(), url, cacheKey(url)), "prefetch limit")
	_, ok := c.peek(cacheKey(url))
	assert.False(t, ok, "oversized download must not be cached")
	entries, _ := os.ReadDir(c.tmpDir)
	assert.Empty(t, entries, "tmp dir not clean")
}

func TestDownloaderRedactsURLFromNetworkErrors(t *testing.T) {
	d, _ := newTestDownloader(t, nil, 1<<20)
	url := "http://127.0.0.1:1/stream?token=SECRET123"
	err := d.fetch(context.Background(), url, cacheKey(url))
	require.Error(t, err, "expected network error")
	assert.NotContains(t, err.Error(), "SECRET123")
	assert.NotContains(t, err.Error(), "127.0.0.1")
	assert.Contains(t, err.Error(), "[redacted]")
}

func TestCacheHitSkipsRedownload(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/x" {
					hits.Add(1)
				}
				_, _ = w.Write([]byte("ONCE"))
			},
		),
	)
	t.Cleanup(ts.Close)

	// Pre-populate the cache the way a previous session would have.
	cacheDir := t.TempDir()
	c, err := newAudioCache(cacheDir, 1<<20, 1<<30)
	require.NoError(t, err, "newAudioCache")
	url := ts.URL + "/x"
	key := cacheKey(url)
	tmp := c.newTmpFile(key)
	writeFile(t, tmp, "ONCE")
	require.NoError(t, c.finalize(key, tmp), "finalize")
	hits.Add(1) // the pre-session download; only /x hits matter

	// The player must skip the download and prefer the cached file at every
	// transition onto that track.
	env := newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Opts.CacheDir = cacheDir
			cfg.Seams.client = ts.Client()
		},
	)
	tracks := sampleQueue(ts.URL, 3)
	tracks[1].URL = url
	require.NoError(t, env.p.Play(context.Background(), tracks, 0))
	path := waitForCacheHit(t, env.p, url) // still there
	assert.Equal(t, int64(1), hits.Load(), "already cached, no redownload")
	require.NoError(t, env.p.Next(context.Background()))
	waitFor(t, env.p, "track 1 from cache", func(s State) bool { return s.Index == 1 && s.Playing })
	loads := env.mpv.LoadFiles()
	require.GreaterOrEqual(t, len(loads), 2, "loads = %v", loads)
	assert.Equal(t, path, loads[1], "transition should load the cached file")
	assert.Equal(t, int64(1), hits.Load(), "hits after transition")
}

func TestPrefetchExhaustedRetriesRecordedAsSilentFailure(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
			},
		),
	)
	t.Cleanup(ts.Close)

	d, c := newTestDownloader(t, ts.Client(), 1<<20)
	url := ts.URL + "/flaky"
	require.ErrorContains(t, d.fetch(context.Background(), url, cacheKey(url)), "503")
	assert.Equal(t, int64(d.attempts), hits.Load(), "all attempts used")
	_, ok := c.peek(cacheKey(url))
	assert.False(t, ok, "nothing should be cached")
}

func closeOnce(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}
