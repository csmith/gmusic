package media

import (
	"context"
	"errors"
	"time"
)

// ErrUnknownTrack is returned by Controller.SetRating for a track the app
// cannot resolve.
var ErrUnknownTrack = errors.New("unknown track")

// State is the MPRIS playback status.
type State int

const (
	Stopped State = iota // nothing loaded or queue finished
	Paused               // a track is loaded but silent
	Playing              // audible or buffering toward audible
)

func (s State) String() string {
	switch s {
	case Paused:
		return "Paused"
	case Playing:
		return "Playing"
	default:
		return "Stopped"
	}
}

// Track is the metadata of the queue entry the player is positioned on.
// A zero Track (empty ID) means "no track": the server then publishes empty
// metadata. ID is an opaque identifier; it is sanitized into a D-Bus object
// path component and never carries secrets. The stream URL is deliberately
// not part of Track.
type Track struct {
	ID       string
	Title    string
	Artist   string
	Album    string
	Duration time.Duration
	Rating   int    // the user's 0–5 stars, 0 when unrated
	ArtPath  string // absolute path of a local cover file, "" when none
}

// Status is the snapshot the server publishes.
type Status struct {
	State       State
	Track       Track
	CanPlay     bool
	CanPause    bool
	CanNext     bool
	CanPrevious bool
	Volume      float64       // 0–100
	Position    time.Duration // within Track
}

// Controller is the playback surface the MPRIS server drives. Implemented by
// the UI, which owns the player. All methods must be safe for concurrent use
// (D-Bus dispatches each call on its own goroutine) and must not block for
// long: Status backs property reads, the commands are bounded by ctx and
// should hand work to the app's own machinery.
type Controller interface {
	// Status returns the state to publish. Called on every Update.
	Status() Status

	// Play resumes when paused (idempotently: it can never pause a
	// playing player); when stopped it restarts the retained player queue
	// at the current track, or — if nothing was ever played — behaves like
	// the transport play button (start the selected playlist from the
	// top). While playback is already under way it is a no-op.
	Play(ctx context.Context) error
	// Pause pauses playback idempotently: pausing an already paused player
	// keeps it paused, and nothing loaded makes it a no-op. It must never
	// resume.
	Pause(ctx context.Context) error
	// PlayPause pauses audible playback and otherwise behaves like Play
	// (resume, restart the retained queue, or start the selected
	// playlist).
	PlayPause(ctx context.Context) error
	// Stop halts playback and reports Stopped; the queue and current track
	// are retained so a later Play restarts from there. A play resolution
	// still in flight is dropped: a queue handed over after the stop must
	// not resurrect the playback the user just stopped.
	Stop(ctx context.Context) error
	// Next skips forward (no-op at the end of the queue).
	Next(ctx context.Context) error
	// Previous skips back or restarts the current track.
	Previous(ctx context.Context) error

	// SetRating sets the rating (0–5 stars, 0 clears it) of the track with
	// the given ID, which need not be playing, and returns once the server
	// has accepted or refused it. A track the app does not know fails with
	// ErrUnknownTrack.
	SetRating(ctx context.Context, id string, rating int) error
}
