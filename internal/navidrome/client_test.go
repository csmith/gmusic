package navidrome

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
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

const (
	testUser     = "alice"
	testPassword = "correct horse battery staple"
)

func md5hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// respond writes a Subsonic JSON envelope with the given inner payload.
func respond(t *testing.T, w http.ResponseWriter, inner map[string]any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"subsonic-response": inner}), "encode response")
}

// okPayload is a minimal successful envelope.
func okPayload() map[string]any {
	return map[string]any{"status": "ok", "version": apiVersion}
}

// assertAuth asserts the mandatory Subsonic auth parameters. It never stops
// the test, so it is safe to call from fake-server handlers.
func assertAuth(t *testing.T, q url.Values) {
	t.Helper()
	salt := q.Get("s")
	if !assert.NotEmpty(t, salt, "missing salt parameter s") {
		return
	}
	assert.Equal(t, testUser, q.Get("u"), "u")
	assert.Equal(t, md5hex(testPassword+salt), q.Get("t"), "t = md5(password+salt)")
	assert.Equal(t, apiVersion, q.Get("v"), "v")
	assert.Equal(t, clientName, q.Get("c"), "c")
	assert.Equal(t, "json", q.Get("f"), "f")
}

func TestPingOK(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/rest/ping", r.URL.Path)
				assert.Equal(t, http.MethodGet, r.Method)
				assertAuth(t, r.URL.Query())
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err, "New")
	require.NoError(t, c.Ping(context.Background()), "Ping")
}

func TestFreshSaltPerRequest(t *testing.T) {
	var salts []string
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				salts = append(salts, r.URL.Query().Get("s"))
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err, "New")
	ctx := context.Background()
	require.NoError(t, c.Ping(ctx), "first Ping")
	require.NoError(t, c.Ping(ctx), "second Ping")
	require.Len(t, salts, 2)
	assert.NotEqual(t, salts[0], salts[1], "salt reused across requests")
}

func TestBasePathSupported(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/navidrome/rest/ping", r.URL.Path)
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL+"/navidrome", testUser, testPassword)
	require.NoError(t, err, "New")
	require.NoError(t, c.Ping(context.Background()), "Ping with base path")
}

