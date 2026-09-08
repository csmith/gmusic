package player

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// audioCache is a content-addressed on-disk cache of fully downloaded audio
// files. Files live under <dir>/files/<key> and are only ever created by an
// atomic rename from <dir>/tmp/…, so a path returned by get is always a
// complete file. The total cache size is bounded and evicted least-recently
// used, never deleting the currently active track.
type audioCache struct {
	dir      string
	filesDir string
	tmpDir   string
	maxFile  int64
	maxTotal int64

	mu     sync.Mutex
	active string // cache key of the track currently loaded in mpv
}

func newAudioCache(dir string, maxFile, maxTotal int64) (*audioCache, error) {
	c := &audioCache{
		dir:      dir,
		filesDir: filepath.Join(dir, "files"),
		tmpDir:   filepath.Join(dir, "tmp"),
		maxFile:  maxFile,
		maxTotal: maxTotal,
	}
	for _, d := range []string{c.filesDir, c.tmpDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	c.cleanTmp(time.Hour)
	return c, nil
}

// cacheKey derives the cache identity of a track URL.
//
// The identity is sha256 over the URL with per-request credential query
// parameters (salt/token/password/…, see authQueryParams) removed, so keys
// persist across queue recreation even though navidrome.StreamURL mints a
// fresh salt/token every call. Server base (scheme+host), user info, path and
// remaining query parameters (track id, transcoding) are retained, isolating
// different servers, users and renditions from each other. The returned key
// is a bare hex digest: no credentials, host names or file names are exposed
// in cache file names.
func cacheKey(rawURL string) string {
	h := sha256.New()
	if u, err := url.Parse(rawURL); err == nil && u.Scheme != "" && u.Host != "" {
		b := &strings.Builder{}
		b.WriteString(strings.ToLower(u.Scheme))
		b.WriteByte(0)
		if u.User != nil {
			b.WriteString(u.User.String())
		}
		b.WriteByte(0)
		b.WriteString(strings.ToLower(u.Host))
		b.WriteByte(0)
		b.WriteString(u.EscapedPath())
		b.WriteByte(0)
		q := sanitizeURLQuery(u.Query())
		type kv struct {
			name string
			vals []string
		}
		kvs := make([]kv, 0, len(q))
		for k, vs := range q {
			kvs = append(kvs, kv{name: strings.ToLower(k), vals: vs})
		}
		sort.Slice(kvs, func(i, j int) bool { return kvs[i].name < kvs[j].name })
		for _, kv := range kvs {
			b.WriteString(kv.name)
			b.WriteByte('=')
			vals := append([]string(nil), kv.vals...)
			sort.Strings(vals)
			b.WriteString(strings.Join(vals, "\x00"))
			b.WriteByte(0)
		}
		h.Write([]byte(b.String()))
	} else {
		// Not a parseable remote URL: still a stable, non-revealing digest.
		h.Write([]byte(rawURL))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (c *audioCache) path(key string) string {
	return filepath.Join(c.filesDir, key)
}

// peek reports whether key is cached, without touching recency metadata.
func (c *audioCache) peek(key string) (string, bool) {
	p := c.path(key)
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return "", false
	}
	return p, true
}

// get returns the cached file path for key and refreshes its recency.
func (c *audioCache) get(key string) (string, bool) {
	p, ok := c.peek(key)
	if !ok {
		return "", false
	}
	now := time.Now()
	_ = os.Chtimes(p, now, now) // best-effort LRU touch
	return p, true
}

// setActive records which cached track mpv is playing so eviction keeps it.
func (c *audioCache) setActive(key string) {
	c.mu.Lock()
	c.active = key
	c.mu.Unlock()
}

// newTmpFile creates a unique temporary file for an in-progress download.
func (c *audioCache) newTmpFile(key string) (string, error) {
	name := key + ".part-" + randHex(6)
	return filepath.Join(c.tmpDir, name), nil
}

// finalize atomically moves a fully downloaded temporary file into the cache
// and trims the cache back inside its size bound.
func (c *audioCache) finalize(key, tmpPath string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.Rename(tmpPath, c.path(key)); err != nil {
		return err
	}
	c.evictLocked()
	return nil
}

// evict deletes least-recently-used cache files until the total size is back
// within the bound. The active track is never deleted.
func (c *audioCache) evict() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictLocked()
}

func (c *audioCache) evictLocked() {
	entries, err := os.ReadDir(c.filesDir)
	if err != nil {
		return
	}
	type item struct {
		path string
		key  string
		size int64
		mod  time.Time
	}
	items := make([]item, 0, len(entries))
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, item{
			path: filepath.Join(c.filesDir, e.Name()),
			key:  e.Name(),
			size: info.Size(),
			mod:  info.ModTime(),
		})
		total += info.Size()
	}
	if total <= c.maxTotal {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mod.Before(items[j].mod) })
	for _, it := range items {
		if total <= c.maxTotal {
			break
		}
		if it.key == c.active {
			continue
		}
		if err := os.Remove(it.path); err == nil {
			total -= it.size
		}
	}
}

// abandon removes a temporary download file (error / cancel path).
func (c *audioCache) abandon(tmpPath string) {
	_ = os.Remove(tmpPath)
}

// cleanTmp removes stale partial downloads left behind by crashes.
func (c *audioCache) cleanTmp(maxAge time.Duration) {
	entries, err := os.ReadDir(c.tmpDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		var fi fs.FileInfo
		if fi, err = e.Info(); err != nil {
			continue
		}
		if fi.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(c.tmpDir, e.Name()))
		}
	}
}
