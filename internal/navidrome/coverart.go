package navidrome

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // decode the formats Navidrome serves covers in
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"strconv"

	_ "golang.org/x/image/webp"
)

// maxCoverPixels bounds the dimensions of a decoded cover, so a hostile or
// broken server cannot make gmusic decode an absurdly large image.
const maxCoverPixels = 4096

// CoverArt fetches and decodes the cover image with the given id — a
// track's coverArt id, an album id, anything the server accepts. With
// size > 0 the server is asked to downscale to size×size pixels. The
// endpoint answers with raw image bytes rather than the JSON envelope, so
// it is fetched separately with the same error hygiene as every other
// call: no URLs, credentials, reason phrases or server text in errors.
func (c *Client) CoverArt(ctx context.Context, id string, size int) (image.Image, error) {
	if id == "" {
		return nil, errors.New("navidrome: cover art id is empty")
	}
	extra := url.Values{
		"id": []string{id},
	}
	if size > 0 {
		extra.Set("size", strconv.Itoa(size))
	}
	u, err := c.endpointURL("getCoverArt", extra)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		// Unreachable for the URLs built here; never wrap the *url.Error,
		// which embeds the authenticated URL.
		return nil, errors.New("navidrome: build getCoverArt request")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, transportError("getCoverArt", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("navidrome: getCoverArt returned HTTP status %d", resp.StatusCode)
	}
	// The size limit bounds the raw download; the dimension check below
	// bounds what decoding it may allocate.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, errors.New("navidrome: read getCoverArt response")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("navidrome: getCoverArt returned an undecodable image")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxCoverPixels || cfg.Height > maxCoverPixels {
		return nil, fmt.Errorf("navidrome: getCoverArt image of %dx%d pixels is out of bounds", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("navidrome: getCoverArt returned an undecodable image")
	}
	return img, nil
}
