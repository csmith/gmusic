package navidrome

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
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
	if err := json.NewEncoder(w).Encode(map[string]any{"subsonic-response": inner}); err != nil {
		t.Errorf("encode response: %v", err)
	}
}

// okPayload is a minimal successful envelope.
func okPayload() map[string]any {
	return map[string]any{"status": "ok", "version": apiVersion}
}

// requireAuth asserts the mandatory Subsonic auth parameters.
func requireAuth(t *testing.T, q url.Values) {
	t.Helper()
	salt := q.Get("s")
	if salt == "" {
		t.Fatal("missing salt parameter s")
	}
	if got, want := q.Get("u"), testUser; got != want {
		t.Errorf("u = %q, want %q", got, want)
	}
	if got, want := q.Get("t"), md5hex(testPassword+salt); got != want {
		t.Errorf("t = %q, want md5(password+salt) = %q", got, want)
	}
	if got, want := q.Get("v"), apiVersion; got != want {
		t.Errorf("v = %q, want %q", got, want)
	}
	if got, want := q.Get("c"), clientName; got != want {
		t.Errorf("c = %q, want %q", got, want)
	}
	if got, want := q.Get("f"), "json"; got != want {
		t.Errorf("f = %q, want %q", got, want)
	}
}

func TestPingOK(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/rest/ping" {
					t.Errorf("path = %q, want /rest/ping", r.URL.Path)
				}
				if r.Method != http.MethodGet {
					t.Errorf("method = %q, want GET", r.Method)
				}
				requireAuth(t, r.URL.Query())
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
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
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatalf("first Ping: %v", err)
	}
	if err := c.Ping(ctx); err != nil {
		t.Fatalf("second Ping: %v", err)
	}
	if len(salts) != 2 {
		t.Fatalf("got %d requests, want 2", len(salts))
	}
	if salts[0] == salts[1] {
		t.Errorf("salt reused across requests: %q", salts[0])
	}
}

func TestBasePathSupported(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/navidrome/rest/ping" {
					t.Errorf("path = %q, want /navidrome/rest/ping", r.URL.Path)
				}
				respond(t, w, okPayload())
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL+"/navidrome", testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("Ping with base path: %v", err)
	}
}

func TestPlaylistsSingleton(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/rest/getPlaylists" {
					t.Errorf("path = %q, want /rest/getPlaylists", r.URL.Path)
				}
				requireAuth(t, r.URL.Query())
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
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := c.Playlists(context.Background())
	if err != nil {
		t.Fatalf("Playlists: %v", err)
	}
	want := []Playlist{{ID: "pl-1", Name: "Favourites", SongCount: 12, Duration: 3600}}
	if len(got) != 1 || got[0] != want[0] {
		t.Errorf("Playlists = %+v, want %+v", got, want)
	}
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
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := c.Playlists(context.Background())
	if err != nil {
		t.Fatalf("Playlists: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("Playlists = %+v, want empty slice", got)
	}
}

func TestPlaylistTracksSingletonAndEmpty(t *testing.T) {
	track := map[string]any{
		"id": "tr-1", "title": "Song B", "artist": "Artist A", "album": "Album X", "duration": 201,
	}
	for name, payload := range map[string]map[string]any{
		"singleton": {
			"status":   "ok",
			"playlist": map[string]any{"id": "pl-1", "name": "Favourites", "entry": []map[string]any{track}},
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
							if r.URL.Path != "/rest/getPlaylist" {
								t.Errorf("path = %q, want /rest/getPlaylist", r.URL.Path)
							}
							q := r.URL.Query()
							requireAuth(t, q)
							if got, want := q.Get("id"), "pl-1"; got != want {
								t.Errorf("id = %q, want %q", got, want)
							}
							respond(t, w, payload)
						},
					),
				)
				defer srv.Close()

				c, err := New(srv.URL, testUser, testPassword)
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				got, err := c.Playlist(context.Background(), "pl-1")
				if err != nil {
					t.Fatalf("Playlist: %v", err)
				}
				if name == "singleton" {
					want := Track{ID: "tr-1", Title: "Song B", Artist: "Artist A", Album: "Album X", Duration: 201}
					if len(got) != 1 || got[0] != want {
						t.Errorf("Playlist = %+v, want [%+v]", got, want)
					}
				} else if len(got) != 0 {
					t.Errorf("Playlist = %+v, want empty slice", got)
				}
			},
		)
	}
}

