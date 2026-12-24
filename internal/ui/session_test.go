package ui

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/config"
	"chameth.com/gmusic/internal/navidrome"
)

// tracksResp is one gated getPlaylist response.
type tracksResp struct {
	tracks []navidrome.Track
	fail   bool // respond with HTTP 500
}

// scrobbleRec is one observed /rest/scrobble request.
type scrobbleRec struct {
	id         string
	submission bool
}

// editRec is one observed rating/star/unstar request.
type editRec struct {
	kind   string // "rating" | "star" | "unstar"
	id     string
	rating int
}

// fakeServer is a minimal Subsonic server: fixed password (token auth is
// verified), a mutable playlist/track library, and optional response gates
// that let a test hold requests open and release them in a chosen order.
type fakeServer struct {
	srv *httptest.Server

	mu         sync.Mutex
	password   string // accepted password; "" accepts any credentials
	playlists  []navidrome.Playlist
	tracks     map[string][]navidrome.Track
	failTracks map[string]bool

	librarySongs    []navidrome.Track
	libraryGate     chan []navidrome.Track
	libraryRequests atomic.Int32
	failLibrary     atomic.Bool

	playlistGate chan chan []navidrome.Playlist
	trackGate    chan tracksResp
	pingGate     chan bool // non-nil: next ping blocks; released value = auth ok
	scrobbleGate chan bool // non-nil: next scrobble blocks; released value = ok

	plRequests  atomic.Int32
	trRequests  atomic.Int32
	pingReqs    atomic.Int32
	npRequests  atomic.Int32 // submission=false scrobbles
	subRequests atomic.Int32 // submission=true scrobbles

	scrMu          sync.Mutex
	scrLog         []scrobbleRec
	subTimes       []string // the time parameter of each submission
	failNowPlaying atomic.Bool
	failSubmission atomic.Bool
	// badScrobbleReqs counts scrobble requests that violate the POST form
	// contract: wrong method, parameters in the URL query, or missing auth
	// fields in the body. Tests assert it stays at zero.
	badScrobbleReqs atomic.Int32
	// badEditReqs counts rating/star/unstar requests that violate the same
	// POST form contract. Tests assert it stays at zero.
	badEditReqs atomic.Int32

	cover          []byte
	coverGate      chan bool
	coverRequests  atomic.Int32
	failCover      atomic.Bool
	lastCoverQuery url.Values

	searchMu       sync.Mutex
	searchLog      []string               // queries, arrival order
	searchGate     chan []navidrome.Track // non-nil: next search blocks on it
	searchRequests atomic.Int32

	editMu         sync.Mutex
	editLog        []editRec
	ratingRequests atomic.Int32
	starRequests   atomic.Int32
	failRating     atomic.Bool
	failStar       atomic.Bool
	editGate       chan bool
}

func startFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	s := &fakeServer{
		tracks:     map[string][]navidrome.Track{},
		failTracks: map[string]bool{},
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the server's base URL, for use as a ServerURL.
func (s *fakeServer) URL() string { return s.srv.URL }

func (s *fakeServer) setLibrary(playlists []navidrome.Playlist, tracks map[string][]navidrome.Track) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.playlists, s.tracks = playlists, tracks
}

func (s *fakeServer) failTrack(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failTracks[id] = true
}

func (s *fakeServer) setPassword(pw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.password = pw
}

// queuePlaylistResponses arms the next n getPlaylists requests to block
// until released through the returned channels, in request order.
func (s *fakeServer) queuePlaylistResponses(n int) []chan []navidrome.Playlist {
	s.mu.Lock()
	s.playlistGate = make(chan chan []navidrome.Playlist, n)
	s.mu.Unlock()
	out := make([]chan []navidrome.Playlist, n)
	for i := range out {
		ch := make(chan []navidrome.Playlist) // unbuffered: release order is the test's
		s.playlistGate <- ch
		out[i] = ch
	}
	return out
}

// queueTrackResponse arms the next getPlaylist (track list) request to block
// until released through the returned channel.
func (s *fakeServer) queueTrackResponse() chan tracksResp {
	ch := make(chan tracksResp)
	s.mu.Lock()
	s.trackGate = ch
	s.mu.Unlock()
	return ch
}

