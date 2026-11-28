package navidrome

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
)

// SetRating sets the 0–5 rating of the track with the given id; 0 clears
// it. Auth goes in the POST body, never the URL.
func (c *Client) SetRating(ctx context.Context, id string, rating int) error {
	if id == "" {
		return errors.New("navidrome: track id is empty")
	}
	if rating < 0 || rating > 5 {
		return fmt.Errorf("navidrome: rating %d is out of range 0..5", rating)
	}
	return c.post(
		ctx,
		"setRating",
		url.Values{
			"id":     []string{id},
			"rating": []string{strconv.Itoa(rating)},
		},
	)
}

// SetStarred stars (loves) or unstars the track with the given id. Auth
// goes in the POST body, never the URL.
func (c *Client) SetStarred(ctx context.Context, id string, starred bool) error {
	if id == "" {
		return errors.New("navidrome: track id is empty")
	}
	endpoint := "unstar"
	if starred {
		endpoint = "star"
	}
	return c.post(ctx, endpoint, url.Values{
		"id": []string{id},
	})
}
