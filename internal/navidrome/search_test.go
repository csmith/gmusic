package navidrome

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSearchTracksRequestShape(t *testing.T) {
	var gotPath, gotMethod string
	var gotQuery url.Values
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				gotPath, gotMethod = r.URL.Path, r.Method
				gotQuery = r.URL.Query()
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.SearchTracks(context.Background(), "nightnoise", 5); err != nil {
		t.Fatalf("SearchTracks: %v", err)
	}
	if gotPath != "/rest/search3" {
		t.Errorf("path = %q, want /rest/search3", gotPath)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	requireAuth(t, gotQuery)
	if got, want := gotQuery.Get("query"), "nightnoise"; got != want {
		t.Errorf("query = %q, want %q", got, want)
	}
	if got, want := gotQuery.Get("songCount"), "5"; got != want {
		t.Errorf("songCount = %q, want %q", got, want)
	}
	if got := gotQuery.Get("artistCount"); got != "0" {
		t.Errorf("artistCount = %q, want 0 (songs only)", got)
	}
	if got := gotQuery.Get("albumCount"); got != "0" {
		t.Errorf("albumCount = %q, want 0 (songs only)", got)
	}
}

func TestSearchTracksParsesSongs(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				respond(
					t,
					w,
					map[string]any{
						"status":  "ok",
						"version": apiVersion,
						"searchResult3": map[string]any{
							"song": []map[string]any{
								{
									"id": "tr-1", "title": "Nightnoise", "artist": "Artist A",
									"album": "Album X", "duration": 201, "track": 3,
									"playCount": 7, "userRating": 4, "starred": "2024-01-02T03:04:05Z",
									"coverArt": "tr-1", "albumId": "al-1",
								},
								{
									"id": "tr-2", "title": "Unrated", "artist": "Artist B",
									"album": "Album Y", "duration": 100,
								},
							},
						},
					},
				)
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := c.SearchTracks(context.Background(), "night", 10)
	if err != nil {
		t.Fatalf("SearchTracks: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("SearchTracks = %+v, want 2 songs", got)
	}
	want := Track{
		ID: "tr-1", Title: "Nightnoise", Artist: "Artist A", Album: "Album X",
		Duration: 201, TrackNum: 3, PlayCount: 7, Rating: 4,
		Starred: "2024-01-02T03:04:05Z", CoverArt: "tr-1", AlbumID: "al-1",
	}
	if got[0] != want {
		t.Errorf("song[0] = %+v, want %+v", got[0], want)
	}
	if got[1].Rating != 0 || got[1].IsStarred() {
		t.Errorf("song[1] = %+v, want unrated and unstarred", got[1])
	}
}

func TestSearchTracksEmptyResults(t *testing.T) {
	for name, payload := range map[string]map[string]any{
		"missing key":   okPayload(),
		"empty songs":   {"status": "ok", "version": apiVersion, "searchResult3": map[string]any{}},
		"null songs":    {"status": "ok", "version": apiVersion, "searchResult3": map[string]any{"song": nil}},
		"empty results": {"status": "ok", "version": apiVersion, "searchResult3": map[string]any{"song": []map[string]any{}}},
	} {
		t.Run(
			name,
			func(t *testing.T) {
				srv := httptest.NewServer(
					http.HandlerFunc(
						func(w http.ResponseWriter, r *http.Request) {
							respond(t, w, payload)
						},
					),
				)
				defer srv.Close()

				c, err := New(srv.URL, testUser, testPassword)
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				got, err := c.SearchTracks(context.Background(), "nothing matches this", 10)
				if err != nil {
					t.Fatalf("SearchTracks: %v", err)
				}
				if len(got) != 0 {
					t.Errorf("SearchTracks = %+v, want empty slice", got)
				}
			},
		)
	}
}

func TestSearchTracksRequiresQuery(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				t.Error("server must not be contacted for an empty query")
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, query := range []string{"", "   ", "\t\n"} {
		if _, err := c.SearchTracks(context.Background(), query, 10); err == nil {
			t.Errorf("SearchTracks(%q): got nil error, want error", query)
		}
	}
}

func TestSearchTracksCountIsBounded(t *testing.T) {
	var gotCounts []string
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				gotCounts = append(gotCounts, r.URL.Query().Get("songCount"))
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, count := range []int{0, -3, 1, 50, maxSearchCount, maxSearchCount + 1000} {
		if _, err := c.SearchTracks(context.Background(), "q", count); err != nil {
			t.Fatalf("SearchTracks(count=%d): %v", count, err)
		}
	}
	want := []string{"20", "20", "1", "50", "200", "200"}
	if strings.Join(gotCounts, ",") != strings.Join(want, ",") {
		t.Errorf("songCounts = %v, want %v", gotCounts, want)
	}
}

func TestSearchTracksServerFailures(t *testing.T) {
	t.Run(
		"subsonic API error",
		func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						respond(
							t,
							w,
							map[string]any{
								"status": "failed",
								"error":  map[string]any{"code": 70, "message": testPassword + " not found"},
							},
						)
					},
				),
			)
			defer srv.Close()

			c, err := New(srv.URL, testUser, testPassword)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			_, err = c.SearchTracks(context.Background(), "q", 10)
			if err == nil {
				t.Fatal("SearchTracks against API error: got nil error, want error")
			}
			msg := err.Error()
			if !strings.Contains(msg, "70") || !strings.Contains(msg, "requested data not found") {
				t.Errorf("error %q does not carry the safe code description", msg)
			}
			if strings.Contains(msg, testPassword) || strings.Contains(msg, "not found\n") {
				t.Errorf("error %q reflects server-supplied message", msg)
			}
		},
	)

	t.Run(
		"HTTP 500",
		func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						http.Error(w, "boom", http.StatusInternalServerError)
					},
				),
			)
			defer srv.Close()

			c, err := New(srv.URL, testUser, testPassword)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			_, err = c.SearchTracks(context.Background(), "q", 10)
			if err == nil || !strings.Contains(err.Error(), "500") {
				t.Fatalf("SearchTracks against HTTP 500 = %v, want status error", err)
			}
		},
	)

	t.Run(
		"malformed JSON",
		func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						_, _ = w.Write([]byte("<html>not json</html>"))
					},
				),
			)
			defer srv.Close()

			c, err := New(srv.URL, testUser, testPassword)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if _, err := c.SearchTracks(context.Background(), "q", 10); err == nil {
				t.Fatal("SearchTracks against malformed JSON: got nil error, want error")
			}
		},
	)
}