// queuePingResponse arms the next ping request to block until released
// through the returned channel; the released value decides ok vs a
// wrong-credentials failure.
func (s *fakeServer) queuePingResponse() chan bool {
	ch := make(chan bool)
	s.mu.Lock()
	s.pingGate = ch
	s.mu.Unlock()
	return ch
}

// queueScrobbleResponse arms the next scrobble request to block until
// released through the returned channel; the released value decides ok vs
// an HTTP 500 failure.
func (s *fakeServer) queueScrobbleResponse() chan bool {
	ch := make(chan bool)
	s.mu.Lock()
	s.scrobbleGate = ch
	s.mu.Unlock()
	return ch
}

// scrobbleLog returns a copy of every scrobble request seen so far, in
// arrival order.
func (s *fakeServer) scrobbleLog() []scrobbleRec {
	s.scrMu.Lock()
	defer s.scrMu.Unlock()
	return append([]scrobbleRec(nil), s.scrLog...)
}

func (s *fakeServer) setFailNowPlaying(v bool) { s.failNowPlaying.Store(v) }

func (s *fakeServer) setFailSubmission(v bool) { s.failSubmission.Store(v) }

// setCover installs the image bytes served by /rest/getCoverArt.
func (s *fakeServer) setCover(b []byte) {
	s.mu.Lock()
	s.cover = b
	s.mu.Unlock()
}

func (s *fakeServer) setFailCover(v bool) { s.failCover.Store(v) }

// queueCoverResponse arms the next cover request to block until released;
// the released value decides ok vs an HTTP 500 failure.
func (s *fakeServer) queueCoverResponse() chan bool {
	ch := make(chan bool)
	s.mu.Lock()
	s.coverGate = ch
	s.mu.Unlock()
	return ch
}

// lastCoverQueryOf returns the query of the most recent cover request.
func (s *fakeServer) lastCoverQueryOf() url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCoverQuery
}

// queueLibraryResponse arms the next library scan to block until released
// with the songs it should return.
func (s *fakeServer) queueLibraryResponse() chan []navidrome.Track {
	ch := make(chan []navidrome.Track)
	s.mu.Lock()
	s.libraryGate = ch
	s.mu.Unlock()
	return ch
}

// queueEditResponse arms the next rating/star/unstar request to block
// until released; the released value decides ok vs an HTTP 500 failure.
func (s *fakeServer) queueEditResponse() chan bool {
	ch := make(chan bool)
	s.mu.Lock()
	s.editGate = ch
	s.mu.Unlock()
	return ch
}

func (s *fakeServer) editLogCopy() []editRec {
	s.editMu.Lock()
	defer s.editMu.Unlock()
	return append([]editRec(nil), s.editLog...)
}

func (s *fakeServer) setFailRating(v bool) { s.failRating.Store(v) }

func (s *fakeServer) setFailStar(v bool) { s.failStar.Store(v) }

// queueSearchResponse arms the next search3 request to block until released
// through the returned channel; the released value is the result set (nil
// = an HTTP 500 failure).
func (s *fakeServer) queueSearchResponse() chan []navidrome.Track {
	ch := make(chan []navidrome.Track)
	s.mu.Lock()
	s.searchGate = ch
	s.mu.Unlock()
	return ch
}

// searchLogCopy returns the queries seen so far, in arrival order.
func (s *fakeServer) searchLogCopy() []string {
	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	return append([]string(nil), s.searchLog...)
}

// handleEdit records and answers one rating/star/unstar request. The
// client posts these edits: every parameter — token auth included — is
// form-encoded in the body and the URL query stays empty, exactly like
// scrobbles. Requests that violate the contract are counted in
// badEditReqs (their id may be blank), never silently accepted.
func (s *fakeServer) handleEdit(w http.ResponseWriter, r *http.Request, kind string) {
	if err := r.ParseForm(); err != nil {
		s.badEditReqs.Add(1)
	}
	form := r.PostForm
	if r.Method != http.MethodPost ||
		len(r.URL.Query()) != 0 ||
		form.Get("u") == "" ||
		form.Get("t") == "" ||
		form.Get("s") == "" ||
		form.Get("v") == "" ||
		form.Get("c") == "" ||
		form.Get("f") != "json" {
		s.badEditReqs.Add(1)
	}
	rating, _ := strconv.Atoi(form.Get("rating"))
	rec := editRec{kind: kind, id: form.Get("id"), rating: rating}
	s.mu.Lock()
	gate := s.editGate
	s.editGate = nil // single-shot
	s.mu.Unlock()
	s.editMu.Lock()
	s.editLog = append(s.editLog, rec)
	s.editMu.Unlock()
	switch kind {
	case "rating":
		s.ratingRequests.Add(1)
	default:
		s.starRequests.Add(1)
	}
	ok := true
	if gate != nil {
		ok = <-gate
	}
	switch {
	case !ok, kind == "rating" && s.failRating.Load(), kind != "rating" && s.failStar.Load():
		w.WriteHeader(http.StatusInternalServerError)
	default:
		s.writeSubsonic(w, map[string]any{"status": "ok"})
	}
}

