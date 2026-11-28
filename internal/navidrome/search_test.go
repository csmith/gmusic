package navidrome

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	require.NoError(t, err, "New")
	_, err = c.SearchTracks(context.Background(), "nightnoise", 5)
	require.NoError(t, err, "SearchTracks")
	assert.Equal(t, "/rest/search3", gotPath)
	assert.Equal(t, http.MethodGet, gotMethod)
	assertAuth(t, gotQuery)
	assert.Equal(t, "nightnoise", gotQuery.Get("query"))
	assert.Equal(t, "5", gotQuery.Get("songCount"))
	assert.Equal(t, "0", gotQuery.Get("artistCount"), "songs only")
	assert.Equal(t, "0", gotQuery.Get("albumCount"), "songs only")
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
	require.NoError(t, err, "New")
	got, err := c.SearchTracks(context.Background(), "night", 10)
	require.NoError(t, err, "SearchTracks")
	require.Len(t, got, 2)
	want := Track{
		ID: "tr-1", Title: "Nightnoise", Artist: "Artist A", Album: "Album X",
		Duration: 201, TrackNum: 3, PlayCount: 7, Rating: 4,
		Starred: "2024-01-02T03:04:05Z", CoverArt: "tr-1", AlbumID: "al-1",
	}
	assert.Equal(t, want, got[0])
	assert.Equal(t, 0, got[1].Rating, "song[1] should be unrated")
	assert.False(t, got[1].IsStarred(), "song[1] should be unstarred")
}

func TestSearchTracksEmptyResults(t *testing.T) {
	for name, payload := range map[string]map[string]any{
		"missing key": okPayload(),
		"empty songs": {
			"status":        "ok",
			"version":       apiVersion,
			"searchResult3": map[string]any{},
		},
		"null songs": {
			"status":        "ok",
			"version":       apiVersion,
			"searchResult3": map[string]any{"song": nil},
		},
		"empty results": {
			"status":  "ok",
			"version": apiVersion,
			"searchResult3": map[string]any{
				"song": []map[string]any{},
			},
		},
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
				require.NoError(t, err, "New")
				got, err := c.SearchTracks(context.Background(), "nothing matches this", 10)
				require.NoError(t, err, "SearchTracks")
				assert.Empty(t, got)
			},
		)
	}
}

func TestSearchTracksRequiresQuery(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				assert.Fail(t, "server must not be contacted for an empty query")
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err, "New")
	for _, query := range []string{"", "   ", "\t\n"} {
		_, err := c.SearchTracks(context.Background(), query, 10)
		require.Error(t, err, "SearchTracks(%q)", query)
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
	require.NoError(t, err, "New")
	for _, count := range []int{0, -3, 1, 50, maxSearchCount, maxSearchCount + 1000} {
		_, err := c.SearchTracks(context.Background(), "q", count)
		require.NoError(t, err, "SearchTracks(count=%d)", count)
	}
	assert.Equal(t, []string{"20", "20", "1", "50", "200", "200"}, gotCounts)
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
			require.NoError(t, err, "New")
			_, err = c.SearchTracks(context.Background(), "q", 10)
			require.Error(t, err)
			msg := err.Error()
			assert.Contains(t, msg, "70", "error does not carry the safe code description")
			assert.Contains(t, msg, "requested data not found", "error does not carry the safe code description")
			assert.NotContains(t, msg, testPassword, "error reflects server-supplied message")
			assert.NotContains(t, msg, "not found\n", "error reflects server-supplied message")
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
			require.NoError(t, err, "New")
			_, err = c.SearchTracks(context.Background(), "q", 10)
			require.ErrorContains(t, err, "500")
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
			require.NoError(t, err, "New")
			_, err = c.SearchTracks(context.Background(), "q", 10)
			require.Error(t, err)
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
	require.NoError(t, err, "New")
	_, err = c.SearchTracks(context.Background(), "warmup", 1)
	require.NoError(t, err, "warmup search")
	require.NotEmpty(t, salt, "server never captured salt")
	require.NotEmpty(t, tok, "server never captured token")
	srv.Close() // subsequent requests fail at the transport layer

	_, err = c.SearchTracks(context.Background(), "q", 10)
	require.Error(t, err)
	msg := err.Error()
	for _, secret := range []string{salt, tok, testUser, testPassword, srv.URL} {
		assert.NotContains(t, msg, secret, "transport error leaks a secret")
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
	require.NoError(t, err, "New")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, err = c.SearchTracks(ctx, "q", 10)
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), srv.URL, "cancellation error leaks the authenticated request URL")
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
	require.NoError(t, err, "New")
	_, err = c.SearchTracks(context.Background(), "q", 10)
	require.Error(t, err)
}

