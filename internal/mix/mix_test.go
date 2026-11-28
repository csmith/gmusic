package mix

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/navidrome"
)

// neutral makes every factor 1 so a test can vary only the weight it exercises.
func neutral() Weights {
	return Weights{
		Starred:          1,
		Rated:            [5]float64{1, 1, 1, 1, 1},
		NeverPlayed:      1,
		RarelyPlayed:     1,
		FrequentlyPlayed: 1,
		SameAlbum:        1,
		SameArtist:       1,
		SameGenre:        1,
		EarlyTrack:       1,
		MiddleTrack:      1,
		LateTrack:        1,
		ExtendedTrack:    1,
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newGen(songs ...navidrome.Track) (*Generator, *clock) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	seed := uint64(0)
	g := NewGenerator(
		func() uint64 {
			seed++
			return seed
		},
		c.now,
	)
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
		Starred:          2,
		Rated:            [5]float64{3, 5, 7, 11, 13},
		NeverPlayed:      17,
		RarelyPlayed:     19,
		FrequentlyPlayed: 23,
		SameAlbum:        29,
		SameArtist:       31,
		SameGenre:        37,
		EarlyTrack:       41,
		MiddleTrack:      43,
		LateTrack:        47,
		ExtendedTrack:    53,
	}
	seed := &navidrome.Track{AlbumID: "al", ArtistID: "ar", Genre: "g"}

	tests := []struct {
		name string
		got  float64
		want float64
	}{
		{
			"star beats rating",
			ratingWeight(w, &navidrome.Track{Starred: "x", Rating: 1}),
			2,
		},
		{
			"one star",
			ratingWeight(w, &navidrome.Track{Rating: 1}),
			3,
		},
		{
			"five stars",
			ratingWeight(w, &navidrome.Track{Rating: 5}),
			13,
		},
		{
			"unrated is neutral",
			ratingWeight(w, &navidrome.Track{}),
			1,
		},
		{
			"never played",
			frequencyWeight(w, 10, &navidrome.Track{}),
			17,
		},
		{
			"half the average",
			frequencyWeight(w, 10, &navidrome.Track{PlayCount: 5}),
			19,
		},
		{
			"double the average",
			frequencyWeight(w, 10, &navidrome.Track{PlayCount: 20}),
			23,
		},
		{
			"about average",
			frequencyWeight(w, 10, &navidrome.Track{PlayCount: 10}),
			1,
		},
		{
			"no seed",
			followerWeight(w, nil, &navidrome.Track{AlbumID: "al"}),
			1,
		},
		{
			"album beats artist",
			followerWeight(w, seed, &navidrome.Track{AlbumID: "al", ArtistID: "ar"}),
			29,
		},
		{
			"artist beats genre",
			followerWeight(w, seed, &navidrome.Track{ArtistID: "ar", Genre: "g"}),
			31,
		},
		{
			"same genre",
			followerWeight(w, seed, &navidrome.Track{Genre: "g"}),
			37,
		},
		{
			"unrelated",
			followerWeight(w, seed, &navidrome.Track{}),
			1,
		},
		{
			"blank fields never match",
			followerWeight(w, &navidrome.Track{}, &navidrome.Track{}),
			1,
		},
		{
			"unknown position",
			positionWeight(w, &navidrome.Track{}),
			1,
		},
		{
			"position 3",
			positionWeight(w, &navidrome.Track{TrackNum: 3}),
			41,
		},
		{
			"position 6",
			positionWeight(w, &navidrome.Track{TrackNum: 6}),
			43,
		},
		{
			"position 10",
			positionWeight(w, &navidrome.Track{TrackNum: 10}),
			47,
		},
		{
			"position 11",
			positionWeight(w, &navidrome.Track{TrackNum: 11}),
			53,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { assert.InDelta(t, tt.want, tt.got, 1e-9) })
	}
}

func TestGenerateDrawIsProportionalToWeight(t *testing.T) {
	w := neutral()
	w.Rated[0], w.Rated[1] = 1, 3
	g, _ := newGen(navidrome.Track{ID: "low", Rating: 1}, navidrome.Track{ID: "high", Rating: 2})

	const slots = 40000
	high := 0
	for slot := range slots {
		if g.Generate(w, "", nil, slot, 1)[0].ID == "high" {
			high++
		}
	}
	assert.InDelta(t, 0.75, float64(high)/slots, 0.02)
}