func (s *fakeServer) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/rest/ping":
		s.handlePing(w, r)

	case "/rest/getPlaylists":
		s.handlePlaylists(w)

	case "/rest/scrobble":
		s.handleScrobble(w, r)

	case "/rest/getCoverArt":
		s.handleCoverArt(w, r)

	case "/rest/setRating":
		s.handleEdit(w, r, "rating")

	case "/rest/star":
		s.handleEdit(w, r, "star")

	case "/rest/unstar":
		s.handleEdit(w, r, "unstar")

	case "/rest/search3":
		if r.URL.Query().Get("query") == "" {
			s.handleLibrary(w)
			return
		}
		s.handleSearch(w, r)

	case "/rest/getPlaylist":
		s.handlePlaylist(w, r)

	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// handleLibrary answers the mix's library scan (a search with no query).
func (s *fakeServer) handleLibrary(w http.ResponseWriter) {
	s.libraryRequests.Add(1)
	if s.failLibrary.Load() {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	s.mu.Lock()
	songs, gate := s.librarySongs, s.libraryGate
	s.libraryGate = nil // single-shot
	s.mu.Unlock()
	if gate != nil {
		songs = <-gate
	}
	s.writeSubsonic(w, map[string]any{
		"status":        "ok",
		"searchResult3": map[string]any{"song": songs},
	})
}

func (s *fakeServer) handlePing(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	gate := s.pingGate
	s.pingGate = nil // single-shot
	s.mu.Unlock()
	// Counted after taking a gate slot, so a test waiting on the
	// counter knows the request is parked on its release channel.
	s.pingReqs.Add(1)
	ok := s.authOK(r)
	if gate != nil {
		ok = <-gate
	}
	if !ok {
		s.writeSubsonic(
			w,
			map[string]any{
				"status": "failed",
				"error":  map[string]any{"code": 40, "message": "wrong credentials"},
			},
		)
		return
	}
	s.writeSubsonic(w, map[string]any{"status": "ok"})
}

func (s *fakeServer) handlePlaylists(w http.ResponseWriter) {
	s.mu.Lock()
	gate := s.playlistGate
	pls := s.playlists
	s.mu.Unlock()
	var deliver chan []navidrome.Playlist
	if gate != nil {
		// Take a delivery slot if one is left; otherwise the gate is
		// drained and this request is served live.
		select {
		case deliver = <-gate:
		default:
			s.mu.Lock()
			if s.playlistGate == gate {
				s.playlistGate = nil
			}
			s.mu.Unlock()
		}
	}
	// Counted only after taking a slot, so a test waiting on the
	// counter knows the request is parked on its release channel.
	s.plRequests.Add(1)
	if deliver != nil {
		pls = <-deliver
	}
	s.writeSubsonic(
		w,
		map[string]any{
			"status":    "ok",
			"playlists": map[string]any{"playlist": pls},
		},
	)
}

func (s *fakeServer) submissionTimes() []string {
	s.scrMu.Lock()
	defer s.scrMu.Unlock()
	return slices.Clone(s.subTimes)
}

func (s *fakeServer) handleScrobble(w http.ResponseWriter, r *http.Request) {
	// gmusic posts scrobbles: every parameter — token auth included —
	// is form-encoded in the body and the URL query stays empty.
	if err := r.ParseForm(); err != nil {
		s.badScrobbleReqs.Add(1)
	}
	body := r.PostForm
	if r.Method != http.MethodPost ||
		len(r.URL.Query()) != 0 ||
		body.Get("u") == "" ||
		body.Get("t") == "" ||
		body.Get("s") == "" ||
		body.Get("v") == "" ||
		body.Get("c") == "" ||
		body.Get("f") != "json" {
		s.badScrobbleReqs.Add(1)
	}
	rec := scrobbleRec{id: body.Get("id"), submission: body.Get("submission") == "true"}
	s.mu.Lock()
	gate := s.scrobbleGate
	s.scrobbleGate = nil // single-shot
	s.mu.Unlock()
	// Counted and logged after taking a gate slot, so a test waiting on
	// the counters knows the request is parked on its release channel.
	if rec.submission {
		s.subRequests.Add(1)
	} else {
		s.npRequests.Add(1)
	}
	s.scrMu.Lock()
	s.scrLog = append(s.scrLog, rec)
	if rec.submission {
		s.subTimes = append(s.subTimes, body.Get("time"))
	}
	s.scrMu.Unlock()
	ok := true
	if gate != nil {
		ok = <-gate
	}
	switch {
	case !ok:
		w.WriteHeader(http.StatusInternalServerError)
	case rec.submission && s.failSubmission.Load():
		w.WriteHeader(http.StatusInternalServerError)
	case !rec.submission && s.failNowPlaying.Load():
		w.WriteHeader(http.StatusInternalServerError)
	default:
		s.writeSubsonic(w, map[string]any{"status": "ok"})
	}
}

func (s *fakeServer) handleCoverArt(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	gate := s.coverGate
	s.coverGate = nil // single-shot
	cover := s.cover
	s.lastCoverQuery = r.URL.Query()
	s.mu.Unlock()
	s.coverRequests.Add(1)
	ok := true
	if gate != nil {
		ok = <-gate
	}
	switch {
	case !ok || s.failCover.Load():
		w.WriteHeader(http.StatusInternalServerError)
	default:
		w.Header().Set("Content-Type", "image/png")
		w.Write(cover)
	}
}

func (s *fakeServer) handleSearch(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	gate := s.searchGate
	s.searchGate = nil // single-shot
	s.mu.Unlock()
	// Counted and logged after taking a gate slot, so a test waiting on
	// the counter knows the request is parked on its release channel.
	s.searchRequests.Add(1)
	s.searchMu.Lock()
	s.searchLog = append(s.searchLog, r.URL.Query().Get("query"))
	s.searchMu.Unlock()
	if gate != nil {
		s.writeSubsonic(
			w,
			map[string]any{
				"status":        "ok",
				"searchResult3": map[string]any{"song": <-gate},
			},
		)
		return
	}
	s.writeSubsonic(
		w,
		map[string]any{
			"status": "ok",
			"searchResult3": map[string]any{
				"song": []navidrome.Track{},
			},
		},
	)
}

func (s *fakeServer) handlePlaylist(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	s.mu.Lock()
	gate, fail, tracks := s.trackGate, s.failTracks[id], s.tracks[id]
	s.trackGate = nil // single-shot
	s.mu.Unlock()
	s.trRequests.Add(1) // after the (possible) gate take, see getPlaylists
	var resp tracksResp
	switch {
	case gate != nil:
		resp = <-gate
	case fail:
		resp = tracksResp{fail: true}
	default:
		resp = tracksResp{tracks: tracks}
	}
	if resp.fail {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	s.writeSubsonic(
		w,
		map[string]any{
			"status":   "ok",
			"playlist": map[string]any{"entry": resp.tracks},
		},
	)
}

// authOK verifies the Subsonic token scheme against the server's password,
// so a reconnect to a different account is genuinely a different account.
func (s *fakeServer) authOK(r *http.Request) bool {
	s.mu.Lock()
	pw := s.password
	s.mu.Unlock()
	if pw == "" {
		return true
	}
	sum := md5.Sum([]byte(pw + r.URL.Query().Get("s")))
	return r.URL.Query().Get("u") != "" && r.URL.Query().Get("t") == hex.EncodeToString(sum[:])
}

func (s *fakeServer) writeSubsonic(w http.ResponseWriter, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{"subsonic-response": payload}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func playlistIDs(pls []navidrome.Playlist) []string {
	ids := make([]string, len(pls))
	for i, p := range pls {
		ids[i] = p.ID
	}
	return ids
}

func trackIDs(ts []navidrome.Track) []string {
	ids := make([]string, len(ts))
	for i, tr := range ts {
		ids[i] = tr.ID
	}
	return ids
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// stateOf runs fn over the UI state under the mutex.
func stateOf(a *App, fn func(s *state) bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return fn(&a.st)
}

func TestConnectPersistsCredentialsAndLoadsLibrary(t *testing.T) {
	s := startFakeServer(t)
	s.setPassword("pw-alice")
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha", SongCount: 2},
			{ID: "b", Name: "Beta"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
				{ID: "t2", Title: "Two"},
			},
		},
	)

	a := newTestAppWithState(t, config.Config{}, config.State{Volume: 55}, testStore(t))
	a.connect(s.URL(), "alice", "pw-alice")

	waitFor(
		t,
		"online with library loaded",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.conn == connOnline &&
						s.gen == 1 &&
						equalStrings(playlistIDs(s.playlists), []string{"a", "b"}) &&
						s.selected == 0 &&
						s.selectedID == "a" &&
						equalStrings(trackIDs(s.tracks), []string{"t1", "t2"}) &&
						s.tracksPlaylist == "Alpha" &&
						!s.tracksLoading &&
						!s.playlistsLoading
				},
			)
		},
	)

	cfg, err := a.cfgStore.Load()
	require.NoError(t, err)
	assert.Equal(t, s.URL(), cfg.ServerURL, "persisted server URL")
	assert.Equal(t, "alice", cfg.Username, "persisted username")
	assert.Equal(t, "pw-alice", cfg.Password, "persisted password")
	st, err := a.cfgStore.LoadState()
	require.NoError(t, err)
	assert.InDelta(t, 55.0, st.Volume, 1e-9, "persisted volume")
}

