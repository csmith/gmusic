package ui

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"chameth.com/gmusic/internal/player"
)

func TestScrobbleRetryUsesPlaybackClockBoundary(t *testing.T) {
	a, server, clock := newScrobbleApp(t)
	server.setFailSubmission(true)
	const delay = 30 * time.Second
	a.mu.Lock()
	a.scr.retryDelay = delay
	a.mu.Unlock()
	listen(clock, a, 1, 0, 1)
	position := listenUntil(clock, a, 1, 0, 1, 150)
	waitFor(
		t,
		"retry scheduled",
		func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return !a.scr.submitted && !a.scr.retryAt.IsZero()
		},
	)
	a.mu.Lock()
	retryAt := a.scr.retryAt
	a.mu.Unlock()
	require.True(t, retryAt.Equal(clock.Now().Add(delay)), "retryAt = %v, want playback clock + delay", retryAt)
	server.setFailSubmission(false)
	ps := player.State{
		Queue:    scrobbleQueue(),
		Index:    0,
		Playing:  true,
		Position: position,
		Duration: 300,
		PlaySeq:  1,
	}
	clock.Advance(delay - time.Nanosecond)
	a.scrobbleTick(ps)
	a.mu.Lock()
	premature := a.scr.submitted
	a.mu.Unlock()
	require.False(t, premature, "retried before the delay elapsed")
	clock.Advance(time.Nanosecond)
	a.scrobbleTick(ps)
	waitFor(t, "retry exactly at boundary", func() bool { return server.subRequests.Load() == 2 })
}