func TestPlaylistsSingleton(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/rest/getPlaylists", r.URL.Path)
				assertAuth(t, r.URL.Query())
				respond(
					t,
					w,
					map[string]any{
						"status":  "ok",
						"version": apiVersion,
						"playlists": map[string]any{
							"playlist": []map[string]any{
								{"id": "pl-1", "name": "Favourites", "songCount": 12, "duration": 3600},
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
	got, err := c.Playlists(context.Background())
	require.NoError(t, err, "Playlists")
	want := []Playlist{
		{ID: "pl-1", Name: "Favourites", SongCount: 12, Duration: 3600},
	}
	assert.Equal(t, want, got)
}

func TestPlaylistsEmpty(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				// Server omits the playlists key entirely when there are none.
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err, "New")
	got, err := c.Playlists(context.Background())
	require.NoError(t, err, "Playlists")
	assert.Empty(t, got)
}

func TestPlaylistTracksSingletonAndEmpty(t *testing.T) {
	track := map[string]any{
		"id": "tr-1", "title": "Song B", "artist": "Artist A", "album": "Album X", "duration": 201,
	}
	for name, payload := range map[string]map[string]any{
		"singleton": {
			"status": "ok",
			"playlist": map[string]any{
				"id":    "pl-1",
				"name":  "Favourites",
				"entry": []map[string]any{track},
			},
		},
		"empty": {
			"status":   "ok",
			"playlist": map[string]any{"id": "pl-1", "name": "Empty"},
		},
	} {
		t.Run(
			name,
			func(t *testing.T) {
				srv := httptest.NewServer(
					http.HandlerFunc(
						func(w http.ResponseWriter, r *http.Request) {
							assert.Equal(t, "/rest/getPlaylist", r.URL.Path)
							q := r.URL.Query()
							assertAuth(t, q)
							assert.Equal(t, "pl-1", q.Get("id"))
							respond(t, w, payload)
						},
					),
				)
				defer srv.Close()

				c, err := New(srv.URL, testUser, testPassword)
				require.NoError(t, err, "New")
				got, err := c.Playlist(context.Background(), "pl-1")
				require.NoError(t, err, "Playlist")
				if name == "singleton" {
					want := Track{ID: "tr-1", Title: "Song B", Artist: "Artist A", Album: "Album X", Duration: 201}
					assert.Equal(t, []Track{want}, got)
				} else {
					assert.Empty(t, got)
				}
			},
		)
	}
}

func TestPlaylistRequiresID(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	require.NoError(t, err, "New")
	_, err = c.Playlist(context.Background(), "")
	require.Error(t, err)
}

func TestStreamURL(t *testing.T) {
	c, err := New("https://music.example.com/nav", testUser, testPassword)
	require.NoError(t, err, "New")
	raw, err := c.StreamURL("tr-42")
	require.NoError(t, err, "StreamURL")
	u, err := url.Parse(raw)
	require.NoError(t, err, "StreamURL result is not a URL")
	assert.Equal(t, "/nav/rest/stream", u.Path)
	assert.Equal(t, "https://music.example.com", u.Scheme+"://"+u.Host, "base")
	assertAuth(t, u.Query())
	assert.Equal(t, "tr-42", u.Query().Get("id"))
	assert.NotContains(t, raw, testPassword, "token auth expected")

	// A second call must produce a different salt.
	raw2, err := c.StreamURL("tr-42")
	require.NoError(t, err, "second StreamURL")
	u2, _ := url.Parse(raw2)
	assert.NotEqual(t, u.Query().Get("s"), u2.Query().Get("s"), "salt reused across StreamURL calls")
}

func TestStreamURLRequiresID(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	require.NoError(t, err, "New")
	_, err = c.StreamURL("")
	require.Error(t, err)
}

func TestNewRejectsBadURLs(t *testing.T) {
	cases := []struct {
		name      string
		serverURL string
		wantErr   string
	}{
		{"empty", "", "empty"},
		{"unparseable", "http://[::1", "invalid"},
		{"unsupported scheme", "ftp://music.example.com", "scheme"},
		{"missing host", "http://", "host"},
		{"bare host", "music.example.com", "scheme"},
	}
	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				c, err := New(tc.serverURL, testUser, testPassword)
				require.Error(t, err)
				assert.Nil(t, c, "New returned non-nil client alongside error")
				require.ErrorContains(t, err, tc.wantErr)
				// Secrets must never leak through construction errors.
				assert.NotContains(t, err.Error(), testPassword)
			},
		)
	}
}

func TestNewStripsEmbeddedCredentials(t *testing.T) {
	c, err := New("https://bob:secret@music.example.com", testUser, testPassword)
	require.NoError(t, err, "New")
	raw, err := c.StreamURL("tr-1")
	require.NoError(t, err, "StreamURL")
	assert.NotContains(t, raw, "bob:", "StreamURL retains URL userinfo")
	assert.NotContains(t, raw, "secret@", "StreamURL retains URL userinfo")
}

func TestServerFailures(t *testing.T) {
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
			err = c.Ping(context.Background())
			require.Error(t, err)
			require.ErrorContains(t, err, "500")
		},
	)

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
								"error":  map[string]any{"code": 40, "message": "Wrong credentials"},
							},
						)
					},
				),
			)
			defer srv.Close()

			c, err := New(srv.URL, testUser, testPassword)
			require.NoError(t, err, "New")
			_, err = c.Playlists(context.Background())
			require.Error(t, err)
			require.ErrorContains(t, err, "40")
			require.ErrorContains(t, err, "wrong username or password")
			assert.NotContains(t, err.Error(), "Wrong credentials", "error reflects server-supplied message")
			assert.NotContains(t, err.Error(), testPassword)
		},
	)

	t.Run(
		"malformed JSON",
		func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						w.Write([]byte("<html>not json</html>"))
					},
				),
			)
			defer srv.Close()

			c, err := New(srv.URL, testUser, testPassword)
			require.NoError(t, err, "New")
			_, err = c.Playlist(context.Background(), "pl-1")
			require.Error(t, err)
		},
	)

	t.Run(
		"ok status without payload",
		func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						w.Write([]byte(`{"subsonic-response":{"status":"od"}}`))
					},
				),
			)
			defer srv.Close()

			c, err := New(srv.URL, testUser, testPassword)
			require.NoError(t, err, "New")
			_, err = c.Playlists(context.Background())
			require.Error(t, err)
		},
	)
}

func TestContextCancellation(t *testing.T) {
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
	err = c.Ping(ctx)
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), srv.URL, "cancellation error leaks the authenticated request URL")
}

