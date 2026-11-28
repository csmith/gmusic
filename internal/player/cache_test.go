package player

import (
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCacheKeyIgnoresAuthParamsButRetainsIdentity(t *testing.T) {
	const stream = "https://nav.example.com/rest/stream/abc123"
	withAuth := func(extra string) string {
		return stream + "?u=alice&t=TOKEN&s=SALT&v=1.16&c=gmusic" + extra
	}

	fresh1 := cacheKey(withAuth("&maxBitRate=320&format=mp3"))
	fresh2 := cacheKey(stream + "?u=alice&t=NEWTOKEN&s=NEWSALT&v=1.16&c=gmusic&format=mp3&maxBitRate=320")
	assert.Equal(t, fresh1, fresh2, "fresh salt/token must not change the key")

	// Transcoding / rendition params are retained.
	assert.NotEqual(
		t,
		fresh1,
		cacheKey(withAuth("&maxBitRate=128&format=mp3")),
		"different maxBitRate must produce a different key",
	)
	assert.NotEqual(t, fresh1, cacheKey(withAuth("&format=raw")), "different format must produce a different key")
	// Track identity is retained (path and id).
	assert.NotEqual(
		t,
		fresh1,
		cacheKey("https://nav.example.com/rest/stream/def456?u=alice&t=X&s=Y"),
		"different track must produce a different key",
	)
	// Server isolation.
	assert.NotEqual(
		t,
		fresh1,
		cacheKey("https://other.example.com/rest/stream/abc123?u=alice&t=X&s=Y"),
		"different server must produce a different key",
	)
	// User isolation (query username and basic-auth user info).
	assert.NotEqual(
		t,
		fresh1,
		cacheKey("https://nav.example.com/rest/stream/abc123?u=bob&t=X&s=Y"),
		"different user must produce a different key",
	)
	assert.NotEqual(
		t,
		cacheKey("https://alice:secret@nav.example.com/rest/stream/abc123"),
		cacheKey("https://bob:secret@nav.example.com/rest/stream/abc123"),
		"different basic-auth users must produce different keys",
	)
	// Scheme isolation.
	assert.NotEqual(
		t,
		fresh1,
		cacheKey("http://nav.example.com/rest/stream/abc123?u=alice&t=X&s=Y"),
		"different scheme must produce a different key",
	)

	// The key is a bare digest: no credentials, hosts or file names leak.
	for _, u := range []string{
		withAuth("&maxBitRate=320"),
		"https://alice:SUPERSECRET@nav.example.com/music/secret-file-name.flac",
		"not a url at all",
	} {
		k := cacheKey(u)
		assert.Regexp(t, `^[0-9a-f]{64}$`, k, "key for %q is not a bare hex digest", u)
		assert.NotContains(t, k, "SECRET", "key reveals parts of %q", u)
		assert.NotContains(t, k, "alice", "key reveals parts of %q", u)
		assert.NotContains(t, k, ".flac", "key reveals parts of %q", u)
	}
}

func TestSanitizeURLQueryStripsCredentialsOnly(t *testing.T) {
	out := sanitizeURLQuery(url.Values{
		"u":      {"alice"},
		"t":      {"tok"},
		"s":      {"salt"},
		"id":     {"42"},
		"format": {"mp3"},
	})
	assert.NotContains(t, out, "t", "t (token) should be stripped")
	assert.NotContains(t, out, "s", "s (salt) should be stripped")
	assert.Equal(t, "alice", out.Get("u"), "non-auth params lost: %v", out)
	assert.Equal(t, "42", out.Get("id"), "non-auth params lost: %v", out)
	assert.Equal(t, "mp3", out.Get("format"), "non-auth params lost: %v", out)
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
		assert.Contains(t, got, c.wantSub, "sanitize(%q)", c.in)
		assert.NotContains(t, got, c.wantAbsent, "sanitize(%q) leaks", c.in)
	}
}