func TestConnectBadCredentialsShowsFormError(t *testing.T) {
	s := startFakeServer(t)
	s.setPassword("pw-alice")

	a := newTestApp(t, config.Config{})
	a.connect(s.URL(), "alice", "totally-wrong")

	waitFor(
		t,
		"form error for bad credentials",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.conn == connForm &&
						s.formErr != "" &&
						strings.Contains(s.formErr, "wrong username or password")
				},
			)
		},
	)
	assert.False(
		t,
		stateOf(a, func(s *state) bool { return s.client != nil || s.gen != 0 }),
		"failed connect must not install a client or bump the generation",
	)
}

func TestReconnectResetsSessionAndStreamURLCache(t *testing.T) {
	s1 := startFakeServer(t)
	s1.setPassword("pw-alice")
	s1.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
			},
		},
	)
	s2 := startFakeServer(t)
	s2.setPassword("pw-bob")
	s2.setLibrary(
		[]navidrome.Playlist{
			{ID: "c9", Name: "Gamma"},
		},
		map[string][]navidrome.Track{
			"c9": {
				{ID: "t9", Title: "Nine"},
			},
		},
	)

	a := newTestApp(t, config.Config{})
	a.connect(s1.URL(), "alice", "pw-alice")
	waitFor(
		t,
		"first session loaded",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.gen == 1 && equalStrings(trackIDs(s.tracks), []string{"t1"})
				},
			)
		},
	)

	// Seed the cache the way a play would have — for the new session's
	// track id, so a surviving entry would silently hand back a URL
	// authenticated against the old server/account.
	a.mu.Lock()
	a.urlCache["t9"] = "https://old.example.com/rest/stream?u=alice&t=stale&s=salt"
	a.mu.Unlock()

	a.connect(s2.URL(), "bob", "pw-bob")
	waitFor(
		t,
		"second session with reset state",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.gen == 2 &&
						equalStrings(playlistIDs(s.playlists), []string{"c9"}) &&
						s.selected == 0 &&
						s.selectedID == "c9" &&
						equalStrings(trackIDs(s.tracks), []string{"t9"}) &&
						s.tracksPlaylist == "Gamma" &&
						len(a.urlCache) == 0
				},
			)
		},
	)

	// Resolving now must produce URLs from the NEW server/account, not
	// the stale cached one.
	a.mu.Lock()
	q, err := a.resolveQueueLocked(a.st.client, a.st.tracks)
	a.mu.Unlock()
	require.NoError(t, err)
	require.Len(t, q, 1)
	url := q[0].URL
	assert.True(t, strings.HasPrefix(url, s2.URL()), "stream URL = %s, want new server %s", url, s2.URL())
	assert.Contains(t, url, "u=bob", "stream URL wants username bob")
	assert.NotContains(t, url, "old.example.com", "stream URL wants stale cache entry gone")

	cfg, err := a.cfgStore.Load()
	require.NoError(t, err)
	assert.Equal(t, "bob", cfg.Username, "persisted username")
	assert.Equal(t, s2.URL(), cfg.ServerURL, "persisted server URL")
	assert.Equal(t, "pw-bob", cfg.Password, "persisted password")
}

