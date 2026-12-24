package navidrome

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	clientName       = "gmusic"
	apiVersion       = "1.16.1"
	requestTimeout   = 15 * time.Second
	maxResponseBytes = 32 << 20
)

const (
	// Counts at or below zero select the default; larger ones are capped.
	defaultSearchCount = 20
	maxSearchCount     = 200

	libraryPageSize = 1000
)

// Playlist is a server-side playlist summary.
type Playlist struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	SongCount int    `json:"songCount"`
	Duration  int    `json:"duration"`
}

// Track is a single song entry within a playlist. Its metadata is
// server-authoritative and never derived locally.
type Track struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Artist    string `json:"artist"`
	Album     string `json:"album"`
	Duration  int    `json:"duration"`
	TrackNum  int    `json:"track"`      // position within its album, 0 when unknown
	PlayCount int64  `json:"playCount"`  // server-recorded play count
	Rating    int    `json:"userRating"` // user's own 0–5 stars, 0 when unrated (not averageRating)
	Starred   string `json:"starred"`    // server timestamp when loved; "" when not
	CoverArt  string `json:"coverArt"`   // id of the track's cover image, "" when unknown
	AlbumID   string `json:"albumId"`    // id of the track's album; its cover is a fallback
	ArtistID  string `json:"artistId"`   // id of the track's artist, "" when unknown
	Genre     string `json:"genre"`      // the track's genre, "" when unknown

	Played Timestamp `json:"played"` // when the account last played it, zero when never or unknown
}

// IsStarred reports whether the track is loved (starred) on the server.
func (t Track) IsStarred() bool { return t.Starred != "" }

// Timestamp is an optional server date. A value it cannot read decodes to the
// zero time, so one odd entry never fails the response with it.
type Timestamp struct{ time.Time }

// UnmarshalJSON implements json.Unmarshaler and never returns an error.
func (t *Timestamp) UnmarshalJSON(b []byte) error {
	t.Time = time.Time{}
	var s string
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	if parsed, err := time.Parse(time.RFC3339, s); err == nil {
		t.Time = parsed
	}
	return nil
}

// Client talks to a Navidrome (Subsonic-compatible) server. It is safe for
// concurrent use.
type Client struct {
	base     *url.URL
	username string
	password string
	http     *http.Client
}

// New creates a client for the server at serverURL. The URL may include a
// base path (e.g. https://music.example.com/navidrome) and must use http or
// https. Errors never contain credentials.
func New(serverURL, username, password string) (*Client, error) {
	trimmed := strings.TrimSpace(serverURL)
	if trimmed == "" {
		return nil, errors.New("navidrome: server URL is empty")
	}
	// url.Parse errors echo the input, which could hold a password in the
	// userinfo, so report a generic message instead.
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, errors.New("navidrome: invalid server URL")
	}
	// Do not echo the scheme back: it is arbitrary untrusted input.
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("navidrome: unsupported server URL scheme (use http or https)")
	}
	if u.Host == "" {
		return nil, errors.New("navidrome: server URL is missing a host")
	}
	// Never carry credentials or fragments inside the stored URL.
	u.User = nil
	u.Fragment = ""
	return &Client{
		base:     u,
		username: username,
		password: password,
		http:     &http.Client{Timeout: requestTimeout},
	}, nil
}

// SetTransport replaces how requests are sent, which is otherwise
// http.DefaultTransport. Call it before the client is first used.
func (c *Client) SetTransport(rt http.RoundTripper) {
	c.http.Transport = rt
}

// Ping verifies that the server is reachable and the credentials are valid.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.get(ctx, "ping", nil)
	return err
}

// Playlists returns every playlist on the server. It returns an empty slice
// when the server has none.
func (c *Client) Playlists(ctx context.Context) ([]Playlist, error) {
	r, err := c.get(ctx, "getPlaylists", nil)
	if err != nil {
		return nil, err
	}
	if r.Playlists == nil {
		return []Playlist{}, nil
	}
	return r.Playlists.Playlists, nil
}

// Playlist returns the tracks of the playlist with the given id, in server
// order. It returns an empty slice for an empty playlist.
func (c *Client) Playlist(ctx context.Context, id string) ([]Track, error) {
	if id == "" {
		return nil, errors.New("navidrome: playlist id is empty")
	}
	r, err := c.get(ctx, "getPlaylist", url.Values{
		"id": []string{id},
	})
	if err != nil {
		return nil, err
	}
	if r.Playlist == nil {
		return []Track{}, nil
	}
	return r.Playlist.Tracks, nil
}

