package navidrome

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScrobbleSubmissions(t *testing.T) {
	for name, submission := range map[string]bool{"now-playing": false, "play": true} {
		t.Run(
			name,
			func(t *testing.T) {
				var form url.Values
				srv := httptest.NewServer(
					http.HandlerFunc(
						func(w http.ResponseWriter, r *http.Request) {
							assert.Equal(t, "/rest/scrobble", r.URL.Path)
							assert.Equal(t, http.MethodPost, r.Method)
							assert.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
							assert.Empty(t, r.URL.Query(), "secrets stay out of URLs")
							if !assert.NoError(t, r.ParseForm()) {
								return
							}
							assertAuth(t, r.PostForm)
							form = r.PostForm
							respond(t, w, okPayload())
						},
					),
				)
				defer srv.Close()

				c, err := New(srv.URL, testUser, testPassword)
				require.NoError(t, err)
				require.NoError(t, c.Scrobble(context.Background(), "tr-9", submission))
				assert.Equal(t, "tr-9", form.Get("id"))
				assert.Equal(t, strconv.FormatBool(submission), form.Get("submission"))
				ms, err := strconv.ParseInt(form.Get("time"), 10, 64)
				require.NoError(t, err)
				assert.WithinDuration(t, time.Now(), time.UnixMilli(ms), time.Minute)
			},
		)
	}
}

func TestScrobbleRequiresID(t *testing.T) {
	c, err := New("https://music.example.com", testUser, testPassword)
	require.NoError(t, err, "New")
	require.Error(t, c.Scrobble(context.Background(), "", true))
}

func TestScrobbleFailuresAreSanitized(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				respond(
					t,
					w,
					map[string]any{
						"status": "failed",
						"error":  map[string]any{"code": 70, "message": "not found " + testPassword},
					},
				)
			},
		),
	)
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	require.NoError(t, err, "New")
	err = c.Scrobble(context.Background(), "tr-x", true)
	require.Error(t, err)
	msg := err.Error()
	assert.Contains(t, msg, "70", "error does not carry the safe code description")
	assert.Contains(t, msg, "not found", "error does not carry the safe code description")
	assert.NotContains(t, msg, testPassword, "error reflects the server message")
}