func TestRefreshKeepsSelectionByIDAndRefetchesTracks(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
			{ID: "b", Name: "Beta"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
				{ID: "t2", Title: "Two"},
			},
		},
	)

	a := newTestApp(t, config.Config{})
	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"initial selection",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.selectedID == "a" && equalStrings(trackIDs(s.tracks), []string{"t1", "t2"})
				},
			)
		},
	)

	// Same-length reorder at both levels: the sidebar flips to [Beta,
	// Alpha] and Alpha's tracks are reversed. A refresh that tracked the
	// selection by index or skipped refetching fails this.
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "b", Name: "Beta"},
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t2", Title: "Two"},
				{ID: "t1", Title: "One"},
			},
		},
	)
	a.fetchPlaylists()

	waitFor(
		t,
		"selection re-anchored by ID with refetched tracks",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.selected == 1 &&
						s.selectedID == "a" &&
						s.tracksPlaylist == "Alpha" &&
						equalStrings(trackIDs(s.tracks), []string{"t2", "t1"})
				},
			)
		},
	)
}

func TestStalePlaylistFetchIsDropped(t *testing.T) {
	s := startFakeServer(t)
	old := []navidrome.Playlist{
		{ID: "a", Name: "Old"},
	}
	s.setLibrary(old, nil)

	a := newTestApp(t, config.Config{})
	a.connect(s.URL(), "alice", "")
	// plRequests==1 pins connect's own fetch: the wait cannot pass in the
	// window where the session is online but its fetch is still in flight
	// (or not yet issued), which would swallow the test's gated requests.
	waitFor(
		t,
		"connected",
		func() bool {
			return s.plRequests.Load() == 1 &&
				stateOf(a, func(s *state) bool { return s.conn == connOnline && !s.playlistsLoading })
		},
	)

	// Two refreshes, parked one at a time so each release channel is
	// known to belong to a specific request (HTTP arrival order between
	// concurrent requests is not guaranteed). Hold both responses, then
	// let the OLDER one finish last: the stored library must remain the
	// newest response.
	d := s.queuePlaylistResponses(2)
	fresh := []navidrome.Playlist{
		{ID: "a", Name: "Old"},
		{ID: "b", Name: "New"},
	}
	a.fetchPlaylists()
	waitFor(t, "first refresh parked", func() bool { return s.plRequests.Load() == 2 })
	a.fetchPlaylists()
	waitFor(t, "second refresh parked", func() bool { return s.plRequests.Load() == 3 })
	d[1] <- fresh // newest response lands first
	waitFor(
		t,
		"newest fetch stored",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return equalStrings(playlistIDs(s.playlists), []string{"a", "b"}) && !s.playlistsLoading
				},
			)
		},
	)
	d[0] <- old // stale response lands last
	time.Sleep(50 * time.Millisecond)

	assert.True(
		t,
		stateOf(
			a,
			func(s *state) bool {
				return equalStrings(playlistIDs(s.playlists), []string{"a", "b"}) &&
					s.playlistsErr == "" &&
					!s.playlistsLoading
			},
		),
		"stale fetch overwrote the newer one",
	)
}

