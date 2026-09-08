package player

// Integration smoke tests against a REAL mpv executable (no audio device:
// --ao=null is injected through the seams). They exercise the production
// path end to end: exec'd mpv, a real unix IPC socket, request/reply
// correlation, observed properties, natural EOF, queue transitions on real
// audio served over HTTP, disk prefetch with cache hits, and process
// teardown. Skipped when no mpv binary is available (GMUSIC_TEST_MPV
// overrides the name/path; also skipped in -short mode).

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func requireMPV(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping real-mpv integration in -short mode")
	}
	exe := os.Getenv("GMUSIC_TEST_MPV")
	if exe == "" {
		exe = "mpv"
	}
	path, err := exec.LookPath(exe)
	if err != nil {
		t.Skipf("mpv not available, skipping integration test: %v", err)
	}
	return path
}

// wavPCM renders a mono 16-bit 8kHz sine WAV of the given duration.
func wavPCM(seconds, freq float64) []byte {
	const rate = 8000
	n := int(seconds * rate)
	buf := &bytes.Buffer{}
	le16 := func(v uint16) { _ = binary.Write(buf, binary.LittleEndian, v) }
	le32 := func(v uint32) { _ = binary.Write(buf, binary.LittleEndian, v) }
	buf.WriteString("RIFF")
	le32(uint32(36 + n*2))
	buf.WriteString("WAVEfmt ")
	le32(16)
	le16(1)                 // PCM
	le16(1)                 // mono
	le32(rate)              // sample rate
	le32(rate * 2)          // byte rate
	le16(2)                 // block align
	le16(16)                // bits per sample
	buf.WriteString("data") //nolint:revive // RIFF chunk id
	le32(uint32(n * 2))
	for i := range n {
		v := int16(8000 * math.Sin(2*math.Pi*freq*float64(i)/rate))
		le16(uint16(v))
	}
	return buf.Bytes()
}

