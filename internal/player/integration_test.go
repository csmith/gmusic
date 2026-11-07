package player

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requireMPV returns the mpv binary for the integration tests, which run the
// production path end to end against a real mpv (with --ao=null). It skips in
// -short mode or without mpv; GMUSIC_TEST_MPV overrides the binary.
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
	return wavFile(pcmSamples(seconds, freq), nil)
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
	require.NoError(t, err, "newPlayer (real mpv)")
	t.Cleanup(func() { p.Close() })
	return p
}

func TestIntegrationRestartResumesRunStoppedMidTrack(t *testing.T) {
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "audio/wav")
				_, _ = w.Write(wavPCM(20, 440))
			},
		),
	)
	t.Cleanup(ts.Close)

	p := newIntegrationPlayer(t, Options{Volume: 0})
	ctx := context.Background()
	track := func(id string) Track { return Track{ID: id, URL: ts.URL + "/" + id} }
	playingAt := func(id string) func(State) bool {
		return func(s State) bool {
			cur, _, ok := s.Current()
			return ok && cur.ID == id && s.Playing && !s.Loading && s.Position > 0.1
		}
	}

	require.NoError(t, p.Play(ctx, []Track{track("a"), track("b")}, 0), "Play")
	waitFor(t, p, "a playing", playingAt("a"))
	require.NoError(t, p.PlayNext(ctx, []Track{track("x"), track("y")}), "PlayNext")
	require.NoError(t, p.Next(ctx), "Next")
	waitFor(t, p, "x playing", playingAt("x"))
	require.NoError(t, p.Next(ctx), "Next")
	waitFor(t, p, "y playing", playingAt("y"))

	require.NoError(t, p.Stop(ctx), "Stop")
	waitFor(t, p, "stopped", func(s State) bool { return !s.Playing && !s.Loading })

	require.NoError(t, p.Restart(ctx), "Restart")
	st := waitFor(t, p, "y playing again", playingAt("y"))
	assert.Equal(t, []string{"a", "x"}, trackIDs(st.Played()))
	assert.Equal(t, []string{"a", "b"}, trackIDs(st.Queue))
}

func TestIntegrationPlayPauseVolumeNextEOFTeardown(t *testing.T) {
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "audio/wav")
				switch r.URL.Path {
				case "/a":
					_, _ = w.Write(wavPCM(1.2, 440))
				case "/b":
					_, _ = w.Write(wavPCM(1.5, 550))
				default:
					http.NotFound(w, r)
				}
			},
		),
	)
	t.Cleanup(ts.Close)

	p := newIntegrationPlayer(t, Options{CacheDir: t.TempDir(), Volume: 0}) // 0 = muted: saved mute must survive restart
	tracks := []Track{
		{ID: "a", Title: "A", URL: ts.URL + "/a"},
		{ID: "b", Title: "B", URL: ts.URL + "/b"},
	}
	ctx := context.Background()

	// Play: real mpv loads over HTTP and reports progress via IPC.
	require.NoError(t, p.Play(ctx, tracks, 0), "Play")
	waitFor(
		t,
		p,
		"playback started and advancing",
		func(s State) bool {
			return s.Playing && !s.Loading && s.Position > 0.2 && s.Duration > 1.0
		},
	)

	// Regression: Options.Volume 0 means muted and must have been applied
	// to real mpv at startup, not swapped for a loud default.
	waitFor(t, p, "muted startup (Options.Volume 0)", func(s State) bool { return s.Volume == 0 })

	// Pause freezes progress; unpause resumes.
	require.NoError(t, p.SetPaused(ctx, true), "SetPaused(true)")
	waitFor(t, p, "paused", func(s State) bool { return s.Paused })
	frozen := p.Snapshot().Position
	time.Sleep(400 * time.Millisecond)
	assert.LessOrEqual(t, p.Snapshot().Position-frozen, 0.2, "position advanced while paused")
	require.NoError(t, p.SetPaused(ctx, false), "SetPaused(false)")
	waitFor(t, p, "resumed", func(s State) bool { return !s.Paused })

	// Volume round-trips through real IPC.
	require.NoError(t, p.SetVolume(ctx, 50), "SetVolume")
	waitFor(t, p, "volume 50", func(s State) bool { return s.Volume == 50 })

	// Next switches to track B (a replacement, must not double-skip).
	require.NoError(t, p.Next(ctx), "Next")
	waitFor(
		t,
		p,
		"track B playing",
		func(s State) bool {
			return s.Index == 1 && s.Playing && !s.Loading && s.Position < 1.0
		},
	)

	// Natural EOF of the last track ends the queue without advancing.
	waitFor(
		t,
		p,
		"natural end of queue",
		func(s State) bool {
			return !s.Playing && !s.Loading && s.Index == 1
		},
	)
	assert.Empty(t, p.Snapshot().Error, "unexpected Error")

	// Teardown: Close stops and reaps the real mpv process.
	require.NoError(t, p.Close(), "Close")
	select {
	case <-p.proc.Done():
	default:
		require.FailNow(t, "mpv process still running after Close")
	}
	_, err := os.Stat(p.socketPath)
	require.ErrorIs(t, err, fs.ErrNotExist, "IPC socket left behind")
}

