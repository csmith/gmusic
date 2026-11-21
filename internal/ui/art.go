package ui

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gioui.org/op/paint"

	"chameth.com/gmusic/internal/navidrome"
)

// currentArtLocked resolves the playing track's metadata, its cover id and
// the cached decoded cover, if one has been fetched. ok reports whether the
// playing track's session metadata is known at all (it may be known even
// when the track has no art ids). Call with a.mu held.
func (a *App) currentArtLocked() (meta navidrome.Track, ok bool, cover string, art paint.ImageOp) {
	id := nowPlayingID(a.st.ps)
	if id == "" {
		return navidrome.Track{}, false, "", paint.ImageOp{}
	}
	meta, ok = a.metaByID[id]
	if !ok {
		// The playing track belongs to a list this session has not (or no
		// longer) loaded: show the placeholder rather than guess.
		return navidrome.Track{}, false, "", paint.ImageOp{}
	}
	cover = coverIDOf(meta)
	return meta, true, cover, a.artCache[cover]
}

// coverIDOf is the id a track's cover is fetched by: its own cover art,
// else its album's.
func coverIDOf(meta navidrome.Track) string {
	return cmp.Or(meta.CoverArt, meta.AlbumID)
}

// maybeFetchArt starts the current track's cover fetch when its art is known
// but not cached.
func (a *App) maybeFetchArt() {
	if a.snap.curCover == "" || a.snap.curArt != (paint.ImageOp{}) {
		return
	}
	a.ensureArt(a.snap.curCover)
}

// fetchCurrentArt is maybeFetchArt from live state rather than the frame's,
// so media clients get the cover even while the window draws no frames.
func (a *App) fetchCurrentArt() {
	a.mu.Lock()
	_, _, cover, art := a.currentArtLocked()
	a.mu.Unlock()
	if cover != "" && art == (paint.ImageOp{}) {
		a.ensureArt(cover)
	}
}

// artFetchSize is the pixel size requested from the server: large enough for
// the box on hi-dpi displays, small enough to decode quickly.
const artFetchSize = 600

// artRetryDelay is the wait before asking the server again for a cover that
// failed.
const artRetryDelay = time.Minute

// ensureArt starts at most one fetch for the given cover id; a newer
// request always supersedes an older one through the art sequence.
func (a *App) ensureArt(coverID string) {
	a.mu.Lock()
	if a.artInflight == coverID || a.st.client == nil {
		a.mu.Unlock()
		return
	}
	if _, cached := a.artCache[coverID]; cached {
		a.mu.Unlock()
		return
	}
	if until, failed := a.artFailAfter[coverID]; failed && time.Now().Before(until) {
		a.mu.Unlock()
		return
	}
	a.artSeq++
	seq := a.artSeq
	a.artInflight = coverID
	client, gen, server := a.st.client, a.st.gen, a.st.creds.ServerURL
	a.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, requestTimeout)
		defer cancel()
		img, err := client.CoverArt(ctx, coverID, artFetchSize)
		var artPath string
		var pruned []string
		if err == nil && a.cacheDir != "" {
			var ferr error
			artPath, pruned, ferr = saveArtFile(filepath.Join(a.cacheDir, "art"), artFileName(server, coverID), img)
			if ferr != nil {
				a.log.Warn("saving cover art for media clients failed", "err", ferr)
			}
		}

		a.mu.Lock()
		defer a.mu.Unlock()
		a.dropArtFilesLocked(pruned)
		if seq != a.artSeq || gen != a.st.gen {
			return // a newer request or a newer session owns the art state
		}
		a.artInflight = ""
		if err != nil {
			a.artFailAfter[coverID] = time.Now().Add(artRetryDelay)
			a.log.Warn("fetching cover art failed", "err", err)
			return
		}
		a.storeArtLocked(coverID, img)
		if artPath != "" {
			a.artFiles[coverID] = artPath
		}
		a.invalidate()
	}()
}

// artFileLimit is how many cover files are kept on disk for media clients.
const artFileLimit = 32

// artFileName hashes server and cover id, keeping servers apart and server
// text out of the path.
func artFileName(server, coverID string) string {
	sum := sha256.Sum256([]byte(strings.TrimRight(server, "/") + "\x00" + coverID))
	return hex.EncodeToString(sum[:16]) + ".jpg"
}

// saveArtFile writes (or reuses and touches) a cover's JPEG, then prunes the
// least recently used beyond artFileLimit, returning their paths.
func saveArtFile(dir, name string, img image.Image) (path string, pruned []string, err error) {
	path = filepath.Join(dir, name)
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		if err := writeArtFile(dir, path, img); err != nil {
			return "", nil, err
		}
	}
	return path, pruneArtFiles(dir), nil
}

func writeArtFile(dir, path string, img image.Image) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".cover-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	err = jpeg.Encode(f, img, &jpeg.Options{Quality: 90})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// pruneArtFiles removes the least recently used covers beyond artFileLimit.
func pruneArtFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type file struct {
		path string
		mod  time.Time
	}
	var files []file
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".jpg" || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, file{filepath.Join(dir, e.Name()), info.ModTime()})
	}
	if len(files) <= artFileLimit {
		return nil
	}
	slices.SortFunc(files, func(x, y file) int { return y.mod.Compare(x.mod) })
	var pruned []string
	for _, f := range files[artFileLimit:] {
		if os.Remove(f.path) == nil {
			pruned = append(pruned, f.path)
		}
	}
	return pruned
}

// dropArtFilesLocked forgets cover files that were removed from disk. Call
// with a.mu held.
func (a *App) dropArtFilesLocked(paths []string) {
	for cover, p := range a.artFiles {
		if slices.Contains(paths, p) {
			delete(a.artFiles, cover)
		}
	}
}

// artCacheLimit is how many decoded covers are kept, enough to absorb
// next/previous toggling.
const artCacheLimit = 8

// storeArtLocked adds a decoded cover to the FIFO-bounded cache. The
// decoded image is converted to a GPU-friendly ImageOp exactly once, at
// store time — never per frame. Call with a.mu held.
func (a *App) storeArtLocked(coverID string, img image.Image) {
	if _, cached := a.artCache[coverID]; !cached {
		a.artOrder = append(a.artOrder, coverID)
		if len(a.artOrder) > artCacheLimit {
			delete(a.artCache, a.artOrder[0])
			a.artOrder = a.artOrder[1:]
		}
	}
	a.artCache[coverID] = paint.NewImageOp(img)
}