func TestSelectingPlaylistDropsStaleTracks(t *testing.T) {
	s := startFakeServer(t)
	s.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
			{ID: "b", Name: "Beta"},
			{ID: "c", Name: "Gamma"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
			},
			"c": {
				{ID: "t3", Title: "Three"},
			},
		},
	)

	a := newTestApp(t, config.Config{})
	a.connect(s.URL(), "alice", "")
	waitFor(
		t,
		"alpha loaded",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.selectedID == "a" && equalStrings(trackIDs(s.tracks), []string{"t1"})
				},
			)
		},
	)

	// Select Beta; its fetch is held open. Wait until it is parked, so
	// the later Gamma request cannot steal the gate slot. The old rows
	// must vanish synchronously — nothing stale may remain visible or
	// playable while the new list loads.
	held := s.queueTrackResponse()
	a.selectPlaylist(1)
	waitFor(t, "beta fetch parked", func() bool { return s.trRequests.Load() == 2 })
	require.True(
		t,
		stateOf(
			a,
			func(s *state) bool {
				return s.selected == 1 &&
					s.selectedID == "b" &&
					len(s.tracks) == 0 &&
					s.tracksPlaylist == "" &&
					s.tracksLoading
			},
		),
		"selecting a playlist did not clear the previous tracks synchronously",
	)

	// Select Gamma while Beta is still loading; Gamma's tracks win, and
	// Beta's late response must be dropped wholesale.
	a.selectPlaylist(2)
	waitFor(
		t,
		"gamma loaded",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.selectedID == "c" && equalStrings(trackIDs(s.tracks), []string{"t3"})
				},
			)
		},
	)
	held <- tracksResp{
		tracks: []navidrome.Track{
			{ID: "t2", Title: "Two"},
		},
	}
	time.Sleep(30 * time.Millisecond)
	assert.True(
		t,
		stateOf(
			a,
			func(s *state) bool {
				return equalStrings(trackIDs(s.tracks), []string{"t3"}) && s.tracksErr == ""
			},
		),
		"late response for Beta was not dropped",
	)

	// A failing load leaves no stale rows behind either.
	s.failTrack("c")
	a.selectPlaylist(2)
	waitFor(
		t,
		"failed load surfaces without stale rows",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.selected == 2 &&
						s.tracksErr != "" &&
						len(s.tracks) == 0 &&
						s.tracksPlaylist == "" &&
						!s.tracksLoading
				},
			)
		},
	)
}