func newIntegrationPlayer(t *testing.T, opts Options) *Player {
	t.Helper()
	opts.MPVPath = requireMPV(t)
	if opts.CacheDir == "" {
		opts.CacheDir = t.TempDir()
	}
	s := defaultSeams(defaultTuning())
	s.extraArgs = []string{"--ao=null"} // no audio device needed
	p, err := newPlayer(context.Background(), opts, s)
	if err != nil {
		t.Fatalf("newPlayer (real mpv): %v", err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func TestIntegrationPlayPauseVolumeNextEOFTeardown(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		switch r.URL.Path {
		case "/a":
			_, _ = w.Write(wavPCM(1.2, 440))
		case "/b":
			_, _ = w.Write(wavPCM(1.5, 550))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	p := newIntegrationPlayer(t, Options{CacheDir: t.TempDir(), Volume: 0}) // 0 = muted: saved mute must survive restart
	tracks := []Track{
		{ID: "a", Title: "A", URL: ts.URL + "/a"},
		{ID: "b", Title: "B", URL: ts.URL + "/b"},
	}
	ctx := context.Background()

	// Play: real mpv loads over HTTP and reports progress via IPC.
	if err := p.Play(ctx, tracks, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, p, "playback started and advancing", func(s State) bool {
		return s.Playing && !s.Loading && s.Position > 0.2 && s.Duration > 1.0
	})

	// Regression: Options.Volume 0 means muted and must have been applied
	// to real mpv at startup, not swapped for a loud default.
	waitFor(t, p, "muted startup (Options.Volume 0)", func(s State) bool { return s.Volume == 0 })

	// Pause freezes progress; unpause resumes.
	if err := p.Pause(ctx); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	waitFor(t, p, "paused", func(s State) bool { return s.Paused })
	frozen := p.Snapshot().Position
	time.Sleep(400 * time.Millisecond)
	if adv := p.Snapshot().Position - frozen; adv > 0.2 {
		t.Errorf("position advanced %vs while paused", adv)
	}
	if err := p.Pause(ctx); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	waitFor(t, p, "resumed", func(s State) bool { return !s.Paused })

	// Volume round-trips through real IPC.
	if err := p.SetVolume(ctx, 50); err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	waitFor(t, p, "volume 50", func(s State) bool { return s.Volume == 50 })

	// Next switches to track B (a replacement, must not double-skip).
	if err := p.Next(ctx); err != nil {
		t.Fatalf("Next: %v", err)
	}
	waitFor(t, p, "track B playing", func(s State) bool {
		return s.Index == 1 && s.Playing && !s.Loading && s.Position < 1.0
	})

	// Natural EOF of the last track ends the queue without advancing.
	waitFor(t, p, "natural end of queue", func(s State) bool {
		return !s.Playing && !s.Loading && s.Index == 1
	})
	if st := p.Snapshot(); st.Error != "" {
		t.Errorf("unexpected Error: %q", st.Error)
	}

	// Teardown: Close stops and reaps the real mpv process.
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-p.proc.Done():
	default:
		t.Fatal("mpv process still running after Close")
	}
	if _, err := os.Stat(p.socketPath); !os.IsNotExist(err) {
		t.Errorf("IPC socket left behind: %v", err)
	}
}

// TestIntegrationSubsonicJSONFailureEndToEnd drives the real failure path:
// the server answers a stream request with a Subsonic JSON error envelope
// (HTTP 200, the shape Navidrome returns for a file missing on disk). mpv
// cannot demux it, the prefetcher must refuse to cache it, and after the
// failed transition the player must surface the server's own error message
// instead of a generic decode failure.
func TestIntegrationSubsonicJSONFailureEndToEnd(t *testing.T) {
	const inner = "Internal Server Error: open /music/missing/13 See You Go.flac: no such file or directory"
	envelope := fmt.Sprintf(`{"subsonic-response":{"status":"failed","error":{"code":0,"message":%q}}}`, inner)
	var badHits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/t0", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(wavPCM(2.5, 330))
	})
	mux.HandleFunc("/t2", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(wavPCM(1.0, 550))
	})
	mux.HandleFunc("/bad", func(w http.ResponseWriter, r *http.Request) {
		badHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(envelope))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	cacheDir := t.TempDir()
	p := newIntegrationPlayer(t, Options{CacheDir: cacheDir})
	bad := Track{ID: "bad", Title: "Bad", URL: ts.URL + "/bad"}
	tracks := []Track{
		{ID: "0", URL: ts.URL + "/t0"},
		bad,
		{ID: "2", URL: ts.URL + "/t2"},
	}
	if err := p.Play(context.Background(), tracks, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, p, "track 0 playing", func(s State) bool {
		return s.Index == 0 && s.Playing && !s.Loading
	})

	// Prefetch fetched the good next track but must have refused to cache
	// the JSON failure response for /bad.
	_ = waitForCacheHit(t, p, tracks[2].URL)
	if _, err := os.Stat(p.cache.path(cacheKey(bad.URL))); !os.IsNotExist(err) {
		t.Errorf("JSON failure response cached as audio: %v", err)
	}

	// Transition onto the broken track: mpv fails to demux the JSON, and
	// the diagnosis probe refines the error with the server's message.
	if err := p.Next(context.Background()); err != nil {
		t.Fatalf("Next: %v", err)
	}
	st := waitFor(t, p, "inner server error surfaced", func(s State) bool {
		return strings.Contains(s.Error, "no such file or directory")
	})
	if strings.Contains(st.Error, "http") || strings.Contains(st.Error, ts.URL) {
		t.Errorf("State.Error leaks the stream URL: %q", st.Error)
	}
	if st.Playing || st.Loading || st.Index != 1 {
		t.Errorf("unexpected state after failure: %+v", st)
	}
	if n := badHits.Load(); n < 2 {
		t.Errorf("/bad hits = %d, want at least prefetch + playback attempt", n)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestIntegrationPrefetchCacheHitsOverRealHTTP(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/t0" { // only the initially playing track streams
			hits.Add(1)
		}
		w.Header().Set("Content-Type", "audio/wav")
		switch r.URL.Path {
		case "/t0":
			_, _ = w.Write(wavPCM(2.5, 330)) // head start for prefetch
		case "/t1":
			_, _ = w.Write(wavPCM(1.0, 440))
		case "/t2":
			_, _ = w.Write(wavPCM(1.0, 550))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	cacheDir := t.TempDir()
	p := newIntegrationPlayer(t, Options{CacheDir: cacheDir})
	tracks := []Track{
		{ID: "0", URL: ts.URL + "/t0"},
		{ID: "1", URL: ts.URL + "/t1"},
		{ID: "2", URL: ts.URL + "/t2"},
	}
	ctx := context.Background()

	if err := p.Play(ctx, tracks, 0); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitFor(t, p, "track 0 playing", func(s State) bool {
		return s.Playing && !s.Loading && s.Index == 0
	})

	// The next two tracks are fully downloaded to the bounded disk cache.
	path1 := waitForCacheHit(t, p, tracks[1].URL)
	path2 := waitForCacheHit(t, p, tracks[2].URL)
	if n := hits.Load(); n != 2 {
		t.Fatalf("server hits = %d, want 2 (t1+t2 prefetched exactly once)", n)
	}

	// Transition 0→1 is served from the cache: no new HTTP request, and mpv
	// starts playing almost instantly (Loading resolves without a fetch).
	if err := p.Next(ctx); err != nil {
		t.Fatalf("Next: %v", err)
	}
	waitFor(t, p, "track 1 playing", func(s State) bool {
		return s.Index == 1 && s.Playing && !s.Loading
	})
	if n := hits.Load(); n != 2 {
		t.Errorf("hits after cache-hit transition = %d, want 2", n)
	}

	// Natural EOF of t1 advances to t2, also from cache.
	waitFor(t, p, "track 2 via natural EOF", func(s State) bool {
		return s.Index == 2 && s.Playing && !s.Loading
	})
	if n := hits.Load(); n != 2 {
		t.Errorf("hits after EOF transition = %d, want 2", n)
	}
	for path, want := range map[string][]byte{path1: nil, path2: nil} {
		if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
			t.Errorf("cache file %s missing/empty: %v", path, err)
		} else {
			_ = want
		}
	}

	// Natural EOF of t2 ends the queue cleanly.
	waitFor(t, p, "queue finished", func(s State) bool { return !s.Playing && !s.Loading })
	if st := p.Snapshot(); st.Error != "" {
		t.Errorf("unexpected Error: %q", st.Error)
	}

	// The cached files live under the caller's cache dir with digest names.
	for _, path := range []string{path1, path2} {
		if filepath.Dir(filepath.Dir(path)) != cacheDir {
			t.Errorf("cached file %s not under %s", path, cacheDir)
		}
		if base := filepath.Base(path); len(base) != 64 {
			t.Errorf("cache file name %q is not a bare digest", base)
		}
	}
}
