package player

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// newTailPlayer finds the given tail in every track, once find returns.
func newTailPlayer(t *testing.T, find func(context.Context) (silentTail, error)) *testEnv {
	t.Helper()
	return newTestPlayer(
		t,
		func(cfg *testConfig) {
			cfg.Seams.client = &http.Client{
				Transport: roundTripper(
					func(*http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{},
							Body:       io.NopCloser(bytes.NewReader([]byte("audio"))),
						}, nil
					},
				),
			}
			cfg.Seams.findTail = func(ctx context.Context, _, _ string) (silentTail, error) { return find(ctx) }
		},
	)
}

func TestResumeInSilentTail(t *testing.T) {
	// The fake mpv reports a duration of 180s.
	tests := map[string]struct {
		tail     silentTail
		err      error
		position float64
		index    int
		want     int
	}{
		"in the silence": {
			tail:     silentTail{from: 170, length: 180},
			position: 172,
			want:     1,
		},
		"before the silence": {
			tail:     silentTail{from: 170, length: 180},
			position: 169,
			want:     0,
		},
		"length doesn't match mpv": {
			tail:     silentTail{from: 170, length: 175},
			position: 172,
			want:     0,
		},
		"search failed": {
			err:      errors.New("no idea"),
			position: 172,
			want:     0,
		},
		"nothing to play next": {
			tail:     silentTail{from: 170, length: 180},
			position: 172,
			index:    1,
			want:     1,
		},
		"no silence, at the end": {
			tail:     silentTail{from: 180, length: 180},
			position: 179.9,
			want:     0,
		},
		"length off by the padding": {
			tail:     silentTail{from: 170, length: 180.05},
			position: 172,
			want:     1,
		},
	}
	for name, tc := range tests {
		t.Run(
			name,
			func(t *testing.T) {
				synctest.Test(
					t,
					func(t *testing.T) {
						env := newTailPlayer(t, func(context.Context) (silentTail, error) { return tc.tail, tc.err })
						require.NoError(t, env.p.Play(t.Context(), sampleQueue("http://media.invalid", 2), tc.index))
						synctest.Wait()
						env.mpv.TimePos(tc.position)
						synctest.Wait()
						require.NoError(t, env.p.SetPaused(t.Context(), true))
						synctest.Wait()
						loads := len(env.mpv.LoadFiles())
						require.NoError(t, env.p.SetPaused(t.Context(), false))
						synctest.Wait()

						st := env.p.Snapshot()
						assert.Equal(t, tc.want, st.Index)
						assert.Equal(t, tc.want-tc.index, len(env.mpv.LoadFiles())-loads, "tracks loaded by resuming")
						assert.True(t, st.Playing)
						assert.False(t, st.Paused)
						assert.False(t, env.mpv.Paused())
					},
				)
			},
		)
	}
}

func TestResumeInSilentTailStartsPlayNextRun(t *testing.T) {
	synctest.Test(
		t,
		func(t *testing.T) {
			env := newTailPlayer(
				t,
				func(context.Context) (silentTail, error) { return silentTail{from: 170, length: 180}, nil },
			)
			require.NoError(t, env.p.Play(t.Context(), sampleQueue("http://media.invalid", 2), 0))
			require.NoError(t, env.p.PlayNext(t.Context(), []Track{
				{ID: "queued", URL: "http://media.invalid/queued"},
			}))
			synctest.Wait()
			env.mpv.TimePos(175)
			require.NoError(t, env.p.SetPaused(t.Context(), true))
			synctest.Wait()
			require.NoError(t, env.p.SetPaused(t.Context(), false))
			synctest.Wait()

			cur, temp, ok := env.p.Snapshot().Current()
			require.True(t, ok)
			assert.True(t, temp)
			assert.Equal(t, "queued", cur.ID)
		},
	)
}

func TestResumeAfterCueInSilentTail(t *testing.T) {
	synctest.Test(
		t,
		func(t *testing.T) {
			env := newTailPlayer(
				t,
				func(context.Context) (silentTail, error) { return silentTail{from: 170, length: 180}, nil },
			)
			require.NoError(t, env.p.Cue(t.Context(), sampleQueue("http://media.invalid", 2), 0, 175))
			synctest.Wait()
			require.Equal(t, 0, env.p.Snapshot().Index)
			require.NoError(t, env.p.SetPaused(t.Context(), false))
			synctest.Wait()
			assert.Equal(t, 1, env.p.Snapshot().Index)
		},
	)
}

func TestSilentTailNeverInterruptsPlayback(t *testing.T) {
	synctest.Test(
		t,
		func(t *testing.T) {
			env := newTailPlayer(
				t,
				func(context.Context) (silentTail, error) { return silentTail{from: 170, length: 180}, nil },
			)
			require.NoError(t, env.p.Play(t.Context(), sampleQueue("http://media.invalid", 2), 0))
			synctest.Wait()
			env.mpv.TimePos(100)
			require.NoError(t, env.p.SetPaused(t.Context(), true))
			synctest.Wait()
			require.NoError(t, env.p.SetPaused(t.Context(), false))
			env.mpv.TimePos(175)
			synctest.Wait()
			assert.Equal(t, 0, env.p.Snapshot().Index)
		},
	)
}

