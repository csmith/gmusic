package mix

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/navidrome"
)

// neutral makes every factor 1 so a test can vary only the weight it exercises.
func neutral() Weights {
	return Weights{
		Starred: 1, Rated: [5]float64{1, 1, 1, 1, 1},
		NeverPlayed: 1, RarelyPlayed: 1, FrequentlyPlayed: 1,
		SameAlbum: 1, SameArtist: 1, SameGenre: 1,
		EarlyTrack: 1, MiddleTrack: 1, LateTrack: 1, ExtendedTrack: 1,
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newGen(random float64, songs ...navidrome.Track) (*Generator, *clock) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	g := NewGenerator(func() float64 { return random }, c.now)
	g.SetLibrary(songs)
	return g, c
}

func ids(tracks []navidrome.Track) []string {
	out := make([]string, len(tracks))
	for i, t := range tracks {
		out[i] = t.ID
	}
	return out
}

func TestTrackWeightFactors(t *testing.T) {
	w := Weights{
		Starred: 2, Rated: [5]float64{3, 5, 7, 11, 13},
		NeverPlayed: 17, RarelyPlayed: 19, FrequentlyPlayed: 23,
		SameAlbum: 29, SameArtist: 31, SameGenre: 37,
		EarlyTrack: 41, MiddleTrack: 43, LateTrack: 47, ExtendedTrack: 53,
	}
	seed := &navidrome.Track{AlbumID: "al", ArtistID: "ar", Genre: "g"}

	tests := []struct {
		name string
		got  float64
		want float64
	}{
		{"star beats rating", ratingWeight(w, &navidrome.Track{Starred: "x", Rating: 1}), 2},
		{"one star", ratingWeight(w, &navidrome.Track{Rating: 1}), 3},
		{"five stars", ratingWeight(w, &navidrome.Track{Rating: 5}), 13},
		{"unrated is neutral", ratingWeight(w, &navidrome.Track{}), 1},
		{"never played", frequencyWeight(w, 10, &navidrome.Track{}), 17},
		{"half the average", frequencyWeight(w, 10, &navidrome.Track{PlayCount: 5}), 19},
		{"double the average", frequencyWeight(w, 10, &navidrome.Track{PlayCount: 20}), 23},
		{"about average", frequencyWeight(w, 10, &navidrome.Track{PlayCount: 10}), 1},
		{"no seed", followerWeight(w, nil, &navidrome.Track{AlbumID: "al"}), 1},
		{"album beats artist", followerWeight(w, seed, &navidrome.Track{AlbumID: "al", ArtistID: "ar"}), 29},
		{"artist beats genre", followerWeight(w, seed, &navidrome.Track{ArtistID: "ar", Genre: "g"}), 31},
		{"same genre", followerWeight(w, seed, &navidrome.Track{Genre: "g"}), 37},
		{"unrelated", followerWeight(w, seed, &navidrome.Track{}), 1},
		{"blank fields never match", followerWeight(w, &navidrome.Track{}, &navidrome.Track{}), 1},
		{"unknown position", positionWeight(w, &navidrome.Track{}), 1},
		{"position 3", positionWeight(w, &navidrome.Track{TrackNum: 3}), 41},
		{"position 6", positionWeight(w, &navidrome.Track{TrackNum: 6}), 43},
		{"position 10", positionWeight(w, &navidrome.Track{TrackNum: 10}), 47},
		{"position 11", positionWeight(w, &navidrome.Track{TrackNum: 11}), 53},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { assert.InDelta(t, tt.want, tt.got, 1e-9) })
	}
}

func TestGenerateDrawIsProportionalToWeight(t *testing.T) {
	w := neutral()
	w.Rated[0], w.Rated[1] = 1, 3
	songs := []navidrome.Track{{ID: "low", Rating: 1}, {ID: "high", Rating: 2}}

	low, _ := newGen(0.2, songs...)
	assert.Equal(t, []string{"low"}, ids(low.Generate(w, "", nil, 1)))
	high, _ := newGen(0.3, songs...)
	assert.Equal(t, []string{"high"}, ids(high.Generate(w, "", nil, 1)))
}

func TestGenerateNeverPicksZeroWeightTrack(t *testing.T) {
	w := neutral()
	w.Rated[0] = 0
	g, _ := newGen(0, navidrome.Track{ID: "banned", Rating: 1}, navidrome.Track{ID: "fine"})
	assert.Equal(t, []string{"fine"}, ids(g.Generate(w, "", nil, 1)))
}

func TestGenerateFollowsSeedThenItsOwnPicks(t *testing.T) {
	w := neutral()
	w.SameArtist, w.SameGenre = 1000, 1000
	g, _ := newGen(
		0.5,
		navidrome.Track{ID: "seed", ArtistID: "a"},
		navidrome.Track{ID: "other", ArtistID: "b"},
		navidrome.Track{ID: "first", ArtistID: "a", Genre: "g"},
		navidrome.Track{ID: "second", ArtistID: "z", Genre: "g"},
	)
	got := g.Generate(w, "seed", []string{"seed"}, 2)
	assert.Equal(t, []string{"first", "second"}, ids(got))
}

