package ui

import (
	"context"
	"image"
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
	cover = meta.CoverArt
	if cover == "" {
		cover = meta.AlbumID
	}
	return meta, true, cover, a.artCache[cover]
}

// maybeFetchArt starts the current track's cover fetch when its art is known
// but not cached.
func (a *App) maybeFetchArt() {
	if a.snap.curCover == "" || a.snap.curArt != (paint.ImageOp{}) {
		return
	}
	a.ensureArt(a.snap.curCover)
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
	client, gen := a.st.client, a.st.gen
	a.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, requestTimeout)
		defer cancel()
		img, err := client.CoverArt(ctx, coverID, artFetchSize)

		a.mu.Lock()
		defer a.mu.Unlock()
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
		a.invalidate()
	}()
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
