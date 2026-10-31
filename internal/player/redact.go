package player

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// urlPattern matches remote and local resource locators that may embed
// credentials (stream tokens, basic auth, signed query strings). Anything it
// matches is replaced before an error string can reach State.Error, a
// returned error, or any log output. The character class stops at whitespace
// and quotes so wrapped forms like `Get "https://…": context canceled` are
// covered too.
var urlPattern = regexp.MustCompile(`(?i)\b(?:https?|file|rtmps?|mms|ftp)://[^\s"'\\<>]+`)

// connPattern matches transport-layer addresses in network errors
// (e.g. `dial tcp 10.0.0.5:443`) and resolver errors that name the host
// (e.g. `dial tcp: lookup secret.host: no such host`), which would otherwise
// reveal server addresses or host names even after the URL itself is gone.
var connPattern = regexp.MustCompile(
	`\b(?:dial|read|write|proxyconnect)\s+(?:tcp|udp|ip)` +
		`(?:\s+\S+|:\s*(?:lookup\s+)?\S+)`,
)

// newSanitizer builds the package-wide redaction function. It strips
// URL-shaped substrings and replaces known local directory prefixes (cache
// dir, IPC socket dir) so neither credentials nor user names / file names can
// leak through error text. Never wrap raw *url.Error or mpv error strings
// with %w; pass them through a sanitizer instead.
func newSanitizer(dirs ...string) func(string) string {
	clean := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d != "" {
			clean = append(clean, d)
		}
	}
	// Longest paths first so nested prefixes are fully redacted.
	sort.Slice(clean, func(i, j int) bool { return len(clean[i]) > len(clean[j]) })
	return func(in string) string {
		out := in
		for _, d := range clean {
			out = strings.ReplaceAll(out, d, "[path]")
		}
		out = urlPattern.ReplaceAllString(out, "[redacted]")
		return connPattern.ReplaceAllString(out, "[conn]")
	}
}

// authQueryParams are query parameters that carry per-request credentials.
// They are excluded from cache identity: navidrome.StreamURL (and Subsonic
// APIs generally) mint a fresh salt/token for every call, so a key derived
// from them could never persist across queue recreation. Everything else —
// server base, username, track id/path, transcoding params — is retained.
var authQueryParams = map[string]bool{
	"s":            true, // Subsonic salt
	"t":            true, // Subsonic token
	"token":        true,
	"salt":         true,
	"password":     true,
	"p":            true, // legacy Subsonic cleartext password
	"auth":         true,
	"jwt":          true,
	"api_key":      true,
	"apikey":       true,
	"access_token": true,
	"sig":          true,
	"signature":    true,
}

func isAuthQueryParam(key string) bool {
	return authQueryParams[strings.ToLower(key)]
}

// sanitizeURLQuery returns a copy of q with credential parameters stripped.
func sanitizeURLQuery(q url.Values) url.Values {
	out := make(url.Values, len(q))
	for k, vs := range q {
		if isAuthQueryParam(k) {
			continue
		}
		out[k] = vs
	}
	return out
}
