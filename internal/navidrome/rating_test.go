package navidrome

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// requirePostForm asserts the POST form contract the write endpoints use:
// an HTTP POST whose URL query stays empty and whose mandatory auth
// parameters ride form-encoded in the body.
func requirePostForm(t *testing.T, r *http.Request) url.Values {
	t.Helper()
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
	return r.PostForm
}

func TestSetRatingSendsFormPOST(t *testing.T) {
	for name, rating := range map[string]int{"set 4": 4, "clear 0": 0, "max 5": 5} {
		t.Run(name, func(t *testing.T) {
			var gotID, gotRating string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/rest/setRating" {
					t.Errorf("path = %q, want /rest/setRating", r.URL.Path)
				}
				form := requirePostForm(t, r)
				gotID, gotRating = form.Get("id"), form.Get("rating")
				respond(t, w, okPayload())
			}))
			defer srv.Close()

			c, err := New(srv.URL, testUser, testPassword)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if err := c.SetRating(context.Background(), "tr-7", rating); err != nil {
				t.Fatalf("SetRating: %v", err)
			}
			if gotID != "tr-7" {
				t.Errorf("id = %q, want tr-7", gotID)
			}
			if want := string(rune('0' + rating)); gotRating != want {
				t.Errorf("rating = %q, want %q", gotRating, want)
			}
		})
	}
}

func TestSetStarredSendsFormPOST(t *testing.T) {
	cases := []struct {
		starred  bool
		endpoint string
	}{
		{true, "/rest/star"},
		{false, "/rest/unstar"},
	}
	for _, tc := range cases {
		t.Run(tc.endpoint, func(t *testing.T) {
			var gotID string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.endpoint {
					t.Errorf("path = %q, want %s", r.URL.Path, tc.endpoint)
				}
				form := requirePostForm(t, r)
				gotID = form.Get("id")
				respond(t, w, okPayload())
			}))
			defer srv.Close()

			c, err := New(srv.URL, testUser, testPassword)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if err := c.SetStarred(context.Background(), "tr-7", tc.starred); err != nil {
				t.Fatalf("SetStarred: %v", err)
			}
			if gotID != "tr-7" {
				t.Errorf("id = %q, want tr-7", gotID)
			}
		})
	}
}

func TestSetRatingValidation(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if err := c.SetRating(ctx, "", 3); err == nil {
		t.Error("SetRating with empty id: got nil error, want error")
	}
	for _, rating := range []int{-1, 6, 100} {
		if err := c.SetRating(ctx, "tr-1", rating); err == nil {
			t.Errorf("SetRating with rating %d: got nil error, want error", rating)
		}
	}
}

func TestSetStarredValidation(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.SetStarred(context.Background(), "", true); err == nil {
		t.Error("SetStarred with empty id: got nil error, want error")
	}
	if err := c.SetStarred(context.Background(), "", false); err == nil {
		t.Error("unstar with empty id: got nil error, want error")
	}
}

// TestRatingEditFailuresAreSanitized keeps the write endpoints under the
// same secret-hygiene rules as the rest of the client: neither the
// server's own message nor the authenticated URL/body may surface in
// errors. Any secret that did leak would appear in the transport bar.
func TestRatingEditFailuresAreSanitized(t *testing.T) {
	var salt, tok string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		salt, tok = r.Form.Get("s"), r.Form.Get("t")
		respond(t, w, map[string]any{
			"status": "failed",
			"error":  map[string]any{"code": 50, "message": "not allowed " + testPassword},
		})
	}))
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for name, call := range map[string]func() error{
		"setRating": func() error { return c.SetRating(context.Background(), "tr-1", 3) },
		"star":      func() error { return c.SetStarred(context.Background(), "tr-1", true) },
		"unstar":    func() error { return c.SetStarred(context.Background(), "tr-1", false) },
	} {
		t.Run(name, func(t *testing.T) {
			err := call()
			if err == nil {
				t.Fatal("got nil error, want error")
			}
			msg := err.Error()
			if !strings.Contains(msg, "50") || !strings.Contains(msg, "not authorized") {
				t.Errorf("error %q does not carry the safe code description", msg)
			}
			for _, secret := range []string{testPassword, salt, tok, srv.URL} {
				if secret == "" {
					continue
				}
				if strings.Contains(msg, secret) {
					t.Errorf("error %q leaks %q", msg, secret)
				}
			}
		})
	}
}
