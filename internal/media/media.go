// Package media publishes the app on the desktop's MPRIS D-Bus interface so
// global media keys (and tools like playerctl) can control playback and
// desktop shells can show the current track.
//
// On Linux the server attaches to the session bus under the well-known name
// org.mpris.MediaPlayer2.gmusic and implements org.mpris.MediaPlayer2 and its
// .Player sub-interface. Desktop environments route media-key hardware events
// through MPRIS, so this is what makes play/pause keys work globally; no key
// grabbing is involved.
//
// The whole integration is best effort: without a session bus (or if the name
// is already owned by another instance) the server stays inert and only logs.
// On non-Linux platforms every method is a no-op. Transport commands arrive on
// D-Bus handler goroutines, so the Controller must be safe for concurrent use;
// its methods receive a context bounded by the server's lifetime and a short
// command timeout.
//
// Metadata never contains stream URLs or auth tokens: only title, artist,
// album, duration and a sanitized track identifier are published.
package media

import (
	"context"
	"log/slog"
	"time"
)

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
}

// Status is what the server publishes: playback state, capabilities and the
// current track. Volume is 0–100 (percent); Position is within Track.
type Status struct {
	State       State
	Track       Track
	CanPlay     bool
	CanPause    bool
	CanNext     bool
	CanPrevious bool
	Volume      float64 // 0–100
	Position    time.Duration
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
}

// Server publishes the app over MPRIS. Create with New, start with Start,
// report state changes with Update, release with Close. All methods are safe
// for concurrent use and no-ops once the server is closed or inert.
type Server struct {
	svc *dbusService
}

// New creates a server for the app identity ("gmusic"); on Linux the
// service claims the well-known name org.mpris.MediaPlayer2.<identity>. It
// performs no I/O; connection happens in Start, so construction is cheap and
// side-effect free (tests included).
func New(identity string, ctrl Controller, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{svc: newService(identity, ctrl, log)}
}

// Start connects to the session bus and claims the name. It never fails the
// caller: an unavailable bus or a taken name is logged and the server stays
// inert. Idempotent.
func (s *Server) Start() {
	if s.svc != nil {
		s.svc.start()
	}
}

// Update re-reads the Controller's Status and emits one PropertiesChanged
// signal carrying only the properties that changed since the last call.
// Call it whenever the app's playback state may have moved. Inert when the
// server never started.
func (s *Server) Update() {
	if s.svc != nil {
		s.svc.update()
	}
}

// Active reports whether the server owns an MPRIS name on a live bus.
func (s *Server) Active() bool {
	return s.svc != nil && s.svc.active()
}

// Close releases the name, drops the bus connection and cancels any commands
// still in flight. Idempotent.
func (s *Server) Close() {
	if s.svc != nil {
		s.svc.close()
	}
}
