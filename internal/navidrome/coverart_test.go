package navidrome

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// pngBytes encodes a w×h solid image for serving from the fake server.
func pngBytes(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf strings.Builder
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return []byte(buf.String())
}

func TestCoverArtFetchAndDecode(t *testing.T) {
	var lastQuery = map[string][]string{}
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/rest/getCoverArt" {
					t.Errorf("path = %q, want /rest/getCoverArt", r.URL.Path)
				}
				requireAuth(t, r.URL.Query())
				lastQuery = r.URL.Query()
				w.Header().Set("Content-Type", "image/png")
				w.Write(pngBytes(t, 3, 2, color.NRGBA{R: 1, G: 2, B: 3, A: 0xff}))
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	img, err := c.CoverArt(context.Background(), "cv-1", 600)
	if err != nil {
		t.Fatalf("CoverArt: %v", err)
	}
	if got := img.Bounds().Size(); got != image.Pt(3, 2) {
		t.Errorf("decoded size = %v, want 3x2", got)
	}
	if got := lastQuery["id"]; len(got) != 1 || got[0] != "cv-1" {
		t.Errorf("id query = %v, want [cv-1]", got)
	}
	if got := lastQuery["size"]; len(got) != 1 || got[0] != "600" {
		t.Errorf("size query = %v, want [600]", got)
	}

	// size 0 omits the parameter entirely.
	if _, err := c.CoverArt(context.Background(), "cv-1", 0); err != nil {
		t.Fatalf("CoverArt with size 0: %v", err)
	}
	if _, ok := lastQuery["size"]; ok {
		t.Errorf("size query = %v, want it omitted", lastQuery["size"])
	}
}

func TestCoverArtRequiresID(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.CoverArt(context.Background(), "", 300); err == nil {
		t.Error("CoverArt with empty id: got nil error, want error")
	}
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
			if err == nil || !strings.Contains(err.Error(), "500") {
				t.Errorf("error = %v, want sanitized HTTP status mention", err)
			}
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
			if err == nil || !strings.Contains(err.Error(), "undecodable") {
				t.Errorf("error = %v, want undecodable-image failure", err)
			}
		},
	)

	t.Run(
		"oversized dimensions",
		func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						w.Write(pngBytes(t, maxCoverPixels+1, 1, color.NRGBA{A: 0xff}))
					},
				),
			)
			defer srv.Close()
			c, _ := New(srv.URL, testUser, testPassword)
			_, err := c.CoverArt(context.Background(), "cv", 0)
			if err == nil || !strings.Contains(err.Error(), "out of bounds") {
				t.Errorf("error = %v, want dimension-bounds failure", err)
			}
		},
	)

	t.Run(
		"transport error hides the authenticated URL",
		func(t *testing.T) {
			var salt, token string
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						q := r.URL.Query()
						salt, token = q.Get("s"), q.Get("t")
						w.Write(pngBytes(t, 2, 2, color.NRGBA{A: 0xff}))
					},
				),
			)
			c, _ := New(srv.URL, testUser, testPassword)
			if _, err := c.CoverArt(context.Background(), "cv", 300); err != nil {
				t.Fatalf("initial CoverArt: %v", err)
			}
			if salt == "" {
				t.Fatal("server never saw a request")
			}
			srv.Close() // subsequent requests fail at the transport layer
			_, err := c.CoverArt(context.Background(), "cv", 300)
			if err == nil {
				t.Fatal("CoverArt against closed server: got nil error, want error")
			}
			for _, secret := range []string{salt, token, testUser, testPassword, srv.URL} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("transport error %q leaks %q", err.Error(), secret)
				}
			}
		},
	)
}