func TestSearchTracksTransportErrorHidesURLSecrets(t *testing.T) {
	// search3 is a GET, so the request URL carries the token.
	var salt, tok string
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				salt, tok = q.Get("s"), q.Get("t")
				respond(t, w, okPayload())
			},
		),
	)

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.SearchTracks(context.Background(), "warmup", 1); err != nil {
		t.Fatalf("warmup search: %v", err)
	}
	if salt == "" || tok == "" {
		t.Fatal("server never captured salt and token")
	}
	srv.Close() // subsequent requests fail at the transport layer

	_, err = c.SearchTracks(context.Background(), "q", 10)
	if err == nil {
		t.Fatal("SearchTracks against closed server: got nil error, want error")
	}
	msg := err.Error()
	for _, secret := range []string{salt, tok, testUser, testPassword, srv.URL} {
		if strings.Contains(msg, secret) {
			t.Errorf("transport error %q leaks %q", msg, secret)
		}
	}
}

func TestSearchTracksContextCancellation(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done() // hang until the client gives up
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, err = c.SearchTracks(ctx, "q", 10)
	if err == nil {
		t.Fatal("SearchTracks with cancelled context: got nil error, want error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v does not wrap context.Canceled", err)
	}
	if strings.Contains(err.Error(), srv.URL) {
		t.Errorf("cancellation error %q leaks the authenticated request URL", err.Error())
	}
}

func TestSearchTracksResponseSizeLimitShared(t *testing.T) {
	// Sanity: the search response flows through the same size-limited
	// decoder as every other endpoint; an oversized body fails instead of
	// exhausting memory.
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","searchResult3":{"song":[`))
				_, _ = w.Write([]byte(`{"id":"` + strings.Repeat("x", maxResponseBytes) + `"}]}}`))
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.SearchTracks(context.Background(), "q", 10); err == nil {
		t.Fatal("SearchTracks with oversized body: got nil error, want error")
	}
}

func TestSearchTracksDecodesFromRealEnvelope(t *testing.T) {
	body := `{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"tr-9","title":"T"}]}}}`
	var envelope struct {
		Response subsonicResponse `json:"subsonic-response"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if envelope.Response.SearchResult3 == nil || len(envelope.Response.SearchResult3.Songs) != 1 ||
		envelope.Response.SearchResult3.Songs[0].ID != "tr-9" {
		t.Errorf("envelope decode = %+v", envelope.Response.SearchResult3)
	}
}
