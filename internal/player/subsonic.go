package player

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
)

// Subsonic servers answer a failed /stream request with a JSON error
// envelope instead of audio — typically HTTP 200 with an application/json
// content type:
//
//	{"subsonic-response":{"status":"failed","error":{"code":0,"message":"Internal Server Error: open /music/…/13 See You Go.flac: no such file or directory"}}}
//
// mpv cannot demux such a body, so without special handling the user sees
// only a generic format error, and the prefetcher would happily cache JSON
// as if it were audio. The helpers in this file recognise the envelope so
// the player can surface the server's own error message (sanitized) and
// keep JSON out of the stream cache. Raw response bodies are never copied
// into errors or logs: only the parsed error message, passed through the
// caller's sanitizer, is ever used; non-Subsonic response bodies are never
// echoed at all.

const (
	// sniffLen bounds how many leading bytes are inspected to classify a
	// response as JSON. Error envelopes are far smaller; any body starting
	// with '{' is treated as non-audio regardless of how parsing of the
	// head ends, so a truncated read can never misclassify JSON as audio.
	sniffLen = 4 << 10
	// probeMaxBytes bounds the body a failure probe will read before
	// parsing. The probe additionally runs under tuning.probeTimeout and
	// is cancelled by shutdown or any newer load.
	probeMaxBytes = 64 << 10
)

// subsonicEnvelope is the subset of the Subsonic JSON wrapper the player
// cares about. Response is a pointer so an empty JSON object is not
// mistaken for a Subsonic envelope.
type subsonicEnvelope struct {
	Response *struct {
		Status string `json:"status"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"subsonic-response"`
}

// isJSONHead reports whether body looks like the start of a JSON document.
// Real audio never begins with '{' (RIFF/ID3/fLaC/OggS/MP3 sync…), so this
// cannot misclassify a playable stream.
func isJSONHead(body []byte) bool {
	body = bytes.TrimPrefix(bytes.TrimSpace(body), []byte("\xef\xbb\xbf"))
	return bytes.HasPrefix(body, []byte("{"))
}

// subsonicFailureMessage parses body as a Subsonic JSON envelope and
// reports whether it is one. Such a body can never be handed to mpv. When
// the envelope reports a failure, the server-provided message is returned,
// falling back to fixed descriptions when it is absent. The message is
// still server-controlled text: callers must pass it through their
// sanitizer before storing or displaying it.
func subsonicFailureMessage(body []byte) (msg string, ok bool) {
	var env subsonicEnvelope
	if json.Unmarshal(bytes.TrimPrefix(bytes.TrimSpace(body), []byte("\xef\xbb\xbf")), &env) != nil {
		return "", false
	}
	r := env.Response
	if r == nil {
		return "", false // JSON, but not a Subsonic envelope
	}
	if r.Error != nil && r.Error.Message != "" {
		return r.Error.Message, true
	}
	if r.Status == "failed" {
		if r.Error != nil {
			return "server error (code " + strconv.Itoa(r.Error.Code) + ")", true
		}
		return "server reported a failure without details", true
	}
	return "server returned JSON instead of audio", true
}

// isJSONFile reports whether the file at path begins like a JSON document.
// It is a cheap guard against cache entries written by older versions
// before Subsonic JSON failure responses were detected; such files are not
// audio and must not be handed to mpv.
func isJSONFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, sniffLen)
	n, _ := io.ReadFull(f, head)
	return isJSONHead(head[:n])
}

// probeStreamFailure fetches the head of rawURL and reports whether the
// server answered with a Subsonic JSON error envelope, returning its still
// unsanitized message. Any HTTP status is accepted: servers answer some
// stream failures with non-200 codes plus the JSON envelope. Network,
// HTTP and parse trouble simply yield ok=false — the probe is best-effort
// diagnostics on an already-failing path, never a required step of
// playback. ctx bounds the whole request (timeout and shutdown
// cancellation); only the parsed message is used, never the raw body.
func (p *Player) probeStreamFailure(ctx context.Context, rawURL string) (string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("User-Agent", "gmusic-player/0.1")
	// Only the head is needed; a bounded range keeps the wasted bytes small
	// on servers that honour it (probeMaxBytes caps it regardless).
	req.Header.Set("Range", "bytes=0-65535")
	resp, err := p.dl.client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, probeMaxBytes))
	if err != nil && len(body) == 0 {
		return "", false
	}
	return subsonicFailureMessage(body)
}

// startFailureProbe launches the bounded background probe for a just-failed
// remote track URL. Engine goroutine only: it owns p.probeCancel so any
// newer load (loadCurrent) cancels the diagnosis immediately. The result is
// posted as an evDiagnose carrying the load sequence the probe was started
// for; dispatch drops it once any newer load has superseded the failure.
func (p *Player) startFailureProbe(rawURL string, seq int) {
	p.cancelProbe()
	ctx, cancel := context.WithTimeout(p.closedCtx, p.tune.probeTimeout)
	p.probeCancel = cancel
	go func() {
		defer cancel()
		msg, ok := p.probeStreamFailure(ctx, rawURL)
		if !ok {
			return
		}
		select {
		case p.events <- event{kind: evDiagnose, diag: diagResult{seq: seq, msg: "playback failed: " + p.sanitize(msg)}}:
		case <-ctx.Done():
		case <-p.closedCtx.Done():
		}
	}()
}

// cancelProbe aborts an in-flight failure probe, if any. Engine goroutine
// only.
func (p *Player) cancelProbe() {
	if p.probeCancel != nil {
		p.probeCancel()
		p.probeCancel = nil
	}
}
