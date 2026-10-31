package navidrome

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertPostForm asserts the POST form contract the write endpoints use:
// an HTTP POST whose URL query stays empty and whose mandatory auth
// parameters ride form-encoded in the body. It never stops the test, so it
// is safe to call from fake-server handlers; an unparseable body yields an
// empty form.
func assertPostForm(t *testing.T, r *http.Request) url.Values {
	t.Helper()
	assert.Equal(t, http.MethodPost, r.Method)
	assert.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
	assert.Empty(t, r.URL.Query(), "secrets stay out of URLs")
	if err := r.ParseForm(); err != nil {
		assert.Failf(t, "parse form body", "%v", err)
		return url.Values{}
	}
	assertAuth(t, r.PostForm)
	return r.PostForm
}

func TestSetRatingSendsFormPOST(t *testing.T) {
	for name, rating := range map[string]int{"set 4": 4, "clear 0": 0, "max 5": 5} {
		t.Run(
			name,
			func(t *testing.T) {
				var gotID, gotRating string
				srv := httptest.NewServer(
					http.HandlerFunc(
						func(w http.ResponseWriter, r *http.Request) {
							assert.Equal(t, "/rest/setRating", r.URL.Path)
							form := assertPostForm(t, r)
							gotID, gotRating = form.Get("id"), form.Get("rating")
							respond(t, w, okPayload())
						},
					),
				)
				defer srv.Close()

				c, err := New(srv.URL, testUser, testPassword)
				require.NoError(t, err, "New")
				require.NoError(t, c.SetRating(context.Background(), "tr-7", rating), "SetRating")
				assert.Equal(t, "tr-7", gotID)
				assert.Equal(t, string(rune('0'+rating)), gotRating)
			},
		)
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
		t.Run(
			tc.endpoint,
			func(t *testing.T) {
				var gotID string
				srv := httptest.NewServer(
					http.HandlerFunc(
						func(w http.ResponseWriter, r *http.Request) {
							assert.Equal(t, tc.endpoint, r.URL.Path)
							gotID = assertPostForm(t, r).Get("id")
							respond(t, w, okPayload())
						},
					),
				)
				defer srv.Close()

				c, err := New(srv.URL, testUser, testPassword)
				require.NoError(t, err, "New")
				require.NoError(t, c.SetStarred(context.Background(), "tr-7", tc.starred), "SetStarred")
				assert.Equal(t, "tr-7", gotID)
			},
		)
	}
}

func TestSetRatingValidation(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	require.NoError(t, err, "New")
	ctx := context.Background()
	require.Error(t, c.SetRating(ctx, "", 3), "SetRating with empty id")
	for _, rating := range []int{-1, 6, 100} {
		require.Error(t, c.SetRating(ctx, "tr-1", rating), "SetRating with rating %d", rating)
	}
}

func TestSetStarredValidation(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	require.NoError(t, err, "New")
	require.Error(t, c.SetStarred(context.Background(), "", true), "SetStarred with empty id")
	require.Error(t, c.SetStarred(context.Background(), "", false), "unstar with empty id")
}

func TestRatingEditFailuresAreSanitized(t *testing.T) {
	var salt, tok string
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				r.ParseForm()
				salt, tok = r.Form.Get("s"), r.Form.Get("t")
				respond(
					t,
					w,
					map[string]any{
						"status": "failed",
						"error":  map[string]any{"code": 50, "message": "not allowed " + testPassword},
					},
				)
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err, "New")

	for name, call := range map[string]func() error{
		"setRating": func() error { return c.SetRating(context.Background(), "tr-1", 3) },
		"star":      func() error { return c.SetStarred(context.Background(), "tr-1", true) },
		"unstar":    func() error { return c.SetStarred(context.Background(), "tr-1", false) },
	} {
		t.Run(
			name,
			func(t *testing.T) {
				err := call()
				require.Error(t, err)
				msg := err.Error()
				assert.Contains(t, msg, "50", "error does not carry the safe code description")
				assert.Contains(t, msg, "not authorized", "error does not carry the safe code description")
				for _, secret := range []string{testPassword, salt, tok, srv.URL} {
					if secret == "" {
						continue
					}
					assert.NotContains(t, msg, secret, "error leaks a secret")
				}
			},
		)
	}
}
