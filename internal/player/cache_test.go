package player

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestCacheKeyIgnoresAuthParamsButRetainsIdentity(t *testing.T) {
	const stream = "https://nav.example.com/rest/stream/abc123"
	withAuth := func(extra string) string {
		return stream + "?u=alice&t=TOKEN&s=SALT&v=1.16&c=gmusic" + extra
	}

	fresh1 := cacheKey(withAuth("&maxBitRate=320&format=mp3"))
	fresh2 := cacheKey(stream + "?u=alice&t=NEWTOKEN&s=NEWSALT&v=1.16&c=gmusic&format=mp3&maxBitRate=320")
	if fresh1 != fresh2 {
		t.Errorf("fresh salt/token must not change the key:\n %s\n %s", fresh1, fresh2)
	}

	// Transcoding / rendition params are retained.
	if k := cacheKey(withAuth("&maxBitRate=128&format=mp3")); k == fresh1 {
		t.Error("different maxBitRate must produce a different key")
	}
	if k := cacheKey(withAuth("&format=raw")); k == fresh1 {
		t.Error("different format must produce a different key")
	}
	// Track identity is retained (path and id).
	if k := cacheKey("https://nav.example.com/rest/stream/def456?u=alice&t=X&s=Y"); k == fresh1 {
		t.Error("different track must produce a different key")
	}
	// Server isolation.
	if k := cacheKey("https://other.example.com/rest/stream/abc123?u=alice&t=X&s=Y"); k == fresh1 {
		t.Error("different server must produce a different key")
	}
	// User isolation (query username and basic-auth user info).
	if k := cacheKey("https://nav.example.com/rest/stream/abc123?u=bob&t=X&s=Y"); k == fresh1 {
		t.Error("different user must produce a different key")
	}
	if k := cacheKey("https://alice:secret@nav.example.com/rest/stream/abc123"); k == cacheKey("https://bob:secret@nav.example.com/rest/stream/abc123") {
		t.Error("different basic-auth users must produce different keys")
	}
	// Scheme isolation.
	if k := cacheKey("http://nav.example.com/rest/stream/abc123?u=alice&t=X&s=Y"); k == fresh1 {
		t.Error("different scheme must produce a different key")
	}

	// The key is a bare digest: no credentials, hosts or file names leak.
	hexRe := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, u := range []string{
		withAuth("&maxBitRate=320"),
		"https://alice:SUPERSECRET@nav.example.com/music/secret-file-name.flac",
		"not a url at all",
	} {
		k := cacheKey(u)
		if !hexRe.MatchString(k) {
			t.Errorf("key %q for %q is not a bare hex digest", k, u)
		}
		if strings.Contains(k, "SECRET") || strings.Contains(k, "alice") || strings.Contains(k, ".flac") {
			t.Errorf("key %q reveals parts of %q", k, u)
		}
	}
}

func TestSanitizeURLQueryStripsCredentialsOnly(t *testing.T) {
	q := url.Values{"u": {"alice"}, "t": {"tok"}, "s": {"salt"}, "id": {"42"}, "format": {"mp3"}}
	out := sanitizeURLQuery(q)
	if _, ok := out["t"]; ok {
		t.Error("t (token) should be stripped")
	}
	if _, ok := out["s"]; ok {
		t.Error("s (salt) should be stripped")
	}
	if out.Get("u") != "alice" || out.Get("id") != "42" || out.Get("format") != "mp3" {
		t.Errorf("non-auth params lost: %v", out)
	}
}

