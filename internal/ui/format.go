package ui

import (
	"errors"
	"math"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
)

// formatDuration renders a duration in seconds as m:ss, or h:mm:ss once it
// passes an hour, the form Navidrome itself uses. Negative input (a position
// before the start of a stream, say) clamps to zero.
func formatDuration(seconds int) string {
	if seconds < 0 {
		seconds = 0
	}
	h := seconds / 3600
	m := (seconds % 3600) / 60
	s := seconds % 60
	if h > 0 {
		return itoa(h) + ":" + pad2(m) + ":" + pad2(s)
	}
	return itoa(m) + ":" + pad2(s)
}

// playlistSummary renders the "12 tracks · 47:03" line under a playlist or
// playlist title, pluralising correctly down to zero and one.
func playlistSummary(count, durationSeconds int) string {
	if count < 0 {
		// A server should never report a negative song count; clamp rather
		// than render an empty number.
		count = 0
	}
	noun := "tracks"
	switch count {
	case 1:
		noun = "track"
	}
	return itoa(count) + " " + noun + " · " + formatDuration(durationSeconds)
}

// trackPositionTag renders a track's album position as a "#N" tag for the
// album column. An unknown position (0 or less) yields no tag.
func trackPositionTag(n int) string {
	if n <= 0 {
		return ""
	}
	return "#" + itoa(n)
}

// clamp01 confines a progress ratio to [0, 1]; positions can briefly exceed
// the reported duration while mpv buffers ahead.
func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// sliderToVolume maps the volume slider's 0..1 value onto the 0..100 scale
// shared by the config, the player and mpv itself, rounded to a tenth so a
// float32 slider step never persists as 69.9999988079071.
func sliderToVolume(v float32) float64 {
	return math.Round(clamp01(float64(v))*1000) / 10
}

// validateConnectInput returns the message to show for invalid connection
// form input, or "" when it would be accepted. Password may be empty: some
// Subsonic servers need only a username.
func validateConnectInput(serverURL, username string) string {
	if strings.TrimSpace(serverURL) == "" {
		return "Enter a server URL."
	}
	if strings.TrimSpace(username) == "" {
		return "Enter a username."
	}
	return ""
}

// redactURLs replaces every http(s):// URL-shaped run in msg with "<url>".
// Streaming URLs embed the Subsonic auth token and salt, so an error that
// echoed one must never reach the UI or the log.
func redactURLs(msg string) string {
	var b strings.Builder
	for {
		i := strings.Index(msg, "http")
		if i < 0 {
			b.WriteString(msg)
			return b.String()
		}
		rest := msg[i:]
		if !strings.HasPrefix(rest, "http://") && !strings.HasPrefix(rest, "https://") {
			// Just the bare word "http"; keep scanning after it.
			b.WriteString(msg[:i+len("http")])
			msg = msg[i+len("http"):]
			continue
		}
		b.WriteString(msg[:i])
		j := strings.IndexAny(rest, " \t\n\r\"'(")
		if j < 0 {
			b.WriteString("<url>")
			return b.String()
		}
		b.WriteString("<url>")
		msg = rest[j:]
	}
}

// sanitizeErr makes an error safe to show and log: credentials never appear
// in navidrome errors, but player errors can quote stream URLs, which do.
func sanitizeErr(err error) string {
	return redactURLs(err.Error())
}

// hostForLog reduces a server URL to its host:port for log lines, so
// connections can be told apart without logging credentials, paths or
// query strings. It returns "" when no usable host can be extracted.
func hostForLog(serverURL string) string {
	u, err := url.Parse(serverURL)
	if err != nil {
		return ""
	}
	return u.Host
}

// friendlyPlayerError turns a player.New failure into something actionable.
// The common case by far is mpv missing from PATH.
func friendlyPlayerError(err error) string {
	msg := sanitizeErr(err)
	if errors.Is(err, exec.ErrNotFound) ||
		strings.Contains(msg, "executable file not found") ||
		strings.Contains(strings.ToLower(msg), "mpv") && strings.Contains(strings.ToLower(msg), "not found") {
		return "mpv was not found. Install it (e.g. pacman -S mpv or apt install mpv), then try again."
	}
	return msg
}

// itoa formats an integer in decimal.
func itoa(n int) string {
	return itoa64(int64(n))
}

// itoa64 formats a non-negative-friendly integer in decimal; negative
// values render with a leading minus sign.
func itoa64(n int64) string {
	return strconv.FormatInt(n, 10)
}

// pad2 zero-pads a two-digit component.
func pad2(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}
