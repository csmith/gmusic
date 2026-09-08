package player

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// downloader fetches tracks into the audio cache. Downloads are bounded in
// size and time, cancellable via context, and transient network failures are
// retried with exponential backoff.
type downloader struct {
	client     *http.Client
	cache      *audioCache
	maxFile    int64
	timeout    time.Duration // per attempt, covers headers + full body
	attempts   int
	backoff    time.Duration // base delay before retry n
	backoffMax time.Duration
	redact     func(string) string
}

// permanentError marks failures that a retry cannot fix (HTTP 4xx, size
// bound exceeded, invalid URL, empty body).
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// transientError marks failures worth retrying (network errors, timeouts,
// HTTP 408/429/5xx). The wrapped message is always pre-redacted: http client
// errors (*url.Error) embed the full request URL including stream tokens.
type transientError struct{ err error }

func (e transientError) Error() string { return e.err.Error() }
func (e transientError) Unwrap() error { return e.err }

func isTransientStatus(code int) bool {
	return code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests ||
		code >= 500
}

// readHead consumes up to sniffLen leading bytes of resp.Body.
func readHead(resp *http.Response) []byte {
	head := make([]byte, sniffLen)
	n, _ := io.ReadFull(resp.Body, head)
	return head[:n]
}

// fetch downloads rawURL into the cache under key. It returns nil once the
// file is atomically in place.
func (d *downloader) fetch(ctx context.Context, rawURL, key string) error {
	var lastErr error
	for attempt := 0; attempt < d.attempts; attempt++ {
		if attempt > 0 {
			delay := d.backoff << (attempt - 1)
			if delay > d.backoffMax || delay <= 0 {
				delay = d.backoffMax
			}
			t := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		err := d.fetchOnce(ctx, rawURL, key)
		if err == nil {
			return nil
		}
		var trans transientError
		if !errors.As(err, &trans) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lastErr = err
	}
	return lastErr
}

func (d *downloader) fetchOnce(ctx context.Context, rawURL, key string) error {
	actx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(actx, http.MethodGet, rawURL, nil)
	if err != nil {
		// Parsing failed; the URL itself is never echoed back.
		return permanentError{errors.New("invalid track URL")}
	}
	req.Header.Set("User-Agent", "gmusic-player/0.1")

	resp, err := d.client.Do(req)
	if err != nil {
		// Deliberately NOT wrapping with %w: err is a *url.Error whose
		// message contains the full token-bearing URL. Store only the
		// redacted text and keep retryability via the transientError mark.
		return transientError{errors.New(d.redact(err.Error()))}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// The error body may still carry a Subsonic JSON envelope (servers
		// answer some stream failures with non-200 plus JSON); surface its
		// inner message when recognisable. Arbitrary non-Subsonic bodies are
		// never echoed — only the fixed status text is used then.
		msg := fmt.Sprintf("server returned HTTP %d", resp.StatusCode)
		if inner, ok := subsonicFailureMessage(readHead(resp)); ok {
			msg = fmt.Sprintf("server error (HTTP %d): %s", resp.StatusCode, d.redact(inner))
		}
		if isTransientStatus(resp.StatusCode) {
			return transientError{errors.New(msg)}
		}
		return permanentError{errors.New(msg)}
	}
	if resp.ContentLength > d.maxFile {
		return permanentError{fmt.Errorf("track size %d exceeds prefetch limit %d bytes", resp.ContentLength, d.maxFile)}
	}

	// Sniff for a Subsonic JSON failure envelope before caching: servers
	// answer a failed stream with JSON (often HTTP 200) instead of audio,
	// and caching that body would poison the cache with an unplayable file.
	// Any JSON head is rejected — real audio never begins with '{' — so a
	// truncated read can never misclassify a response as audio. Only the
	// parsed server message is used; the raw body is never echoed.
	tmpPath, err := d.cache.newTmpFile(key)
	if err != nil {
		return err
	}
	// The .part file must exist before the first blocking body read so a
	// stalled download is visible in the tmp dir (and cleaned by Close).
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	// Sniff for a Subsonic JSON failure envelope before trusting the body:
	// servers answer a failed stream with JSON (often HTTP 200) instead of
	// audio, and caching that body would poison the cache with an
	// unplayable file. Any JSON head is rejected — real audio never begins
	// with '{' — so a truncated read can never misclassify a response as
	// audio. Only the parsed server message is used; the raw body is never
	// echoed.
	head := readHead(resp)
	if isJSONHead(head) {
		_ = f.Close()
		d.cache.abandon(tmpPath)
		if inner, ok := subsonicFailureMessage(head); ok {
			return permanentError{errors.New("server: " + d.redact(inner))}
		}
		return permanentError{errors.New("server returned JSON instead of audio")}
	}
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.Contains(ct, "json") {
		_ = f.Close()
		d.cache.abandon(tmpPath)
		return permanentError{errors.New("server returned JSON instead of audio")}
	}
	body := io.MultiReader(bytes.NewReader(head), resp.Body)

	n, werr := func() (int64, error) {
		n, err := io.Copy(f, io.LimitReader(body, d.maxFile+1))
		if err != nil {
			_ = f.Close()
			return n, err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return n, err
		}
		return n, f.Close()
	}()
	if werr != nil {
		d.cache.abandon(tmpPath)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return transientError{errors.New(d.redact(werr.Error()))}
	}
	if n > d.maxFile {
		d.cache.abandon(tmpPath)
		return permanentError{fmt.Errorf("track size exceeds prefetch limit %d bytes", d.maxFile)}
	}
	if n == 0 {
		d.cache.abandon(tmpPath)
		return permanentError{errors.New("empty response body")}
	}
	if err := d.cache.finalize(key, tmpPath); err != nil {
		d.cache.abandon(tmpPath)
		return err
	}
	return nil
}