func TestIntegrationSubsonicJSONFailureEndToEnd(t *testing.T) {
	// Navidrome answers a stream for a file missing on disk with a Subsonic
	// JSON envelope (HTTP 200). The prefetcher must not cache it, and the
	// player must show the server's message instead of a decode failure.
	const inner = "Internal Server Error: open /music/missing/13 See You Go.flac: no such file or directory"
	envelope := fmt.Sprintf(`{"subsonic-response":{"status":"failed","error":{"code":0,"message":%q}}}`, inner)
	var badHits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc(
		"/t0",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(wavPCM(2.5, 330))
		},
	)
	mux.HandleFunc(
		"/t2",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(wavPCM(1.0, 550))
		},
	)
	mux.HandleFunc(
		"/bad",
		func(w http.ResponseWriter, r *http.Request) {
			badHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(envelope))
		},
	)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	p := newIntegrationPlayer(t, Options{CacheDir: t.TempDir()})
	bad := Track{ID: "bad", Title: "Bad", URL: ts.URL + "/bad"}
	tracks := []Track{
		{ID: "0", URL: ts.URL + "/t0"},
		bad,
		{ID: "2", URL: ts.URL + "/t2"},
	}
	require.NoError(t, p.Play(context.Background(), tracks, 0), "Play")
	waitFor(
		t,
		p,
		"track 0 playing",
		func(s State) bool {
			return s.Index == 0 && s.Playing && !s.Loading
		},
	)

	// Prefetch fetched the good next track but must have refused to cache
	// the JSON failure response for /bad.
	_ = waitForCacheHit(t, p, tracks[2].URL)
	_, err := os.Stat(p.cache.path(cacheKey(bad.URL)))
	require.ErrorIs(t, err, fs.ErrNotExist, "JSON failure response cached as audio")

	// Transition onto the broken track: mpv fails to demux the JSON, and
	// the diagnosis probe refines the error with the server's message.
	require.NoError(t, p.Next(context.Background()), "Next")
	st := waitFor(
		t,
		p,
		"inner server error surfaced",
		func(s State) bool {
			return strings.Contains(s.Error, "no such file or directory")
		},
	)
	assert.NotContains(t, st.Error, "http", "State.Error leaks the stream URL")
	assert.NotContains(t, st.Error, ts.URL, "State.Error leaks the stream URL")
	assert.False(t, st.Playing, "unexpected state after failure: %+v", st)
	assert.False(t, st.Loading, "unexpected state after failure: %+v", st)
	assert.Equal(t, 1, st.Index, "unexpected state after failure: %+v", st)
	assert.GreaterOrEqual(t, badHits.Load(), int64(2), "/bad hits, want at least prefetch + playback attempt")
	require.NoError(t, p.Close(), "Close")
}

// pcmSamples renders the raw mono 16-bit 8kHz PCM payload.
func pcmSamples(seconds, freq float64) []byte {
	const rate = 8000
	n := int(seconds * rate)
	buf := &bytes.Buffer{}
	le16 := func(v uint16) { _ = binary.Write(buf, binary.LittleEndian, v) }
	for i := range n {
		le16(uint16(int16(8000 * math.Sin(2*math.Pi*freq*float64(i)/rate))))
	}
	return buf.Bytes()
}