func TestFailedReconnectKeepsSessionAndAllowsCancel(t *testing.T) {
	s1 := startFakeServer(t)
	s1.setPassword("pw-alice")
	s1.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
			},
		},
	)
	s2 := startFakeServer(t)
	s2.setPassword("pw-bob") // alice's credentials are wrong here

	a := newTestApp(t, config.Config{})
	a.connect(s1.URL(), "alice", "pw-alice")
	waitFor(
		t,
		"first session loaded",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.conn == connOnline && s.gen == 1 && equalStrings(playlistIDs(s.playlists), []string{"a"})
				},
			)
		},
	)
	a.mu.Lock()
	a.urlCache["t1"] = "keep-me"
	a.settingsOpen = true
	a.mu.Unlock()

	// A reconnect whose Ping is rejected must leave the old session
	// wholly intact, with the error only on the still-open settings form.
	a.connect(s2.URL(), "alice", "pw-alice")
	waitFor(
		t,
		"reconnect failed with session preserved",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return !s.connecting &&
						s.formErr != "" &&
						s.conn == connOnline &&
						s.gen == 1 &&
						s.client != nil &&
						a.settingsOpen &&
						s.creds.ServerURL == s1.URL() &&
						s.creds.Username == "alice" &&
						s.creds.Password == "pw-alice" &&
						equalStrings(playlistIDs(s.playlists), []string{"a"}) &&
						a.urlCache["t1"] == "keep-me"
				},
			)
		},
	)

	// A validation failure while online must equally leave the session
	// alone: no attempt starts and the form error is the only change.
	a.connect("", "alice", "pw-alice")
	waitFor(
		t,
		"validation error shown",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.formErr != "" && !s.connecting && s.conn == connOnline && s.gen == 1 && s.client != nil
				},
			)
		},
	)

	// Cancel returns to the working browser; nothing of the old session
	// was disturbed.
	a.closeSettings()
	a.snapshotState()
	assert.False(t, a.showForm(), "after cancel the browser should be shown, not the form")
	assert.True(
		t,
		stateOf(
			a,
			func(s *state) bool {
				return s.conn == connOnline &&
					s.gen == 1 &&
					!a.settingsOpen &&
					s.client != nil &&
					s.formErr == "" &&
					s.creds.ServerURL == s1.URL() &&
					s.creds.Username == "alice" &&
					equalStrings(playlistIDs(s.playlists), []string{"a"})
			},
		),
		"cancel disturbed the preserved session",
	)
}