func TestPlaylistRequiresID(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.Playlist(context.Background(), ""); err == nil {
		t.Error("Playlist with empty id: got nil error, want error")
	}
}

func TestStreamURL(t *testing.T) {
	c, err := New("https://music.example.com/nav", testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	raw, err := c.StreamURL("tr-42")
	if err != nil {
		t.Fatalf("StreamURL: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("StreamURL result is not a URL: %v", err)
	}
	if u.Path != "/nav/rest/stream" {
		t.Errorf("path = %q, want /nav/rest/stream", u.Path)
	}
	if got, want := u.Scheme+"://"+u.Host, "https://music.example.com"; got != want {
		t.Errorf("base = %q, want %q", got, want)
	}
	requireAuth(t, u.Query())
	if got, want := u.Query().Get("id"), "tr-42"; got != want {
		t.Errorf("id = %q, want %q", got, want)
	}
	if strings.Contains(raw, testPassword) {
		t.Error("StreamURL contains raw password; token auth expected")
	}

	// A second call must produce a different salt.
	raw2, err := c.StreamURL("tr-42")
	if err != nil {
		t.Fatalf("second StreamURL: %v", err)
	}
	u2, _ := url.Parse(raw2)
	if u.Query().Get("s") == u2.Query().Get("s") {
		t.Errorf("salt reused across StreamURL calls: %q", u.Query().Get("s"))
	}
}

func TestStreamURLRequiresID(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.StreamURL(""); err == nil {
		t.Error("StreamURL with empty id: got nil error, want error")
	}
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
				if err == nil {
					t.Fatalf("New(%q): got nil error, want error", tc.serverURL)
				}
				if c != nil {
					t.Error("New returned non-nil client alongside error")
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error %q does not mention %q", err.Error(), tc.wantErr)
				}
				// Secrets must never leak through construction errors.
				if strings.Contains(err.Error(), testPassword) {
					t.Errorf("error %q contains password", err.Error())
				}
			},
		)
	}
}

