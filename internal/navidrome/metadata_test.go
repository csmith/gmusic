package navidrome

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestPlaylistTrackMetadata checks that the server-authoritative table
// metadata — album track position, play count, rating and starred
// timestamp — is parsed from getPlaylist entries, with absent fields left
// at their zero values. The payloads mirror what Navidrome actually
// serializes: the user's own rating is the userRating field (present only
// when the logged-in user has rated the track), while averageRating is a
// separate float with the mean of everyone's ratings. There is no
// "rating" field on songs in the Subsonic/OpenSubsonic schema.
func TestPlaylistTrackMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respond(t, w, map[string]any{
			"status": "ok",
			"playlist": map[string]any{
				"id": "pl-1", "name": "Favourites",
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
		})
	}))
	defer srv.Close()

	c, err := New(srv.URL, testUser, testPassword)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := c.Playlist(context.Background(), "pl-1")
	if err != nil {
		t.Fatalf("Playlist: %v", err)
	}

	if len(got) != 4 {
		t.Fatalf("Playlist returned %d tracks, want 4", len(got))
	}
	first := got[0]
	if first.TrackNum != 3 {
		t.Errorf("TrackNum = %d, want 3", first.TrackNum)
	}
	if first.PlayCount != 12 {
		t.Errorf("PlayCount = %d, want 12", first.PlayCount)
	}
	if first.Rating != 4 {
		t.Errorf("Rating = %d, want 4 (from userRating, not averageRating)", first.Rating)
	}
	if !first.IsStarred() {
		t.Errorf("IsStarred = false, want true (starred %q)", first.Starred)
	}

	second := got[1]
	if second.Rating != 0 {
		t.Errorf("Rating = %d for a user-unrated track with averageRating 3.75, want 0 (the average is not the user's stars)", second.Rating)
	}
	if second.PlayCount != 2 {
		t.Errorf("PlayCount = %d, want 2", second.PlayCount)
	}
	if second.IsStarred() {
		t.Error("IsStarred = true for a track with no starred timestamp")
	}

	third := got[2]
	if third.TrackNum != 0 || third.PlayCount != 0 || third.Rating != 0 {
		t.Errorf("absent metadata not zero: %+v", third)
	}

	fourth := got[3]
	if fourth.Rating != 5 {
		t.Errorf("Rating = %d, want 5", fourth.Rating)
	}
	if fourth.TrackNum != 9 {
		t.Errorf("TrackNum = %d, want 9", fourth.TrackNum)
	}
}