// wavFile wraps raw PCM payload in a RIFF/WAVE container, optionally
// appending an extra chunk (e.g. an ID3 metadata chunk).
func wavFile(pcm, extra []byte) []byte {
	buf := &bytes.Buffer{}
	le16 := func(v uint16) { _ = binary.Write(buf, binary.LittleEndian, v) }
	le32 := func(v uint32) { _ = binary.Write(buf, binary.LittleEndian, v) }
	body := len("WAVEfmt ") + 16 + len("data") + 4 + len(pcm)
	pad := len(extra) & 1
	buf.WriteString("RIFF")
	le32(uint32(body + 8 + len(extra) + pad))
	buf.WriteString("WAVEfmt ")
	le32(16)
	le16(1)    // PCM
	le16(1)    // mono
	le32(8000) // sample rate
	le32(8000 * 2)
	le16(2)                 // block align
	le16(16)                // bits per sample
	buf.WriteString("data") //nolint:revive // RIFF chunk id
	le32(uint32(len(pcm)))
	buf.Write(pcm)
	if len(extra) > 0 {
		buf.WriteString("ID3 ")
		le32(uint32(len(extra)))
		buf.Write(extra)
		if pad == 1 {
			buf.WriteByte(0) // RIFF chunks are even-sized
		}
	}
	return buf.Bytes()
}

// id3v2ReplayGain builds an ID3v2.3 tag with ReplayGain TXXX frames,
// the layout taggers write into ID3 chunks; mpv's demuxer exposes these as
// the track-list/N/replaygain-track-* properties.
func id3v2ReplayGain(gain, peak string) []byte {
	frame := func(desc, value string) []byte {
		payload := make([]byte, 0, len(desc)+len(value)+3)
		payload = append(payload, 0x00) // ISO-8859-1 encoding
		payload = append(payload, desc...)
		payload = append(payload, 0x00)
		payload = append(payload, value...)
		payload = append(payload, 0x00)
		f := []byte("TXXX")
		f = binary.BigEndian.AppendUint32(f, uint32(len(payload)))
		f = append(f, 0x00, 0x00) // frame flags
		return append(f, payload...)
	}
	frames := frame("REPLAYGAIN_TRACK_GAIN", gain)
	frames = append(frames, frame("REPLAYGAIN_TRACK_PEAK", peak)...)
	n := len(frames)
	sz := []byte{byte(n>>21) & 0x7f, byte(n>>14) & 0x7f, byte(n>>7) & 0x7f, byte(n) & 0x7f}
	tag := append([]byte("ID3"), 0x03, 0x00, 0x00) // version 2.3, no flags
	tag = append(tag, sz...)
	return append(tag, frames...)
}

// wavWithReplayGain renders a sine WAV with ReplayGain track tags.
func wavWithReplayGain(seconds, freq float64, gain, peak string) []byte {
	return wavFile(pcmSamples(seconds, freq), id3v2ReplayGain(gain, peak))
}

// testGetProperty routes a get_property round-trip through the engine
// goroutine: command must never be called from outside the engine loop.
func (p *Player) testGetProperty(name string) (json.RawMessage, error) {
	var data json.RawMessage
	err := p.call(
		context.Background(),
		func() error {
			v, cerr := p.command(p.tune.cmdTimeout, "get_property", name)
			data = v
			return cerr
		},
	)
	return data, err
}

// rangeHandler serves data with Content-Length and single-range support so
// mpv can seek within it: real Navidrome file streams support ranges, and
// the trailing ID3 ReplayGain chunk of a WAV is only read on a seekable
// stream.
func rangeHandler(contentType string, data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Accept-Ranges", "bytes")
		rangeSpec := r.Header.Get("Range")
		spec := strings.TrimPrefix(rangeSpec, "bytes=")
		if rangeSpec == "" || spec == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data)
			return
		}
		a, b, _ := strings.Cut(spec, "-")
		start := 0
		if a != "" {
			start, _ = strconv.Atoi(a)
		}
		end := len(data) - 1
		if b != "" {
			if v, err := strconv.Atoi(b); err == nil && v < end {
				end = v
			}
		}
		if start >= len(data) || start > end {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[start : end+1])
	}
}