func TestCancelReconnectDropsLateResponse(t *testing.T) {
	s1 := startFakeServer(t)
	s1.setPassword("pw-alice")
	s1.setLibrary(
		[]navidrome.Playlist{
			{ID: "a", Name: "Alpha"},
		},
		map[string][]navidrome.Track{
			"a": {
				{ID: "t1", Title: "One"},
			},
		},
	)
	s2 := startFakeServer(t)
	s2.setPassword("pw-bob")
	s2.setLibrary(
		[]navidrome.Playlist{
			{ID: "c9", Name: "Gamma"},
		},
		map[string][]navidrome.Track{
			"c9": {
				{ID: "t9", Title: "Nine"},
			},
		},
	)

	a := newTestApp(t, config.Config{})
	a.connect(s1.URL(), "alice", "pw-alice")
	waitFor(
		t,
		"first session loaded",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.conn == connOnline && s.gen == 1 && equalStrings(playlistIDs(s.playlists), []string{"a"})
				},
			)
		},
	)
	a.mu.Lock()
	a.urlCache["t1"] = "keep-me"
	a.settingsOpen = true
	a.mu.Unlock()

	// Park a reconnect to s2 mid-Ping, then cancel it while in flight.
	held := s2.queuePingResponse()
	a.connect(s2.URL(), "bob", "pw-bob")
	waitFor(
		t,
		"reconnect ping parked",
		func() bool {
			return s2.pingReqs.Load() == 1 && stateOf(a, func(s *state) bool { return s.connecting })
		},
	)
	a.closeSettings()
	require.True(
		t,
		stateOf(
			a,
			func(s *state) bool {
				return !s.connecting &&
					!a.settingsOpen &&
					s.conn == connOnline &&
					s.gen == 1 &&
					s.creds.Username == "alice" &&
					equalStrings(playlistIDs(s.playlists), []string{"a"})
			},
		),
		"cancel did not restore the previous session immediately",
	)

	// The parked Ping then succeeds: it must change nothing.
	held <- true
	time.Sleep(50 * time.Millisecond)
	assert.True(
		t,
		stateOf(
			a,
			func(s *state) bool {
				return s.conn == connOnline &&
					s.gen == 1 &&
					!s.connecting &&
					!a.settingsOpen &&
					s.formErr == "" &&
					s.client != nil &&
					s.creds.ServerURL == s1.URL() &&
					s.creds.Username == "alice" &&
					s.creds.Password == "pw-alice" &&
					equalStrings(playlistIDs(s.playlists), []string{"a"}) &&
					a.urlCache["t1"] == "keep-me"
			},
		),
		"late Ping after cancel replaced the session",
	)

	// The config file still holds the untouched first-session credentials.
	cfg, err := a.cfgStore.Load()
	require.NoError(t, err)
	assert.Equal(t, s1.URL(), cfg.ServerURL, "persisted server URL must be the untouched first session")
	assert.Equal(t, "alice", cfg.Username, "persisted username must be the untouched first session")
	assert.Equal(t, "pw-alice", cfg.Password, "persisted password must be the untouched first session")

	// A reconnect that is allowed to finish still resets the session and
	// closes the form.
	a.mu.Lock()
	a.settingsOpen = true
	a.mu.Unlock()
	a.connect(s2.URL(), "bob", "pw-bob")
	waitFor(
		t,
		"successful reconnect through settings",
		func() bool {
			return stateOf(
				a,
				func(s *state) bool {
					return s.conn == connOnline &&
						s.gen == 2 &&
						!s.connecting &&
						!a.settingsOpen &&
						s.formErr == "" &&
						equalStrings(playlistIDs(s.playlists), []string{"c9"}) &&
						s.selectedID == "c9" &&
						len(a.urlCache) == 0
				},
			)
		},
	)
	cfg, err = a.cfgStore.Load()
	require.NoError(t, err)
	assert.Equal(t, "bob", cfg.Username, "persisted username after the committed reconnect")
	assert.Equal(t, "pw-bob", cfg.Password, "persisted password after the committed reconnect")
}
