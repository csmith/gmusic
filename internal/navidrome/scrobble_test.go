package navidrome

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestScrobbleSubmissions covers both scrobble flavours: submission=false
// ("now playing") and submission=true (a recorded play). Both are HTTP
// POSTs with the mandatory auth parameters and id/time/submission form-
// encoded in the request body — the URL query must stay empty so no secret
// ever rides in a URL.
func TestScrobbleSubmissions(t *testing.T) {
	for name, submission := range map[string]bool{"now-playing": false, "play": true} {
		t.Run(name, func(t *testing.T) {
			var gotID, gotSub, gotTime string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/rest/scrobble" {
					t.Errorf("path = %q, want /rest/scrobble", r.URL.Path)
				}
				if r.Method != http.MethodPost {
					t.Errorf("method = %q, want POST", r.Method)
				}
				if ct := r.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
					t.Errorf("Content-Type = %q, want application/x-www-form-urlencoded", ct)
				}
				if n := len(r.URL.Query()); n != 0 {
					t.Errorf("URL query holds %d parameters, want 0 (secrets stay out of URLs)", n)
				}
				if err := r.ParseForm(); err != nil {
					t.Fatalf("parse form body: %v", err)
				}
				requireAuth(t, r.PostForm)
				gotID, gotSub, gotTime = r.PostForm.Get("id"), r.PostForm.Get("submission"), r.PostForm.Get("time")
				respond(t, w, okPayload())
			}))
			defer srv.Close()

			c, err := New(srv.URL, testUser, testPassword)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if err := c.Scrobble(context.Background(), "tr-9", submission); err != nil {
				t.Fatalf("Scrobble: %v", err)
			}
			if gotID != "tr-9" {
				t.Errorf("id = %q, want tr-9", gotID)
			}
			if want := strconv.FormatBool(submission); gotSub != want {
				t.Errorf("submission = %q, want %q", gotSub, want)
			}
			ms, err := strconv.ParseInt(gotTime, 10, 64)
			if err != nil {
				t.Fatalf("time parameter %q is not an integer: %v", gotTime, err)
			}
			if d := time.Since(time.UnixMilli(ms)); d < -time.Minute || d > time.Minute {
				t.Errorf("time = %d, want a timestamp near now (off by %v)", ms, d)
			}
		})
	}
}

func TestScrobbleRequiresID(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Scrobble(context.Background(), "", true); err == nil {
		t.Error("Scrobble with empty id: got nil error, want error")
	}
}

// TestScrobbleFailuresAreSanitized keeps the scrobble endpoint under the same
// secret-hygiene rules as the rest of the client: the server's own message
// must never surface in errors.
func TestScrobbleFailuresAreSanitized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respond(t, w, map[string]any{
			"status": "failed",
			"error":  map[string]any{"code": 70, "message": "not found " + testPassword},
		})
	}))
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = c.Scrobble(context.Background(), "tr-x", true)
	if err == nil {
		t.Fatal("Scrobble against API error: got nil error, want error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "70") || !strings.Contains(msg, "not found") {
		t.Errorf("error %q does not carry the safe code description", msg)
	}
	if strings.Contains(msg, testPassword) {
		t.Errorf("error %q reflects the server message", msg)
	}
}