func TestIntegrationReplayGainTrackTags(t *testing.T) {
	// Tagged tracks report their gain to mpv; untagged ones report none and,
	// with the 0 dB fallback, are never attenuated.
	tagged := wavWithReplayGain(1.5, 440, "-6.00 dB", "0.500000")
	plain := wavPCM(1.5, 550)
	mux := http.NewServeMux()
	mux.Handle("/tagged", rangeHandler("audio/wav", tagged))
	mux.Handle("/plain", rangeHandler("audio/wav", plain))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	p := newIntegrationPlayer(t, Options{CacheDir: t.TempDir()})
	tracks := []Track{
		{ID: "tagged", URL: ts.URL + "/tagged"},
		{ID: "plain", URL: ts.URL + "/plain"},
	}
	require.NoError(t, p.Play(context.Background(), tracks, 0), "Play")
	waitFor(
		t,
		p,
		"tagged track playing",
		func(s State) bool {
			return s.Index == 0 && s.Playing && !s.Loading
		},
	)

	data, err := p.testGetProperty("track-list/0/replaygain-track-gain")
	require.NoError(t, err, "tagged track must expose its replaygain track gain")
	gain, err := strconv.ParseFloat(string(data), 64)
	require.NoError(t, err, "replaygain-track-gain = %q", data)
	assert.InDelta(t, -6.0, gain, 0, "replaygain-track-gain")
	peakData, err := p.testGetProperty("track-list/0/replaygain-track-peak")
	require.NoError(t, err, "tagged track must expose its replaygain track peak")
	peak, err := strconv.ParseFloat(string(peakData), 64)
	require.NoError(t, err, "replaygain-track-peak = %q", peakData)
	assert.InDelta(t, 0.5, peak, 0, "replaygain-track-peak")

	// Untagged track: no ReplayGain data at all (and with the pinned 0 dB
	// fallback, no attenuation); playback continues cleanly.
	require.NoError(t, p.Next(context.Background()), "Next")
	waitFor(
		t,
		p,
		"untagged track playing",
		func(s State) bool {
			return s.Index == 1 && s.Playing && !s.Loading
		},
	)
	_, err = p.testGetProperty("track-list/0/replaygain-track-gain")
	require.Error(t, err, "untagged track unexpectedly exposes a replaygain track gain")
	waitFor(
		t,
		p,
		"untagged track advancing",
		func(s State) bool {
			return s.Position > 0.2
		},
	)
	assert.Empty(t, p.Snapshot().Error, "unexpected error on untagged playback")
}

func TestIntegrationPrefetchCacheHitsOverRealHTTP(t *testing.T) {
	var hits atomic.Int64
	ts := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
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
			},
		),
	)
	t.Cleanup(ts.Close)

	cacheDir := t.TempDir()
	p := newIntegrationPlayer(t, Options{CacheDir: cacheDir})
	tracks := []Track{
		{ID: "0", URL: ts.URL + "/t0"},
		{ID: "1", URL: ts.URL + "/t1"},
		{ID: "2", URL: ts.URL + "/t2"},
	}
	ctx := context.Background()

	require.NoError(t, p.Play(ctx, tracks, 0), "Play")
	waitFor(
		t,
		p,
		"track 0 playing",
		func(s State) bool {
			return s.Playing && !s.Loading && s.Index == 0
		},
	)

	// The next two tracks are fully downloaded to the bounded disk cache.
	path1 := waitForCacheHit(t, p, tracks[1].URL)
	path2 := waitForCacheHit(t, p, tracks[2].URL)
	require.Equal(t, int64(2), hits.Load(), "server hits (t1+t2 prefetched exactly once)")

	// Transition 0→1 is served from the cache: no new HTTP request, and mpv
	// starts playing almost instantly (Loading resolves without a fetch).
	require.NoError(t, p.Next(ctx), "Next")
	waitFor(
		t,
		p,
		"track 1 playing",
		func(s State) bool {
			return s.Index == 1 && s.Playing && !s.Loading
		},
	)
	assert.Equal(t, int64(2), hits.Load(), "hits after cache-hit transition")

	// Natural EOF of t1 advances to t2, also from cache.
	waitFor(
		t,
		p,
		"track 2 via natural EOF",
		func(s State) bool {
			return s.Index == 2 && s.Playing && !s.Loading
		},
	)
	assert.Equal(t, int64(2), hits.Load(), "hits after EOF transition")
	for _, path := range []string{path1, path2} {
		fi, err := os.Stat(path)
		require.NoError(t, err, "cache file %s missing", path)
		assert.NotZero(t, fi.Size(), "cache file %s empty", path)
	}

	// Natural EOF of t2 ends the queue cleanly.
	waitFor(t, p, "queue finished", func(s State) bool { return !s.Playing && !s.Loading })
	assert.Empty(t, p.Snapshot().Error, "unexpected Error")

	// The cached files live under the caller's cache dir with digest names.
	for _, path := range []string{path1, path2} {
		assert.Equal(t, cacheDir, filepath.Dir(filepath.Dir(path)), "cached file %s not under the cache dir", path)
		assert.Len(t, filepath.Base(path), 64, "cache file name is not a bare digest")
	}
}