func TestGenerateNeverPicksZeroWeightTrack(t *testing.T) {
	w := neutral()
	w.Rated[0] = 0
	g, _ := newGen(navidrome.Track{ID: "banned", Rating: 1}, navidrome.Track{ID: "fine"})
	assert.Equal(t, []string{"fine"}, ids(g.Generate(w, "", nil, 0, 1)))
}

func TestGenerateFollowsSeedThenItsOwnPicks(t *testing.T) {
	w := neutral()
	w.SameArtist, w.SameGenre = 1000, 1000
	g, _ := newGen(
		navidrome.Track{ID: "seed", ArtistID: "a"},
		navidrome.Track{ID: "other", ArtistID: "b"},
		navidrome.Track{ID: "first", ArtistID: "a", Genre: "g"},
		navidrome.Track{ID: "second", ArtistID: "z", Genre: "g"},
	)
	got := g.Generate(w, "seed", []string{"seed"}, 0, 2)
	assert.Equal(t, []string{"first", "second"}, ids(got))
}

func TestGenerateDoesNotRepeatWithinABatch(t *testing.T) {
	g, _ := newGen(navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"}, navidrome.Track{ID: "c"})
	assert.ElementsMatch(t, []string{"a", "b", "c"}, ids(g.Generate(neutral(), "", nil, 0, 3)))
}

func TestCooldownExpires(t *testing.T) {
	g, c := newGen(navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"})
	g.MarkPlayed("a")
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 0, 1)), "a is cooling")

	c.t = c.t.Add(cooldown)
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 0, 1)), "a has cooled")
}

func TestSmallLibraryRepeatsRatherThanEnding(t *testing.T) {
	g, _ := newGen(navidrome.Track{ID: "only"})
	g.MarkPlayed("only")
	assert.Equal(t, []string{"only", "only"}, ids(g.Generate(neutral(), "", nil, 0, 2)))
}

func TestGenerateStopsWhenWeightsExcludeEverything(t *testing.T) {
	w := neutral()
	w.NeverPlayed = 0
	g, _ := newGen(navidrome.Track{ID: "a"})
	assert.Empty(t, g.Generate(w, "", nil, 0, 3))

	empty, _ := newGen()
	assert.Empty(t, empty.Generate(neutral(), "", nil, 0, 3))
}

func TestUpdateTrackAffectsLaterPicks(t *testing.T) {
	w := neutral()
	w.Rated[0] = 0
	g, _ := newGen(navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"})
	g.UpdateTrack(navidrome.Track{ID: "a", Rating: 1})
	g.UpdateTrack(navidrome.Track{ID: "unknown"})
	assert.Equal(t, []string{"b"}, ids(g.Generate(w, "", nil, 0, 1)))
	require.Equal(t, 2, g.Size())
}

func TestSetLibraryKeepsCooldownHistory(t *testing.T) {
	g, _ := newGen(navidrome.Track{ID: "a"}, navidrome.Track{ID: "b"})
	g.MarkPlayed("a")
	g.SetLibrary([]navidrome.Track{
		{ID: "a"},
		{ID: "b"},
	})
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 0, 1)))
}

func playedAt(id string, at time.Time) navidrome.Track {
	return navidrome.Track{
		ID:     id,
		Played: navidrome.Timestamp{Time: at},
	}
}

func TestServerPlayCoolsTrackUntilCooldownEnds(t *testing.T) {
	g, c := newGen()
	g.SetLibrary([]navidrome.Track{
		playedAt("a", c.t.Add(-time.Hour)),
		{ID: "b"},
	})
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 0, 1)), "a is cooling")

	c.t = c.t.Add(cooldown - time.Hour)
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 0, 1)), "cooled, measured from the play")
}

func TestOldServerPlayDoesNotCool(t *testing.T) {
	g, c := newGen()
	g.SetLibrary([]navidrome.Track{
		playedAt("a", c.t.Add(-cooldown)),
		{ID: "b"},
	})
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 0, 1)))
}

func TestMissingServerPlayFallsBackToLocalMarks(t *testing.T) {
	g, _ := newGen()
	g.SetLibrary([]navidrome.Track{
		{ID: "a"},
		{ID: "b"},
	})
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 0, 1)), "nothing is cooling")

	g.MarkPlayed("a")
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 0, 1)))
}