func TestSearchTracksDecodesFromRealEnvelope(t *testing.T) {
	body := `{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"tr-9","title":"T"}]}}}`
	var envelope struct {
		Response subsonicResponse `json:"subsonic-response"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &envelope), "unmarshal")
	if assert.NotNil(t, envelope.Response.SearchResult3) && assert.Len(t, envelope.Response.SearchResult3.Songs, 1) {
		assert.Equal(t, "tr-9", envelope.Response.SearchResult3.Songs[0].ID)
	}
}

func TestLibrarySongsPagesUntilShortPage(t *testing.T) {
	var offsets []string
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				assert.Equal(t, "/rest/search3", r.URL.Path)
				assert.True(t, q.Has("query"), "query parameter present")
				assert.Empty(t, q.Get("query"))
				assert.Equal(t, "1000", q.Get("songCount"))
				offsets = append(offsets, q.Get("songOffset"))

				size := libraryPageSize
				base := 0
				if q.Get("songOffset") != "0" {
					size, base = 2, libraryPageSize-1 // overlaps the first page by one
				}
				songs := make([]map[string]any, size)
				for i := range songs {
					songs[i] = map[string]any{"id": "tr-" + strconv.Itoa(base+i), "artistId": "ar", "genre": "Jazz"}
				}
				respond(
					t,
					w,
					map[string]any{
						"status":        "ok",
						"version":       apiVersion,
						"searchResult3": map[string]any{"song": songs},
					},
				)
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err)
	songs, err := c.LibrarySongs(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"0", "1000"}, offsets)
	assert.Len(t, songs, libraryPageSize+1, "the overlapping song appears once")
	assert.Equal(t, "ar", songs[0].ArtistID)
	assert.Equal(t, "Jazz", songs[0].Genre)
}

func TestLibrarySongsDecodesPlayed(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				respond(
					t,
					w,
					map[string]any{
						"status": "ok",
						"searchResult3": map[string]any{
							"song": []map[string]any{
								{"id": "nanos", "played": "2026-03-26T22:27:46.123456789Z"},
								{"id": "offset", "played": "2026-03-26T23:27:46+01:00"},
								{"id": "missing"},
								{"id": "null", "played": nil},
								{"id": "garbage", "played": "last tuesday"},
								{"id": "number", "played": 1774564066},
							},
						},
					},
				)
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err)
	songs, err := c.LibrarySongs(context.Background())
	require.NoError(t, err)
	require.Len(t, songs, 6)

	assert.True(t, time.Date(2026, 3, 26, 22, 27, 46, 123456789, time.UTC).Equal(songs[0].Played.Time))
	assert.True(t, time.Date(2026, 3, 26, 22, 27, 46, 0, time.UTC).Equal(songs[1].Played.Time))
	for _, s := range songs[2:] {
		assert.True(t, s.Played.IsZero(), s.ID)
	}
}

func TestLibrarySongsEmptyAndFailure(t *testing.T) {
	fail := false
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				if fail {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err)
	songs, err := c.LibrarySongs(context.Background())
	require.NoError(t, err)
	assert.Empty(t, songs)

	fail = true
	_, err = c.LibrarySongs(context.Background())
	assert.Error(t, err)
}
