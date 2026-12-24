package player

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"time"
)

const (
	// silencePeak is the sample amplitude (-80 dBFS) up to which audio counts as
	// silent: enough for dithered digital silence, but well below the noise floor
	// of a quiet ending.
	silencePeak = 1e-4
	// tailLengthSlack is how far, in seconds, the decoded length may be from the
	// duration mpv reports before the scan is distrusted: codec padding moves it
	// slightly, a truncated or misread file by more.
	tailLengthSlack = 0.25
	tailScanTimeout = time.Minute
)

// silentTail describes where a track's sound ends, in seconds from its start.
type silentTail struct {
	from   float64 // nothing at or after this is audible
	length float64 // decoded length of the whole track
}

// covers reports whether everything from pos to the end of a track that mpv
// says lasts duration is known to be silent.
func (s silentTail) covers(pos, duration float64) bool {
	return s.length > 0 && math.Abs(s.length-duration) <= tailLengthSlack && pos >= s.from
}

// tailScan is the search for the loaded track's silent tail. The result stays
// zero, which covers nothing, until the search succeeds.
type tailScan struct {
	cancel context.CancelFunc
	result silentTail
}

type tailResult struct {
	scan *tailScan
	tail silentTail
}

// scanTail starts looking for the loaded track's silent tail, once per load, if
// it is paused. A track that isn't cached is downloaded first, so like a
// prefetch that waits for mpv to finish buffering it. Engine goroutine only.
func (p *Player) scanTail() {
	p.mu.RLock()
	ready := p.st.Playing && p.st.Paused && !p.st.Loading
	p.mu.RUnlock()
	if !ready || p.loadPending || p.prefetchHeld || p.tail != nil {
		return
	}
	ctx, cancel := context.WithCancel(p.closedCtx)
	scan := &tailScan{cancel: cancel}
	p.tail = scan
	url := p.curTrack.URL
	p.prefetchWG.Go(
		func() {
			defer cancel()
			key := cacheKey(url)
			path, cached := p.cache.peek(key)
			if !cached {
				if p.dl.fetch(ctx, url, key) != nil {
					return
				}
				path = p.cache.path(key)
			}
			tail, err := p.findTail(ctx, p.mpvPath, path)
			if err != nil {
				return // unknown, so the track resumes normally
			}
			select {
			case p.events <- event{
				kind: evTail,
				tail: tailResult{scan: scan, tail: tail},
			}:
			case <-ctx.Done():
			}
		},
	)
}

func (p *Player) dropTail() {
	if p.tail != nil {
		p.tail.cancel()
		p.tail = nil
	}
}

// inSilentTail reports whether resuming would only play silence before moving
// on to another track.
func (p *Player) inSilentTail() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.tail != nil &&
		!p.loadPending &&
		!p.st.Loading &&
		p.st.HasNext() &&
		p.tail.result.covers(p.st.Position, p.st.Duration)
}

// decodeTail finds the silent tail of a local file by decoding all of it with a
// second mpv, which runs far faster than real time.
func decodeTail(ctx context.Context, mpvPath, path string) (silentTail, error) {
	ctx, cancel := context.WithTimeout(ctx, tailScanTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx,
		mpvPath,
		"--config=no",
		"--no-video",
		"--no-terminal",
		"--ytdl=no",
		"--ao=pcm",
		"--ao-pcm-file=/dev/stdout",
		"--audio-format=float",
		"--",
		path,
	)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return silentTail{}, err
	}
	if err := cmd.Start(); err != nil {
		return silentTail{}, err
	}
	tail, err := measureTail(out)
	if err != nil {
		cancel() // mpv may still be writing
	}
	return tail, errors.Join(err, cmd.Wait())
}

// measureTail reads a WAV stream of 32-bit float samples. The sizes in its data
// header are ignored, as mpv can't fill them in on a pipe.
func measureTail(r io.Reader) (silentTail, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	channels, rate, err := readWAVHeader(br)
	if err != nil {
		return silentTail{}, err
	}
	frame := make([]byte, 4*channels)
	var frames, audible int64
	for {
		if _, err := io.ReadFull(br, frame); err == io.EOF {
			break
		} else if err != nil {
			return silentTail{}, fmt.Errorf("read samples: %w", err)
		}
		frames++
		for s := frame; len(s) > 0; s = s[4:] {
			v := math.Float32frombits(binary.LittleEndian.Uint32(s))
			// Negated so that a NaN counts as audible.
			if !(math.Abs(float64(v)) <= silencePeak) {
				audible = frames
				break
			}
		}
	}
	return silentTail{
		from:   float64(audible) / float64(rate),
		length: float64(frames) / float64(rate),
	}, nil
}

// readWAVHeader leaves r at the first sample.
func readWAVHeader(r io.Reader) (channels, rate int, err error) {
	riff := make([]byte, 12)
	if _, err := io.ReadFull(r, riff); err != nil {
		return 0, 0, fmt.Errorf("read WAV header: %w", err)
	}
	if string(riff[:4]) != "RIFF" || string(riff[8:]) != "WAVE" {
		return 0, 0, errors.New("not a WAV stream")
	}
	chunk := make([]byte, 8)
	for {
		if _, err := io.ReadFull(r, chunk); err != nil {
			return 0, 0, fmt.Errorf("read WAV chunk: %w", err)
		}
		size := int64(binary.LittleEndian.Uint32(chunk[4:]))
		switch string(chunk[:4]) {
		case "data":
			if channels == 0 || rate == 0 {
				return 0, 0, errors.New("WAV stream has no usable format")
			}
			return channels, rate, nil
		case "fmt ":
			format := make([]byte, 16)
			if size < int64(len(format)) {
				return 0, 0, errors.New("WAV format chunk is too short")
			}
			if _, err := io.ReadFull(r, format); err != nil {
				return 0, 0, fmt.Errorf("read WAV format: %w", err)
			}
			if bits := binary.LittleEndian.Uint16(format[14:]); bits != 32 {
				return 0, 0, fmt.Errorf("unexpected %d-bit samples", bits)
			}
			channels = int(binary.LittleEndian.Uint16(format[2:]))
			rate = int(binary.LittleEndian.Uint32(format[4:]))
			size -= int64(len(format))
		}
		if _, err := io.CopyN(io.Discard, r, size); err != nil {
			return 0, 0, fmt.Errorf("skip WAV chunk: %w", err)
		}
	}
}