func TestOlderServerPlayKeepsLocalMark(t *testing.T) {
	g, c := newGen()
	g.SetLibrary([]navidrome.Track{
		{ID: "a"},
		{ID: "b"},
	})
	g.MarkPlayed("a")
	markedAt := c.t

	c.t = c.t.Add(5 * time.Hour)
	g.SetLibrary([]navidrome.Track{
		playedAt("a", markedAt.Add(-30*time.Minute)),
		{ID: "b"},
	})

	c.t = markedAt.Add(cooldown - 15*time.Minute)
	assert.Equal(
		t,
		[]string{"b"},
		ids(g.Generate(neutral(), "", nil, 0, 1)),
		"the server play has cooled, the mark has not",
	)

	c.t = markedAt.Add(cooldown)
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 0, 1)), "the mark ran its full length")
}

func TestNewerServerPlayExtendsLocalMark(t *testing.T) {
	g, c := newGen()
	g.SetLibrary([]navidrome.Track{
		{ID: "a"},
		{ID: "b"},
	})
	g.MarkPlayed("a")

	c.t = c.t.Add(5 * time.Hour)
	g.SetLibrary([]navidrome.Track{
		playedAt("a", c.t),
		{ID: "b"},
	})

	c.t = c.t.Add(cooldown - time.Hour)
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 0, 1)), "cools from the other client's play")
}

func TestFutureServerPlayIsIgnored(t *testing.T) {
	g, c := newGen()
	future := playedAt("a", c.t.AddDate(10, 0, 0))
	g.SetLibrary([]navidrome.Track{
		future,
		{ID: "b"},
	})
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 0, 1)), "does not cool")

	g.MarkPlayed("a")
	markedAt := c.t
	c.t = c.t.Add(time.Hour)
	g.SetLibrary([]navidrome.Track{
		future,
		{ID: "b"},
	})
	assert.Equal(t, []string{"b"}, ids(g.Generate(neutral(), "", nil, 0, 1)), "local mark survives")

	c.t = markedAt.Add(cooldown)
	assert.Equal(t, []string{"a"}, ids(g.Generate(neutral(), "", nil, 0, 1)), "local mark still expires")
}

func TestSmallLibraryRepeatsTheSeed(t *testing.T) {
	g, _ := newGen(navidrome.Track{ID: "only"})
	g.MarkPlayed("only")
	assert.Equal(t, []string{"only"}, ids(g.Generate(neutral(), "only", []string{"only"}, 0, 1)))
}

// coolingLibrary builds four albums of ten tracks, all played within the last
// cooldown, a minute apart.
func coolingLibrary(now time.Time) []navidrome.Track {
	songs := make([]navidrome.Track, 0, 40)
	for a := range 4 {
		for n := range 10 {
			track := playedAt(fmt.Sprintf("t%d-%d", a, n), now.Add(-time.Duration(len(songs)+1)*time.Minute))
			track.AlbumID = fmt.Sprintf("al%d", a)
			track.TrackNum = n + 1
			songs = append(songs, track)
		}
	}
	return songs
}

func TestRelaxedCooldownKeepsExclusions(t *testing.T) {
	g, c := newGen()
	songs := coolingLibrary(c.t)
	g.SetLibrary(songs)

	for slot := range 500 {
		seed := songs[slot%len(songs)].ID
		exclude := []string{songs[(slot+1)%len(songs)].ID, songs[(slot+2)%len(songs)].ID}
		picks := ids(g.Generate(DefaultWeights(), seed, exclude, slot, 4))
		require.Len(t, picks, 4)
		assert.NotContains(t, picks, seed, "slot %d", slot)
		assert.NotContains(t, picks, exclude[0], "slot %d", slot)
		assert.NotContains(t, picks, exclude[1], "slot %d", slot)
		assert.Equal(t, uniq(picks), picks, "slot %d", slot)
	}
}

func TestRelaxedCooldownFavoursLongestCooled(t *testing.T) {
	g, c := newGen()
	g.SetLibrary([]navidrome.Track{
		playedAt("recent", c.t.Add(-10*time.Minute)),
		playedAt("old", c.t.Add(-5*time.Hour)),
	})

	const slots = 2000
	old := 0
	for slot := range slots {
		if g.Generate(neutral(), "", nil, slot, 1)[0].ID == "old" {
			old++
		}
	}
	assert.InDelta(t, 30.0/31, float64(old)/slots, 0.02)
}

func TestRelaxedCooldownRepeatsOnceEverythingIsExcluded(t *testing.T) {
	g, c := newGen()
	g.SetLibrary([]navidrome.Track{playedAt("a", c.t.Add(-time.Hour)), playedAt("b", c.t.Add(-2*time.Hour))})
	picks := ids(g.Generate(neutral(), "a", nil, 0, 3))
	require.Len(t, picks, 3)
	assert.Equal(t, "b", picks[0])
}

