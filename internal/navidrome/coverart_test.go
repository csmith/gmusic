package navidrome

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pngBytes encodes a w×h solid image for serving from the fake server. It
// may stop the test, so call it before the server starts, never from a handler.
func pngBytes(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf strings.Builder
	require.NoError(t, png.Encode(&buf, img), "encode png")
	return []byte(buf.String())
}

func TestCoverArtFetchAndDecode(t *testing.T) {
	var lastQuery = map[string][]string{}
	body := pngBytes(t, 3, 2, color.NRGBA{R: 1, G: 2, B: 3, A: 0xff})
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/rest/getCoverArt", r.URL.Path)
				assertAuth(t, r.URL.Query())
				lastQuery = r.URL.Query()
				w.Header().Set("Content-Type", "image/png")
				w.Write(body)
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err, "New")
	img, err := c.CoverArt(context.Background(), "cv-1", 600)
	require.NoError(t, err, "CoverArt")
	assert.Equal(t, image.Pt(3, 2), img.Bounds().Size(), "decoded size")
	assert.Equal(t, []string{"cv-1"}, lastQuery["id"], "id query")
	assert.Equal(t, []string{"600"}, lastQuery["size"], "size query")

	// size 0 omits the parameter entirely.
	_, err = c.CoverArt(context.Background(), "cv-1", 0)
	require.NoError(t, err, "CoverArt with size 0")
	assert.NotContains(t, lastQuery, "size", "size query should be omitted")
}

func TestCoverArtDecodesOtherFormats(t *testing.T) {
	img := image.NewPaletted(image.Rect(0, 0, 3, 2), color.Palette{color.Black})
	var gifBody bytes.Buffer
	require.NoError(t, gif.Encode(&gifBody, img, nil), "encode gif")

	for name, body := range map[string][]byte{
		// A 3×2 lossless WebP; the standard library has no WebP encoder.
		"webp": {
			0x52, 0x49, 0x46, 0x46, 0x20, 0x00, 0x00, 0x00, 0x57, 0x45, 0x42, 0x50,
			0x56, 0x50, 0x38, 0x4c, 0x14, 0x00, 0x00, 0x00, 0x2f, 0x02, 0x40, 0x00,
			0x00, 0x07, 0x50, 0x81, 0x54, 0x08, 0x20, 0x00, 0x0a, 0x9a, 0xfe, 0xc7,
			0x88, 0x88, 0xfe, 0x07,
		},
		"gif": gifBody.Bytes(),
	} {
		t.Run(
			name,
			func(t *testing.T) {
				srv := httptest.NewServer(
					http.HandlerFunc(
						func(w http.ResponseWriter, r *http.Request) {
							w.Write(body)
						},
					),
				)
				defer srv.Close()
				c, err := New(srv.URL, testUser, testPassword)
				require.NoError(t, err, "New")
				img, err := c.CoverArt(context.Background(), "cv", 300)
				require.NoError(t, err, "CoverArt")
				assert.Equal(t, image.Pt(3, 2), img.Bounds().Size(), "decoded size")
			},
		)
	}
}

func TestCoverArtRequiresID(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	require.NoError(t, err, "New")
	_, err = c.CoverArt(context.Background(), "", 300)
	require.Error(t, err)
}

func TestCoverArtFailures(t *testing.T) {
	t.Run(
		"HTTP 500",
		func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						w.WriteHeader(http.StatusInternalServerError)
					},
				),
			)
			defer srv.Close()
			c, _ := New(srv.URL, testUser, testPassword)
			_, err := c.CoverArt(context.Background(), "cv", 300)
			require.ErrorContains(t, err, "500", "want sanitized HTTP status mention")
		},
	)

	t.Run(
		"not an image",
		func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						w.Write([]byte("<html>not an image</html>"))
					},
				),
			)
			defer srv.Close()
			c, _ := New(srv.URL, testUser, testPassword)
			_, err := c.CoverArt(context.Background(), "cv", 300)
			require.ErrorContains(t, err, "undecodable")
		},
	)

	t.Run(
		"oversized dimensions",
		func(t *testing.T) {
			body := pngBytes(t, maxCoverPixels+1, 1, color.NRGBA{A: 0xff})
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						w.Write(body)
					},
				),
			)
			defer srv.Close()
			c, _ := New(srv.URL, testUser, testPassword)
			_, err := c.CoverArt(context.Background(), "cv", 0)
			require.ErrorContains(t, err, "out of bounds", "want dimension-bounds failure")
		},
	)

	t.Run(
		"transport error hides the authenticated URL",
		func(t *testing.T) {
			var salt, token string
			body := pngBytes(t, 2, 2, color.NRGBA{A: 0xff})
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						q := r.URL.Query()
						salt, token = q.Get("s"), q.Get("t")
						w.Write(body)
					},
				),
			)
			c, _ := New(srv.URL, testUser, testPassword)
			_, err := c.CoverArt(context.Background(), "cv", 300)
			require.NoError(t, err, "initial CoverArt")
			require.NotEmpty(t, salt, "server never saw a request")
			srv.Close() // subsequent requests fail at the transport layer
			_, err = c.CoverArt(context.Background(), "cv", 300)
			require.Error(t, err)
			for _, secret := range []string{salt, token, testUser, testPassword, srv.URL} {
				assert.NotContains(t, err.Error(), secret, "transport error leaks a secret")
			}
		},
	)
}