func TestResumeDoesNotWaitForTailSearch(t *testing.T) {
	synctest.Test(
		t,
		func(t *testing.T) {
			env := newTailPlayer(
				t,
				func(ctx context.Context) (silentTail, error) {
					<-ctx.Done()
					return silentTail{}, ctx.Err()
				},
			)
			require.NoError(t, env.p.Play(t.Context(), sampleQueue("http://media.invalid", 2), 0))
			synctest.Wait()
			env.mpv.TimePos(175)
			require.NoError(t, env.p.SetPaused(t.Context(), true))
			synctest.Wait()

			start := time.Now()
			require.NoError(t, env.p.SetPaused(t.Context(), false))
			assert.Zero(t, time.Since(start))
			synctest.Wait()
			st := env.p.Snapshot()
			assert.Equal(t, 0, st.Index)
			assert.False(t, st.Paused)
		},
	)
}

func TestMeasureTail(t *testing.T) {
	const loud, faint, silent = 0.5, 0.001, 0.00001
	span := func(v float32, frames int) []float32 { return slices.Repeat([]float32{v, 0}, frames) }
	tests := map[string]struct {
		samples []float32 // stereo, at 10Hz
		want    silentTail
	}{
		"silent ending": {
			slices.Concat(span(loud, 20), span(silent, 30)),
			silentTail{from: 2, length: 5},
		},
		"quiet ending": {
			slices.Concat(span(loud, 20), span(faint, 30)),
			silentTail{from: 5, length: 5},
		},
		"gap before more music": {
			slices.Concat(span(loud, 20), span(0, 30), span(-loud, 10), span(0, 10)),
			silentTail{from: 6, length: 7},
		},
		"all silent": {
			span(0, 10),
			silentTail{from: 0, length: 1},
		},
		"empty": {
			nil,
			silentTail{},
		},
	}
	for name, tc := range tests {
		t.Run(
			name,
			func(t *testing.T) {
				got, err := measureTail(bytes.NewReader(floatWAV(2, 10, tc.samples)))
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			},
		)
	}
}

func TestMeasureTailRejectsBadStreams(t *testing.T) {
	good := floatWAV(2, 10, []float32{0, 0})
	for name, b := range map[string][]byte{
		"empty":            nil,
		"not WAV":          []byte("<html><body>Please log in</body></html>"),
		"cut mid-frame":    good[:len(good)-1],
		"16-bit samples":   wavPCM(0.1, 440),
		"no samples chunk": good[:36],
	} {
		t.Run(
			name,
			func(t *testing.T) {
				_, err := measureTail(bytes.NewReader(b))
				assert.Error(t, err)
			},
		)
	}
}

func TestIntegrationResumeInSilentTail(t *testing.T) {
	tone := pcmSamples(1, 440)
	withTail := wavFile(append(tone, make([]byte, 20*len(tone))...), nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/a", rangeHandler(withTail))
	mux.HandleFunc("/b", rangeHandler(wavPCM(20, 440)))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	p := newIntegrationPlayer(t, Options{})
	ctx := context.Background()
	require.NoError(
		t,
		p.Play(ctx,
			[]Track{
				{ID: "a", URL: ts.URL + "/a"},
				{ID: "b", URL: ts.URL + "/b"},
			},
			0,
		),
	)
	waitFor(t, p, "silence reached", func(s State) bool { return s.Position > 1.2 })
	require.NoError(t, p.SetPaused(ctx, true))

	var tail silentTail
	require.Eventually(
		t,
		func() bool {
			_ = p.call(ctx,
				func() error {
					if p.tail != nil {
						tail = p.tail.result
					}
					return nil
				},
			)
			return tail.length > 0
		},
		10*time.Second,
		5*time.Millisecond,
	)
	assert.InDelta(t, 1, tail.from, 0.01)
	assert.InDelta(t, 21, tail.length, 0.01)

	require.NoError(t, p.SetPaused(ctx, false))
	waitFor(
		t,
		p,
		"b playing",
		func(s State) bool { return s.Index == 1 && s.Playing && !s.Paused && !s.Loading && s.Position > 0.1 },
	)
}

func TestIntegrationDecodeTailRejectsNonAudio(t *testing.T) {
	path := filepath.Join(t.TempDir(), "page")
	require.NoError(t, os.WriteFile(path, []byte("<html></html>"), 0o600))
	_, err := decodeTail(context.Background(), requireMPV(t), path)
	assert.Error(t, err)
}

func floatWAV(channels, rate int, samples []float32) []byte {
	b := append([]byte("RIFF\x00\x00\x00\x00WAVEfmt "), 16, 0, 0, 0, 3, 0)
	b = binary.LittleEndian.AppendUint16(b, uint16(channels))
	b = binary.LittleEndian.AppendUint32(b, uint32(rate))
	b = binary.LittleEndian.AppendUint32(b, uint32(rate*channels*4))
	b = binary.LittleEndian.AppendUint16(b, uint16(channels*4))
	b = binary.LittleEndian.AppendUint16(b, 32)
	b = append(b, "data\x00\x00\x00\x00"...)
	b, _ = binary.Append(b, binary.LittleEndian, samples)
	return b
}