func TestGenerateDoesNotRepeatWithinABatch(t *testing.T) {
	g, _ := newGen(0, navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"}, navidrome.Track{ID: "c"})
	assert.ElementsMatch(t, []string{"a", "b", "c"}, ids(g.Generate(neutral(), "", nil, 3)))
}

func TestCooldownExpires(t *testing.T) {
	g, c := newGen(0, navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"})
	g.MarkPlayed("a")
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 1)), "a is cooling")

	c.t = c.t.Add(cooldown)
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 1)), "a has cooled")
}

func TestSmallLibraryRepeatsRatherThanEnding(t *testing.T) {
	g, _ := newGen(0, navidrome.Track{ID: "only"})
	g.MarkPlayed("only")
	assert.Equal(t, []string{"only", "only"}, ids(g.Generate(neutral(), "", nil, 2)))
}

func TestGenerateStopsWhenWeightsExcludeEverything(t *testing.T) {
	w := neutral()
	w.NeverPlayed = 0
	g, _ := newGen(0.5, navidrome.Track{ID: "a"})
	assert.Empty(t, g.Generate(w, "", nil, 3))

	empty, _ := newGen(0.5)
	assert.Empty(t, empty.Generate(neutral(), "", nil, 3))
}

func TestUpdateTrackAffectsLaterPicks(t *testing.T) {
	w := neutral()
	w.Rated[0] = 0
	g, _ := newGen(0, navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"})
	g.UpdateTrack(navidrome.Track{ID: "a", Rating: 1})
	g.UpdateTrack(navidrome.Track{ID: "unknown"})
	assert.Equal(t, []string{"b"}, ids(g.Generate(w, "", nil, 1)))
	require.Equal(t, 2, g.Size())
}

func TestSetLibraryKeepsCooldownHistory(t *testing.T) {
	g, _ := newGen(0, navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"})
	g.MarkPlayed("a")
	g.SetLibrary([]navidrome.Track{{ID: "a"}, {ID: "b"}})
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 1)))
}

func playedAt(id string, at time.Time) navidrome.Track {
	return navidrome.Track{ID: id, Played: navidrome.Timestamp{Time: at}}
}

func TestServerPlayCoolsTrackUntilCooldownEnds(t *testing.T) {
	g, c := newGen(0)
	g.SetLibrary([]navidrome.Track{playedAt("a", c.t.Add(-time.Hour)), {ID: "b"}})
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 1)), "a is cooling")

	c.t = c.t.Add(cooldown - time.Hour)
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 1)), "cooled, measured from the play")
}

func TestOldServerPlayDoesNotCool(t *testing.T) {
	g, c := newGen(0)
	g.SetLibrary([]navidrome.Track{playedAt("a", c.t.Add(-cooldown)), {ID: "b"}})
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 1)))
}

func TestMissingServerPlayFallsBackToLocalMarks(t *testing.T) {
	g, _ := newGen(0)
	g.SetLibrary([]navidrome.Track{{ID: "a"}, {ID: "b"}})
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 1)), "nothing is cooling")

	g.MarkPlayed("a")
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 1)))
}

func TestOlderServerPlayKeepsLocalMark(t *testing.T) {
	g, c := newGen(0)
	g.SetLibrary([]navidrome.Track{{ID: "a"}, {ID: "b"}})
	g.MarkPlayed("a")
	markedAt := c.t

	c.t = c.t.Add(5 * time.Hour)
	g.SetLibrary([]navidrome.Track{playedAt("a", markedAt.Add(-30*time.Minute)), {ID: "b"}})

	c.t = markedAt.Add(cooldown - 15*time.Minute)
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 1)), "the server play has cooled, the mark has not")

	c.t = markedAt.Add(cooldown)
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 1)), "the mark ran its full length")
}

func TestNewerServerPlayExtendsLocalMark(t *testing.T) {
	g, c := newGen(0)
	g.SetLibrary([]navidrome.Track{{ID: "a"}, {ID: "b"}})
	g.MarkPlayed("a")

	c.t = c.t.Add(5 * time.Hour)
	g.SetLibrary([]navidrome.Track{playedAt("a", c.t), {ID: "b"}})

	c.t = c.t.Add(cooldown - time.Hour)
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 1)), "cools from the other client's play")
}

func TestFutureServerPlayIsIgnored(t *testing.T) {
	g, c := newGen(0)
	future := playedAt("a", c.t.AddDate(10, 0, 0))
	g.SetLibrary([]navidrome.Track{future, {ID: "b"}})
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 1)), "does not cool")

	g.MarkPlayed("a")
	markedAt := c.t
	c.t = c.t.Add(time.Hour)
	g.SetLibrary([]navidrome.Track{future, {ID: "b"}})
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 1)), "local mark survives")

	c.t = markedAt.Add(cooldown)
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 1)), "local mark still expires")
}

func TestSmallLibraryRelaxesServerCooldown(t *testing.T) {
	g, c := newGen(0)
	g.SetLibrary([]navidrome.Track{playedAt("only", c.t.Add(-time.Minute))})
	assert.Equal(t, []string{"only", "only"}, ids(g.Generate(neutral(), "", nil, 2)))
}