func TestCacheEvictionBoundAndActiveProtection(t *testing.T) {
	c, err := newAudioCache(t.TempDir(), 1<<20, 60)
	require.NoError(t, err, "newAudioCache")
	old := filepath.Join(c.filesDir, "old")
	fresh := filepath.Join(c.filesDir, "fresh")
	writeFile(t, old, strings.Repeat("a", 40))
	writeFile(t, fresh, strings.Repeat("b", 40))
	stampMtime(t, old, time.Now().Add(-2*time.Hour)) // LRU order: old first

	// Total 80 > 60 → evict until 60. "old" is the active track and must
	// survive; "fresh" goes.
	c.setActive("old")
	c.evict()
	_, err = os.Stat(old)
	require.NoError(t, err, "active cached track was evicted")
	_, err = os.Stat(fresh)
	require.ErrorIs(t, err, fs.ErrNotExist, "fresh file should have been evicted")

	// No longer active: "old" becomes evictable.
	after := filepath.Join(c.filesDir, "after")
	writeFile(t, after, strings.Repeat("c", 40))
	c.setActive("")
	c.evict()
	_, err = os.Stat(old)
	require.ErrorIs(t, err, fs.ErrNotExist, "old file should have been evicted once inactive")
	_, err = os.Stat(after)
	require.NoError(t, err, "newest file must be kept")
}

func TestTmpCleanupRemovesStalePartials(t *testing.T) {
	dir := t.TempDir()
	c, err := newAudioCache(dir, 1<<20, 1<<30)
	require.NoError(t, err, "newAudioCache")
	stale := filepath.Join(c.filesDir, ".stale.tmp-1")
	recent := filepath.Join(c.filesDir, ".recent.tmp-2")
	writeFile(t, stale, "x")
	writeFile(t, recent, "y")
	stampMtime(t, stale, time.Now().Add(-2*time.Hour))

	// A fresh instance cleans stale partials but leaves recent ones.
	c2, err := newAudioCache(dir, 1<<20, 1<<30)
	require.NoError(t, err, "newAudioCache")
	_, err = os.Stat(stale)
	require.ErrorIs(t, err, fs.ErrNotExist, "stale tmp file should be removed")
	_, err = os.Stat(recent)
	require.NoError(t, err, "recent tmp file should be kept")
	_ = c2
}

func TestStoreFailureCachesNothing(t *testing.T) {
	c, err := newAudioCache(t.TempDir(), 1<<20, 1<<30)
	require.NoError(t, err, "newAudioCache")
	failure := errors.New("download failed")
	err = c.store(
		"key1",
		func(w io.Writer) error {
			_, _ = io.WriteString(w, "partial")
			return failure
		},
	)
	require.ErrorIs(t, err, failure)
	_, ok := c.peek("key1")
	assert.False(t, ok, "failed download must not be cached")
	assert.Empty(t, tmpFiles(t, c), "temporary file left behind")
}

func TestEvictionSkipsInProgressDownloads(t *testing.T) {
	c, err := newAudioCache(t.TempDir(), 1<<20, 4)
	require.NoError(t, err, "newAudioCache")
	partial := filepath.Join(c.filesDir, ".key2.tmp-1")
	writeFile(t, partial, "in progress")
	storeFile(t, c, "key1", "1234")
	_, err = os.Stat(partial)
	require.NoError(t, err, "eviction must not delete an in-progress download")
	_, ok := c.peek("key1")
	assert.True(t, ok, "temporary files must not count towards the bound")
}

// storeFile caches content under key the way a finished download does.
func storeFile(t *testing.T, c *audioCache, key, content string) {
	t.Helper()
	err := c.store(
		key,
		func(w io.Writer) error {
			_, err := io.WriteString(w, content)
			return err
		},
	)
	require.NoError(t, err, "store %s", key)
}

// tmpFiles lists the cache's in-progress downloads.
func tmpFiles(t *testing.T, c *audioCache) []string {
	t.Helper()
	entries, err := os.ReadDir(c.filesDir)
	require.NoError(t, err, "read cache dir")
	var names []string
	for _, e := range entries {
		if isTmpName(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600), "write %s", path)
}

func stampMtime(t *testing.T, path string, mod time.Time) {
	t.Helper()
	require.NoError(t, os.Chtimes(path, mod, mod), "chtimes %s", path)
}