func TestNewStripsEmbeddedCredentials(t *testing.T) {
	c, err := New("https://bob:secret@music.example.com", testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	raw, err := c.StreamURL("tr-1")
	if err != nil {
		t.Fatalf("StreamURL: %v", err)
	}
	if strings.Contains(raw, "bob:") || strings.Contains(raw, "secret@") {
		t.Errorf("StreamURL %q retains URL userinfo", raw)
	}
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
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			err = c.Ping(context.Background())
			if err == nil {
				t.Fatal("Ping against HTTP 500: got nil error, want error")
			}
			if !strings.Contains(err.Error(), "500") {
				t.Errorf("error %q does not mention status 500", err.Error())
			}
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
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			_, err = c.Playlists(context.Background())
			if err == nil {
				t.Fatal("Playlists against API error: got nil error, want error")
			}
			if !strings.Contains(err.Error(), "40") || !strings.Contains(err.Error(), "wrong username or password") {
				t.Errorf("error %q does not mention code 40 with its safe description", err.Error())
			}
			if strings.Contains(err.Error(), "Wrong credentials") {
				t.Errorf("error %q reflects server-supplied message", err.Error())
			}
			if strings.Contains(err.Error(), testPassword) {
				t.Errorf("error %q contains password", err.Error())
			}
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
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if _, err := c.Playlist(context.Background(), "pl-1"); err == nil {
				t.Fatal("Playlist against malformed JSON: got nil error, want error")
			}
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
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if _, err := c.Playlists(context.Background()); err == nil {
				t.Fatal("Playlists with unexpected status: got nil error, want error")
			}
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
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	err = c.Ping(ctx)
	if err == nil {
		t.Fatal("Ping with cancelled context: got nil error, want error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v does not wrap context.Canceled", err)
	}
	if strings.Contains(err.Error(), srv.URL) {
		t.Errorf("cancellation error %q leaks the authenticated request URL", err.Error())
	}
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
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("initial Ping: %v", err)
	}
	if salt == "" || tok == "" {
		t.Fatal("server never captured salt and token")
	}
	srv.Close() // subsequent requests fail at the transport layer

	err = c.Ping(context.Background())
	if err == nil {
		t.Fatal("Ping against closed server: got nil error, want error")
	}
	msg := err.Error()
	for _, secret := range []string{salt, tok, testUser, testPassword, srv.URL} {
		if strings.Contains(msg, secret) {
			t.Errorf("transport error %q leaks %q", msg, secret)
		}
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
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err = c.Ping(ctx)
	if err == nil {
		t.Fatal("Ping with expired deadline: got nil error, want error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v does not wrap context.DeadlineExceeded", err)
	}
	if strings.Contains(err.Error(), srv.URL) {
		t.Errorf("timeout error %q leaks the authenticated request URL", err.Error())
	}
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
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.http = &http.Client{Timeout: 50 * time.Millisecond}
	err = c.Ping(context.Background())
	if err == nil {
		t.Fatal("Ping against timing-out client: got nil error, want error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v does not wrap context.DeadlineExceeded", err)
	}
	if strings.Contains(err.Error(), srv.URL) {
		t.Errorf("timeout error %q leaks the authenticated request URL", err.Error())
	}
}

func TestHTTPStatusReasonPhraseDropped(t *testing.T) {
	// A hostile server could reflect credentials back through the reason phrase.
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				hj, ok := w.(http.Hijacker)
				if !ok {
					t.Fatal("response does not support hijacking")
				}
				conn, _, err := hj.Hijack()
				if err != nil {
					t.Fatalf("hijack: %v", err)
				}
				defer conn.Close()
				// Raw status line with a hostile reason phrase.
				fmt.Fprintf(conn, "HTTP/1.1 500 %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", testPassword)
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = c.Ping(context.Background())
	if err == nil {
		t.Fatal("Ping against hostile HTTP 500: got nil error, want error")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error %q does not mention status 500", err.Error())
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Errorf("error %q reflects the server reason phrase", err.Error())
	}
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
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				_, err = c.Playlists(context.Background())
				if err == nil {
					t.Fatal("Playlists against hostile API error: got nil error, want error")
				}
				msg := err.Error()
				if strings.Contains(msg, testPassword) || strings.Contains(msg, "script") {
					t.Errorf("error %q reflects server-supplied message", msg)
				}
				if !strings.Contains(msg, strconv.Itoa(code)) {
					t.Errorf("error %q does not mention numeric code %d", msg, code)
				}
				switch name {
				case "mapped":
					if !strings.Contains(msg, "wrong username or password") {
						t.Errorf("error %q missing safe mapping for code 40", msg)
					}
				case "unmapped":
					if !strings.Contains(msg, "unknown error") {
						t.Errorf("error %q missing generic description for unmapped code", msg)
					}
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
		if got := subsonicErrorName(code); got != want {
			t.Errorf("subsonicErrorName(%d) = %q, want %q", code, got, want)
		}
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
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.Playlists(context.Background())
	if err == nil {
		t.Fatal("Playlists with hostile failure status: got nil error, want error")
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Errorf("error %q reflects the server status string", err.Error())
	}
}

func TestNewUnsupportedSchemeNotEchoed(t *testing.T) {
	for _, in := range []string{"ftp://music.example.com", "gopher://h", "x-custom://h"} {
		_, err := New(in, testUser, testPassword)
		if err == nil {
			t.Fatalf("New(%q): got nil error, want error", in)
		}
		scheme := in[:strings.IndexByte(in, ':')]
		if strings.Contains(err.Error(), scheme) {
			t.Errorf("New(%q) error %q echoes the untrusted scheme", in, err.Error())
		}
	}
}
