package navidrome

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlaylistTrackMetadata(t *testing.T) {
	// Mirrors Navidrome: userRating appears only once the user has rated the
	// track, and averageRating is everyone's mean, not the user's stars.
	srv := httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				respond(
					t,
					w,
					map[string]any{
						"status": "ok",
						"playlist": map[string]any{
							"id":   "pl-1",
							"name": "Favourites",
							"entry": []map[string]any{
								{
									// Rated and loved by the current user; other
									// listeners have rated it too, so the server also
									// sends the (fractional) average.
									"id": "tr-1", "title": "One", "artist": "A", "album": "X",
									"duration": 201, "track": 3, "playCount": 12,
									"userRating": 4, "averageRating": 4.5,
									"starred": "2024-05-01T10:00:00Z",
								},
								{
									// Unrated by the current user although others have
									// rated it: only averageRating is present, and it
									// must not leak into Rating.
									"id": "tr-2", "title": "Two", "artist": "B", "album": "X",
									"duration": 180, "playCount": 2, "averageRating": 3.75,
								},
								{
									// Fully untagged statistics: everything absent.
									"id": "tr-3", "title": "Three", "artist": "C", "album": "X",
									"duration": 150,
								},
								{
									// Maximum rating: must survive as 5, not 0.
									"id": "tr-4", "title": "Four", "artist": "D", "album": "X",
									"duration": 220, "track": 9, "userRating": 5,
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
	got, err := c.Playlist(context.Background(), "pl-1")
	require.NoError(t, err, "Playlist")

	require.Len(t, got, 4)
	first := got[0]
	assert.Equal(t, 3, first.TrackNum)
	assert.Equal(t, int64(12), first.PlayCount)
	assert.Equal(t, 4, first.Rating, "Rating comes from userRating, not averageRating")
	assert.True(t, first.IsStarred(), "IsStarred (starred %q)", first.Starred)

	second := got[1]
	assert.Equal(t, 0, second.Rating, "Rating for a user-unrated track with averageRating 3.75")
	assert.Equal(t, int64(2), second.PlayCount)
	assert.False(t, second.IsStarred(), "IsStarred for a track with no starred timestamp")

	third := got[2]
	assert.Equal(t, 0, third.TrackNum, "absent metadata not zero: %+v", third)
	assert.Equal(t, int64(0), third.PlayCount, "absent metadata not zero: %+v", third)
	assert.Equal(t, 0, third.Rating, "absent metadata not zero: %+v", third)

	fourth := got[3]
	assert.Equal(t, 5, fourth.Rating)
	assert.Equal(t, 9, fourth.TrackNum)
}
