package mix

import (
	"time"

	"chameth.com/gmusic/internal/navidrome"
)

// cooldown is how long after playing a track becomes pickable again.
const cooldown = 6 * time.Hour

// Weights multiply a track's chance of being picked: 1 is neutral, 0 excludes.
// Within each group only the first matching weight applies.
type Weights struct {
	Starred float64    `json:"starred"`
	Rated   [5]float64 `json:"rated"` // Rated[0] is one star

	NeverPlayed      float64 `json:"never_played"`
	RarelyPlayed     float64 `json:"rarely_played"`     // at most half the library average
	FrequentlyPlayed float64 `json:"frequently_played"` // at least double the library average

	SameAlbum  float64 `json:"same_album"`
	SameArtist float64 `json:"same_artist"`
	SameGenre  float64 `json:"same_genre"`

	EarlyTrack    float64 `json:"early_track"`    // album positions 1-3
	MiddleTrack   float64 `json:"middle_track"`   // album positions 4-6
	LateTrack     float64 `json:"late_track"`     // album positions 7-10
	ExtendedTrack float64 `json:"extended_track"` // album positions 11+
}

// DefaultWeights returns the weights a new user starts from.
func DefaultWeights() Weights {
	return Weights{
		Starred:          10,
		Rated:            [5]float64{0, 0.1, 1, 3, 7},
		NeverPlayed:      5,
		RarelyPlayed:     3,
		FrequentlyPlayed: 0.8,
		SameAlbum:        10,
		SameArtist:       7.5,
		SameGenre:        5,
		EarlyTrack:       10,
		MiddleTrack:      5,
		LateTrack:        1,
		ExtendedTrack:    0.75,
	}
}

// Generator picks tracks from one library snapshot. It is not safe for
// concurrent use.
type Generator struct {
	songs        []navidrome.Track
	byID         map[string]int
	averagePlays float64
	played       map[string]time.Time
	random       func() float64
	now          func() time.Time
	scratch      []float64
}

// NewGenerator creates a generator with an empty library. random returns
// values in [0, 1).
func NewGenerator(random func() float64, now func() time.Time) *Generator {
	return &Generator{played: make(map[string]time.Time), random: random, now: now}
}

// Generate picks up to n tracks. The first follows the track seedID, and each
// later one follows the pick before it. Tracks in exclude and tracks on
// cooldown are avoided, unless that leaves nothing to pick from: a library
// shorter than the cooldown repeats rather than ending the mix. Fewer than n
// tracks come back only when the weights exclude the whole library.
func (g *Generator) Generate(w Weights, seedID string, exclude []string, n int) []navidrome.Track {
	excluded := make(map[string]bool, len(exclude)+n)
	for _, id := range exclude {
		excluded[id] = true
	}
	picks := make([]navidrome.Track, 0, n)
	for range n {
		pick, ok := g.pick(w, seedID, excluded)
		if !ok {
			break
		}
		picks = append(picks, pick)
		excluded[pick.ID] = true
		seedID = pick.ID
	}
	return picks
}

// SetLibrary replaces the library snapshot. The cooldown history is kept, and
// any later play the server reports is merged into it.
func (g *Generator) SetLibrary(songs []navidrome.Track) {
	g.songs = songs
	g.byID = make(map[string]int, len(songs))
	total := int64(0)
	now := g.now()
	for i, s := range songs {
		g.byID[s.ID] = i
		total += s.PlayCount
		g.seedCooldown(s, now)
	}
	g.averagePlays = 0
	if len(songs) > 0 {
		g.averagePlays = float64(total) / float64(len(songs))
	}
	g.scratch = make([]float64, len(songs))
}

// Size returns the number of tracks in the library snapshot.
func (g *Generator) Size() int { return len(g.songs) }

// MarkPlayed starts the track's cooldown.
func (g *Generator) MarkPlayed(id string) {
	g.played[id] = g.now()
}

// UpdateTrack replaces a track's metadata in the snapshot, so rating edits
// count straight away rather than at the next library refresh.
func (g *Generator) UpdateTrack(t navidrome.Track) {
	if i, ok := g.byID[t.ID]; ok {
		g.songs[i] = t
	}
}

func (g *Generator) pick(w Weights, seedID string, excluded map[string]bool) (navidrome.Track, bool) {
	var seed *navidrome.Track
	if i, ok := g.byID[seedID]; ok {
		seed = &g.songs[i]
	}
	now := g.now()
	total := 0.0
	for i := range g.songs {
		s := &g.songs[i]
		g.scratch[i] = 0
		if !excluded[s.ID] && !g.cooling(s.ID, now) {
			g.scratch[i] = trackWeight(w, g.averagePlays, seed, s)
			total += g.scratch[i]
		}
	}
	if total == 0 {
		for i := range g.songs {
			g.scratch[i] = trackWeight(w, g.averagePlays, seed, &g.songs[i])
			total += g.scratch[i]
		}
	}
	if total == 0 {
		return navidrome.Track{}, false
	}
	remaining := g.random() * total
	last := -1
	for i, weight := range g.scratch {
		if weight == 0 {
			continue
		}
		last = i
		remaining -= weight
		if remaining < 0 {
			break
		}
	}
	return g.songs[last], true
}

func (g *Generator) cooling(id string, now time.Time) bool {
	at, ok := g.played[id]
	return ok && now.Sub(at) < cooldown
}

// seedCooldown ignores a future time: kept, it would cool the track until long
// after that time arrives, and would outrank later local marks.
func (g *Generator) seedCooldown(s navidrome.Track, now time.Time) {
	at := s.Played.Time
	if at.After(now) || now.Sub(at) >= cooldown {
		return
	}
	if at.After(g.played[s.ID]) {
		g.played[s.ID] = at
	}
}

func trackWeight(w Weights, averagePlays float64, seed, s *navidrome.Track) float64 {
	return ratingWeight(w, s) * frequencyWeight(w, averagePlays, s) * followerWeight(w, seed, s) * positionWeight(w, s)
}

func ratingWeight(w Weights, s *navidrome.Track) float64 {
	switch {
	case s.IsStarred():
		return w.Starred
	case s.Rating >= 1 && s.Rating <= len(w.Rated):
		return w.Rated[s.Rating-1]
	default:
		return 1
	}
}

func frequencyWeight(w Weights, averagePlays float64, s *navidrome.Track) float64 {
	plays := float64(s.PlayCount)
	switch {
	case s.PlayCount == 0:
		return w.NeverPlayed
	case plays >= 2*averagePlays:
		return w.FrequentlyPlayed
	case plays <= 0.5*averagePlays:
		return w.RarelyPlayed
	default:
		return 1
	}
}

func followerWeight(w Weights, seed, s *navidrome.Track) float64 {
	switch {
	case seed == nil:
		return 1
	case seed.AlbumID != "" && seed.AlbumID == s.AlbumID:
		return w.SameAlbum
	case seed.ArtistID != "" && seed.ArtistID == s.ArtistID:
		return w.SameArtist
	case seed.Genre != "" && seed.Genre == s.Genre:
		return w.SameGenre
	default:
		return 1
	}
}

func positionWeight(w Weights, s *navidrome.Track) float64 {
	switch {
	case s.TrackNum <= 0:
		return 1
	case s.TrackNum <= 3:
		return w.EarlyTrack
	case s.TrackNum <= 6:
		return w.MiddleTrack
	case s.TrackNum <= 10:
		return w.LateTrack
	default:
		return w.ExtendedTrack
	}
}
