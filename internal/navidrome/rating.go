package navidrome

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
)

// SetRating sets the 0–5 rating of the track with the given id; 0 clears
// the rating. The rating is validated before any request is made. Like
// every write, it goes out as an HTTP POST with every parameter — token
// auth included — form-encoded in the request body, so no secret ever
// rides in a URL.
func (c *Client) SetRating(ctx context.Context, id string, rating int) error {
	if id == "" {
		return errors.New("navidrome: track id is empty")
	}
	if rating < 0 || rating > 5 {
		return fmt.Errorf("navidrome: rating %d is out of range 0..5", rating)
	}
	_, err := c.post(ctx, "setRating", url.Values{
		"id":     []string{id},
		"rating": []string{strconv.Itoa(rating)},
	})
	return err
}

// SetStarred stars (loves) or unstars the track with the given id. The
// Subsonic API has no single endpoint for both directions, so this picks
// star or unstar accordingly. Both go out as an HTTP POST with every
// parameter — token auth included — form-encoded in the request body,
// leaving the URL free of secrets.
func (c *Client) SetStarred(ctx context.Context, id string, starred bool) error {
	if id == "" {
		return errors.New("navidrome: track id is empty")
	}
	endpoint := "unstar"
	if starred {
		endpoint = "star"
	}
	_, err := c.post(ctx, endpoint, url.Values{"id": []string{id}})
	return err
}