func TestSanitizerRedactsURLsAndPaths(t *testing.T) {
	sanitize := newSanitizer("/home/user/.cache/gmusic", "/run/user/1000")
	cases := []struct{ in, wantSub, wantAbsent string }{
		{
			in:         `Get "https://nav.example.com/rest/stream/1?t=SECRET&s=SALT": context canceled`,
			wantSub:    `[redacted]`,
			wantAbsent: "SECRET",
		},
		{
			in:         "mpv: failed to open /home/user/.cache/gmusic/audio/files/abc123",
			wantSub:    "[path]",
			wantAbsent: "/home/user",
		},
		{
			in:         "cannot connect to /run/user/1000/gmusic-mpv-1-ab.sock",
			wantSub:    "[path]",
			wantAbsent: "/run/user/1000",
		},
		{
			// DNS-resolution form: no address after the transport, only the
			// host name — previously slipped past the conn redaction.
			in:         "dial tcp: lookup secret.host.invalid: no such host",
			wantSub:    "[conn]",
			wantAbsent: "secret.host",
		},
		{
			in:         "proxyconnect tcp: lookup proxy.corp.internal: no such host",
			wantSub:    "[conn]",
			wantAbsent: "proxy.corp",
		},
		{
			in:         `Get "https://nav.example.com/stream?t=SECRET": dial tcp: lookup nav.example.com: no such host`,
			wantSub:    "[conn]",
			wantAbsent: "nav.example.com",
		},
	}
	for _, c := range cases {
		got := sanitize(c.in)
		if !strings.Contains(got, c.wantSub) {
			t.Errorf("sanitize(%q) = %q, want it to contain %q", c.in, got, c.wantSub)
		}
		if strings.Contains(got, c.wantAbsent) {
			t.Errorf("sanitize(%q) = %q, leaks %q", c.in, got, c.wantAbsent)
		}
	}
}

func TestCacheEvictionBoundAndActiveProtection(t *testing.T) {
	dir := t.TempDir()
	c, err := newAudioCache(dir, 1<<20, 60)
	if err != nil {
		t.Fatalf("newAudioCache: %v", err)
	}
	old := filepath.Join(c.filesDir, "old")
	fresh := filepath.Join(c.filesDir, "fresh")
	writeFile(t, old, strings.Repeat("a", 40))
	writeFile(t, fresh, strings.Repeat("b", 40))
	stampMtime(t, old, time.Now().Add(-2*time.Hour)) // LRU order: old first

	// Total 80 > 60 → evict until 60. "old" is the active track and must
	// survive; "fresh" goes.
	c.setActive("old")
	c.evict()
	if _, err := os.Stat(old); err != nil {
		t.Errorf("active cached track was evicted: %v", err)
	}
	if _, err := os.Stat(fresh); !os.IsNotExist(err) {
		t.Errorf("fresh file should have been evicted: %v", err)
	}

	// No longer active: "old" becomes evictable.
	after := filepath.Join(c.filesDir, "after")
	writeFile(t, after, strings.Repeat("c", 40))
	c.setActive("")
	c.evict()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("old file should have been evicted once inactive: %v", err)
	}
	if _, err := os.Stat(after); err != nil {
		t.Errorf("newest file must be kept: %v", err)
	}
}

func TestTmpCleanupRemovesStalePartials(t *testing.T) {
	dir := t.TempDir()
	c, err := newAudioCache(dir, 1<<20, 1<<30)
	if err != nil {
		t.Fatalf("newAudioCache: %v", err)
	}
	stale := filepath.Join(c.tmpDir, "stale.part")
	recent := filepath.Join(c.tmpDir, "recent.part")
	writeFile(t, stale, "x")
	writeFile(t, recent, "y")
	stampMtime(t, stale, time.Now().Add(-2*time.Hour))

	// A fresh instance cleans stale partials but leaves recent ones.
	c2, err := newAudioCache(dir, 1<<20, 1<<30)
	if err != nil {
		t.Fatalf("newAudioCache: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale tmp file should be removed: %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("recent tmp file should be kept: %v", err)
	}
	_ = c2
}

func TestFinalizeIsAtomicRenameIntoFiles(t *testing.T) {
	c, err := newAudioCache(t.TempDir(), 1<<20, 1<<30)
	if err != nil {
		t.Fatalf("newAudioCache: %v", err)
	}
	tmp, err := c.newTmpFile("key1")
	if err != nil {
		t.Fatalf("newTmpFile: %v", err)
	}
	writeFile(t, tmp, "audio-bytes")
	if err := c.finalize("key1", tmp); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	got, ok := c.peek("key1")
	if !ok {
		t.Fatal("finalized file not visible in cache")
	}
	data, err := os.ReadFile(got)
	if err != nil || string(data) != "audio-bytes" {
		t.Fatalf("cached content = %q, %v", data, err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("tmp file should be gone after rename: %v", err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func stampMtime(t *testing.T, path string, mod time.Time) {
	t.Helper()
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}