// Scrobble marks the track "now playing" (submission false) or records a
// play (submission true). started is when the play began. Auth goes in the
// POST body, never the URL.
func (c *Client) Scrobble(ctx context.Context, id string, started time.Time, submission bool) error {
	if id == "" {
		return errors.New("navidrome: track id is empty")
	}
	return c.post(ctx,
		"scrobble",
		url.Values{
			"id":         []string{id},
			"time":       []string{strconv.FormatInt(started.UnixMilli(), 10)},
			"submission": []string{strconv.FormatBool(submission)},
		},
	)
}

// SearchTracks searches the server library for songs matching query and
// returns them in server relevance order. It uses the Subsonic search3
// endpoint with songs only (artists and albums are not requested). An empty
// or whitespace-only query is rejected rather than silently matching the
// whole library. count is bounded: values at or below zero select
// defaultSearchCount and values above maxSearchCount are capped, so one call
// can never request an unbounded number of entries. The request is bounded
// by ctx and the client timeout; failures follow the client's usual
// sanitization rules — never credentials, request URLs or server-supplied
// error text. An empty result is reported as an empty slice.
func (c *Client) SearchTracks(ctx context.Context, query string, count int) ([]Track, error) {
	if strings.TrimSpace(query) == "" {
		return nil, errors.New("navidrome: search query is empty")
	}
	if count <= 0 {
		count = defaultSearchCount
	}
	if count > maxSearchCount {
		count = maxSearchCount
	}
	r, err := c.get(ctx,
		"search3",
		url.Values{
			"query":       []string{query},
			"songCount":   []string{strconv.Itoa(count)},
			"artistCount": []string{"0"},
			"albumCount":  []string{"0"},
		},
	)
	if err != nil {
		return nil, err
	}
	if r.SearchResult3 == nil {
		return []Track{}, nil
	}
	return r.SearchResult3.Songs, nil
}

// LibrarySongs returns every song in the server's library by paging search3
// with an empty query. Unlike SearchTracks it is unbounded by design: callers
// bound it through ctx. Songs the server repeats across pages appear once.
func (c *Client) LibrarySongs(ctx context.Context) ([]Track, error) {
	var songs []Track
	seen := make(map[string]bool)
	for offset := 0; ; offset += libraryPageSize {
		r, err := c.get(ctx,
			"search3",
			url.Values{
				"query":       []string{""},
				"songCount":   []string{strconv.Itoa(libraryPageSize)},
				"songOffset":  []string{strconv.Itoa(offset)},
				"artistCount": []string{"0"},
				"albumCount":  []string{"0"},
			},
		)
		if err != nil {
			return nil, err
		}
		if r.SearchResult3 == nil {
			return songs, nil
		}
		for _, t := range r.SearchResult3.Songs {
			if !seen[t.ID] {
				seen[t.ID] = true
				songs = append(songs, t)
			}
		}
		if len(r.SearchResult3.Songs) < libraryPageSize {
			return songs, nil
		}
	}
}