func TestRelaxedCooldownKeepsPicksAcrossUnrelatedWeightChange(t *testing.T) {
	g, c := newGen()
	g.SetLibrary(coolingLibrary(c.t))
	base := DefaultWeights()
	before := g.Generate(base, "t0-0", nil, 0, 20)

	// The library has no track past position 10.
	unused := base
	unused.ExtendedTrack = 50
	assert.Equal(t, ids(before), ids(g.Generate(unused, "t0-0", nil, 0, 20)))
}

func uniq(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func TestSmallLibraryRelaxesServerCooldown(t *testing.T) {
	g, c := newGen()
	g.SetLibrary([]navidrome.Track{playedAt("only", c.t.Add(-time.Minute))})
	assert.Equal(t, []string{"only", "only"}, ids(g.Generate(neutral(), "", nil, 0, 2)))
}

// library builds 100 albums of ten tracks by artists of three albums each, with
// ratings and play counts varying across them.
func library() []navidrome.Track {
	songs := make([]navidrome.Track, 0, 1000)
	for a := range 100 {
		for n := range 10 {
			songs = append(
				songs,
				navidrome.Track{
					ID:        fmt.Sprintf("t%d-%d", a, n),
					AlbumID:   fmt.Sprintf("al%d", a),
					ArtistID:  fmt.Sprintf("ar%d", a/3),
					Genre:     fmt.Sprintf("g%d", a%7),
					TrackNum:  n + 1,
					Rating:    (a + n) % 6,
					PlayCount: int64((a * n) % 40),
				},
			)
		}
	}
	return songs
}

func sharedPositions(a, b []navidrome.Track) int {
	shared := 0
	for i := range min(len(a), len(b)) {
		if a[i].ID == b[i].ID {
			shared++
		}
	}
	return shared
}

func TestGenerateRepeatsUntilReshuffled(t *testing.T) {
	g, _ := newGen(library()...)
	w := DefaultWeights()
	first := g.Generate(w, "", nil, 5, 10)

	assert.Equal(t, ids(first), ids(g.Generate(w, "", nil, 5, 10)))
	assert.Less(t, sharedPositions(first, g.Generate(w, "", nil, 6, 10)), 5, "another slot draws afresh")

	g.Reshuffle()
	assert.Less(t, sharedPositions(first, g.Generate(w, "", nil, 5, 10)), 5, "a reshuffle draws afresh")
}

func TestGenerateResumesFromAnySlot(t *testing.T) {
	g, _ := newGen(library()...)
	w := DefaultWeights()
	all := g.Generate(w, "", nil, 0, 6)

	tail := g.Generate(w, all[2].ID, ids(all[:3]), 3, 3)
	assert.Equal(t, ids(all[3:]), ids(tail), "refilling a tail extends it as one long generate would")
}

func TestWeightChangeOnlyMovesPicksItAffects(t *testing.T) {
	g, _ := newGen(library()...)
	base := DefaultWeights()
	before := g.Generate(base, "", nil, 0, 200)

	nudged := base
	nudged.Rated[2] *= 1.05
	assert.Greater(
		t,
		sharedPositions(before, g.Generate(nudged, "", nil, 0, 200)),
		60,
		"a nudge keeps most of the list",
	)

	// The library has no track past position 10.
	unused := base
	unused.ExtendedTrack = 50
	assert.Equal(t, ids(before), ids(g.Generate(unused, "", nil, 0, 200)), "a weight no track uses changes nothing")
}

func TestRaisingAWeightOnlyEverPromotesThoseTracks(t *testing.T) {
	g, _ := newGen(library()...)
	w := DefaultWeights()
	w.SameAlbum, w.SameArtist, w.SameGenre = 1, 1, 1 // picks don't depend on the one before
	const slots = 300
	before := make([]navidrome.Track, slots)
	for slot := range slots {
		before[slot] = g.Generate(w, "", nil, slot, 1)[0]
	}

	raised := w
	raised.Rated[2] *= 3
	changed := 0
	for slot := range slots {
		after := g.Generate(raised, "", nil, slot, 1)[0]
		if after.ID != before[slot].ID {
			changed++
			assert.Equal(t, 3, after.Rating, "only a boosted track can take a slot")
		}
	}
	assert.Positive(t, changed)
}