func TestNetworkErrorHidesURLSecrets(t *testing.T) {
	// http.Client.Do errors embed the full request URL, auth parameters included.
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
	require.NoError(t, c.Ping(context.Background()), "initial Ping")
	require.NotEmpty(t, salt, "server never captured salt")
	require.NotEmpty(t, tok, "server never captured token")
	srv.Close() // subsequent requests fail at the transport layer

	err = c.Ping(context.Background())
	require.Error(t, err)
	msg := err.Error()
	for _, secret := range []string{salt, tok, testUser, testPassword, srv.URL} {
		assert.NotContains(t, msg, secret, "transport error leaks a secret")
	}
}

func TestContextTimeoutPreservesDeadlineExceeded(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err = c.Ping(ctx)
	require.Error(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), srv.URL, "timeout error leaks the authenticated request URL")
}

func TestClientTimeoutPreservesDeadlineExceeded(t *testing.T) {
	// A client timeout is a net.Error, not an expired context.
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
	c.http = &http.Client{Timeout: 50 * time.Millisecond}
	err = c.Ping(context.Background())
	require.Error(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), srv.URL, "timeout error leaks the authenticated request URL")
}

func TestHTTPStatusReasonPhraseDropped(t *testing.T) {
	// A hostile server could reflect credentials back through the reason phrase.
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				hj, ok := w.(http.Hijacker)
				if !assert.True(t, ok, "response does not support hijacking") {
					return
				}
				conn, _, err := hj.Hijack()
				if !assert.NoError(t, err, "hijack") {
					return
				}
				defer conn.Close()
				// Raw status line with a hostile reason phrase.
				fmt.Fprintf(conn, "HTTP/1.1 500 %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", testPassword)
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err, "New")
	err = c.Ping(context.Background())
	require.Error(t, err)
	require.ErrorContains(t, err, "500")
	assert.NotContains(t, err.Error(), testPassword, "error reflects the server reason phrase")
}

func TestServerErrorDoesNotReflectServerText(t *testing.T) {
	malicious := testPassword + ` <script>alert(1)</script>`
	for name, code := range map[string]int{"mapped": 40, "unmapped": 12345} {
		t.Run(
			name,
			func(t *testing.T) {
				srv := httptest.NewServer(
					http.HandlerFunc(
						func(w http.ResponseWriter, r *http.Request) {
							respond(
								t,
								w,
								map[string]any{
									"status": "failed",
									"error":  map[string]any{"code": code, "message": malicious},
								},
							)
						},
					),
				)
				defer srv.Close()

				c, err := New(srv.URL, testUser, testPassword)
				require.NoError(t, err, "New")
				_, err = c.Playlists(context.Background())
				require.Error(t, err)
				msg := err.Error()
				assert.NotContains(t, msg, testPassword, "error reflects server-supplied message")
				assert.NotContains(t, msg, "script", "error reflects server-supplied message")
				assert.Contains(t, msg, strconv.Itoa(code), "error does not mention the numeric code")
				switch name {
				case "mapped":
					assert.Contains(t, msg, "wrong username or password", "missing safe mapping for code 40")
				case "unmapped":
					assert.Contains(t, msg, "unknown error", "missing generic description for unmapped code")
				}
			},
		)
	}
}

func TestSubsonicErrorNameMapping(t *testing.T) {
	cases := map[int]string{
		0:  "generic error",
		10: "missing parameter",
		20: "client must upgrade",
		30: "server must upgrade",
		40: "wrong username or password",
		41: "token authentication not supported for LDAP users",
		50: "user not authorized",
		60: "trial period expired",
		70: "requested data not found",
		71: "unknown error", // unmapped code
	}
	for code, want := range cases {
		assert.Equal(t, want, subsonicErrorName(code), "subsonicErrorName(%d)", code)
	}
}

func TestFailureStatusNotEchoed(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				respond(t, w, map[string]any{"status": "bogus " + testPassword})
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err, "New")
	_, err = c.Playlists(context.Background())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testPassword, "error reflects the server status string")
}

func TestNewUnsupportedSchemeNotEchoed(t *testing.T) {
	for _, in := range []string{"ftp://music.example.com", "gopher://h", "x-custom://h"} {
		_, err := New(in, testUser, testPassword)
		require.Error(t, err, "New(%q)", in)
		scheme := in[:strings.IndexByte(in, ':')]
		assert.NotContains(t, err.Error(), scheme, "New(%q) error echoes the untrusted scheme", in)
	}
}