// StreamURL returns a pre-authenticated streaming URL for the track with the
// given id. Each call embeds a fresh salt.
func (c *Client) StreamURL(id string) (string, error) {
	if id == "" {
		return "", errors.New("navidrome: track id is empty")
	}
	u, err := c.endpointURL("stream", url.Values{
		"id": []string{id},
	})
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// endpointURL builds an authenticated URL for the given REST endpoint.
func (c *Client) endpointURL(endpoint string, extra url.Values) (*url.URL, error) {
	salt, err := newSalt()
	if err != nil {
		return nil, fmt.Errorf("navidrome: generate salt: %w", err)
	}
	u := *c.base
	u.Path = joinPath(u.Path, "rest", endpoint)
	q := u.Query()
	q.Set("u", c.username)
	q.Set("t", token(c.password, salt))
	q.Set("s", salt)
	q.Set("v", apiVersion)
	q.Set("c", clientName)
	q.Set("f", "json")
	for k, vs := range extra {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return &u, nil
}

// get performs an authenticated GET against endpoint and decodes the
// Subsonic JSON envelope. Both the HTTP client timeout and ctx bound the
// request; the response body is size-limited.
func (c *Client) get(ctx context.Context, endpoint string, extra url.Values) (*subsonicResponse, error) {
	u, err := c.endpointURL(endpoint, extra)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		// http.NewRequestWithContext returns *url.Error, which embeds the
		// authenticated URL; unreachable for the URLs built here, but never
		// wrap it regardless.
		return nil, fmt.Errorf("navidrome: build %s request", endpoint)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, transportError(endpoint, err)
	}
	defer resp.Body.Close()
	return decodeEnvelope(endpoint, resp)
}

// post performs an authenticated write. Every parameter, token included,
// is form-encoded in the body so the URL holds no secrets; the body is
// never echoed into an error.
func (c *Client) post(ctx context.Context, endpoint string, extra url.Values) error {
	form, err := c.authForm()
	if err != nil {
		return err
	}
	for k, vs := range extra {
		for _, v := range vs {
			form.Add(k, v)
		}
	}
	u := *c.base
	u.Path = joinPath(u.Path, "rest", endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		// *url.Error embeds the URL; unreachable for the URLs built here,
		// but never wrap it regardless.
		return fmt.Errorf("navidrome: build %s request", endpoint)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return transportError(endpoint, err)
	}
	defer resp.Body.Close()
	_, err = decodeEnvelope(endpoint, resp)
	return err
}

// authForm returns the form values every authenticated request carries: a
// fresh salt with its token, plus the client identification.
func (c *Client) authForm() (url.Values, error) {
	salt, err := newSalt()
	if err != nil {
		return nil, fmt.Errorf("navidrome: generate salt: %w", err)
	}
	f := url.Values{}
	f.Set("u", c.username)
	f.Set("t", token(c.password, salt))
	f.Set("s", salt)
	f.Set("v", apiVersion)
	f.Set("c", clientName)
	f.Set("f", "json")
	return f, nil
}

// decodeEnvelope reads and validates the Subsonic JSON envelope. The
// numeric status alone is used (the reason phrase is server-controlled
// text that could reflect request credentials back to us), the body is
// size-limited, and server error text is reduced to a fixed code name.
func decodeEnvelope(endpoint string, resp *http.Response) (*subsonicResponse, error) {
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("navidrome: %s returned HTTP status %d", endpoint, resp.StatusCode)
	}
	var envelope struct {
		Response subsonicResponse `json:"subsonic-response"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&envelope); err != nil {
		return nil, fmt.Errorf("navidrome: decode %s response: %w", endpoint, err)
	}
	r := &envelope.Response
	// The server error message and status string are arbitrary server text
	// that may echo request credentials, so neither is included in errors.
	if r.Error != nil {
		return nil, fmt.Errorf(
			"navidrome: %s failed: server error %d (%s)",
			endpoint,
			r.Error.Code,
			subsonicErrorName(r.Error.Code),
		)
	}
	if r.Status != "ok" {
		return nil, fmt.Errorf("navidrome: %s returned failure status", endpoint)
	}
	return r, nil
}

// transportError rewrites an error from http.Client.Do. Those errors are
// *url.Error values whose message embeds the full request URL — including
// the username, token and salt — so the underlying error is never wrapped.
// Cancellation and timeouts keep their errors.Is identity by wrapping the
// context sentinels instead of the opaque transport error.
func transportError(endpoint string, err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("navidrome: request %s canceled: %w", endpoint, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("navidrome: request %s timed out: %w", endpoint, context.DeadlineExceeded)
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return fmt.Errorf("navidrome: request %s timed out: %w", endpoint, context.DeadlineExceeded)
	}
	return fmt.Errorf("navidrome: request %s failed", endpoint)
}

// subsonicErrorName maps a Subsonic API error code to a fixed, safe
// description. Codes are defined by the Subsonic API; anything else is
// reported generically rather than trusting server-supplied text.
func subsonicErrorName(code int) string {
	switch code {
	case 0:
		return "generic error"
	case 10:
		return "missing parameter"
	case 20:
		return "client must upgrade"
	case 30:
		return "server must upgrade"
	case 40:
		return "wrong username or password"
	case 41:
		return "token authentication not supported for LDAP users"
	case 50:
		return "user not authorized"
	case 60:
		return "trial period expired"
	case 70:
		return "requested data not found"
	default:
		return "unknown error"
	}
}

// subsonicResponse is the subset of the Subsonic JSON envelope gmusic uses.
type subsonicResponse struct {
	Status string `json:"status"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Playlists *struct {
		Playlists []Playlist `json:"playlist"`
	} `json:"playlists"`
	Playlist *struct {
		Tracks []Track `json:"entry"`
	} `json:"playlist"`
	SearchResult3 *struct {
		Songs []Track `json:"song"`
	} `json:"searchResult3"`
}

// token computes the Subsonic auth token: md5(password + salt), hex-encoded.
func token(password, salt string) string {
	sum := md5.Sum([]byte(password + salt))
	return hex.EncodeToString(sum[:])
}

// newSalt returns a fresh random salt as hex, as required per request by the
// Subsonic token auth scheme.
func newSalt() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// joinPath appends elems to a base path, tolerating a trailing slash.
func joinPath(base string, elems ...string) string {
	return strings.TrimSuffix(base, "/") + "/" + strings.Join(elems, "/")
}
