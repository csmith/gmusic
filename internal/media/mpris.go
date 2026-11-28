package media

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
)

const (
	mprisNamePrefix   = "org.mpris.MediaPlayer2."
	mprisObjectPath   = "/org/mpris/MediaPlayer2"
	ifaceRoot         = "org.mpris.MediaPlayer2"
	ifacePlayer       = "org.mpris.MediaPlayer2.Player"
	ifaceProps        = "org.freedesktop.DBus.Properties"
	ifaceIntrospectab = "org.freedesktop.DBus.Introspectable"
	ifaceRating       = "com.chameth.gmusic.Rating"

	trackPathPrefix = mprisObjectPath + "/track/"

	// Spec: Position is exempt from PropertiesChanged; clients poll it
	// (and seek support is absent, so no Seeked signal exists).
	positionProp = "Position"

	// commandTimeout bounds one transport command handed to the
	// Controller; the reply to the D-Bus caller goes out immediately, so
	// this only reaps a wedged backend.
	commandTimeout = 10 * time.Second
)

// Server publishes the app over MPRIS so global media keys, playerctl and
// desktop shells can control playback. It is best effort: without a session
// bus it stays inert. Published metadata never includes stream URLs or auth
// tokens. All methods are safe for concurrent use and no-ops once the server
// is closed or inert.
type Server struct {
	identity string
	name     string // well-known name: org.mpris.MediaPlayer2.<identity>
	ctrl     Controller
	log      *slog.Logger

	startOnce sync.Once
	closeOnce sync.Once
	cancel    context.CancelFunc
	baseCtx   context.Context

	mu        sync.Mutex // guards conn and published
	conn      *dbus.Conn
	published map[string]dbus.Variant // last emitted player properties
}

// New creates a server that will claim org.mpris.MediaPlayer2.<identity>.
// It performs no I/O until Start.
func New(identity string, ctrl Controller, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		identity: identity,
		name:     mprisNamePrefix + identity,
		ctrl:     ctrl,
		log:      log,
		baseCtx:  ctx,
		cancel:   cancel,
	}
}

// Active reports whether the server owns an MPRIS name on a live bus.
func (s *Server) Active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn != nil
}

// Start connects to the session bus, exports the MPRIS objects and claims
// the well-known name. Every failure is logged and leaves the server inert;
// media keys are a convenience, never a requirement. Idempotent.
func (s *Server) Start() {
	s.startOnce.Do(
		func() {
			conn, err := dbus.ConnectSessionBus()
			if err != nil {
				s.log.Warn("media keys disabled: session bus unavailable", "err", err)
				return
			}
			path := dbus.ObjectPath(mprisObjectPath)
			exports := []struct {
				v    any
				name string
			}{
				{
					rootIface{},
					ifaceRoot,
				},
				{
					&playerIface{svc: s},
					ifacePlayer,
				},
				{
					&propsIface{svc: s},
					ifaceProps,
				},
				{
					&ratingIface{svc: s},
					ifaceRating,
				},
				{
					introspect.NewIntrospectable(introspection(mprisObjectPath)),
					ifaceIntrospectab,
				},
			}
			for _, e := range exports {
				if err := conn.Export(e.v, path, e.name); err != nil {
					s.log.Warn("media keys disabled: D-Bus export failed", "err", err)
					_ = conn.Close()
					return
				}
			}
			// Claim the name only once the object is complete, so a client
			// waking on the name appearing always sees a fully introspectable
			// player.
			reply, err := conn.RequestName(s.name, dbus.NameFlagDoNotQueue)
			if err != nil {
				s.log.Warn("media keys disabled: D-Bus name request failed", "err", err)
				_ = conn.Close()
				return
			}
			if reply != dbus.RequestNameReplyPrimaryOwner {
				s.log.Warn("media keys disabled: another instance owns " + s.name)
				_ = conn.Close()
				return
			}
			s.mu.Lock()
			s.conn = conn
			// Baseline without a signal: clients that appear later read the
			// properties directly; nothing has subscribed to a change yet.
			s.published = statusProps(s.ctrl.Status())
			s.mu.Unlock()
			s.log.Info("media keys available over MPRIS", "name", s.name)
		},
	)
}

// Update re-reads the Controller's Status and emits one batched
// PropertiesChanged signal with only the properties that changed since the
// last call. Inert and race-free without a connection (a failed Start never
// publishes anything).
func (s *Server) Update() {
	s.mu.Lock()
	conn := s.conn
	if conn == nil {
		s.mu.Unlock()
		return
	}
	cur := statusProps(s.ctrl.Status())
	changed := changedProps(s.published, cur)
	if len(changed) == 0 {
		s.mu.Unlock()
		return
	}
	s.published = cur
	err := conn.Emit(
		dbus.ObjectPath(mprisObjectPath),
		ifaceProps+".PropertiesChanged",
		ifacePlayer,
		changed,
		[]string{},
	)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("emitting MPRIS change", "err", err)
	}
}

// changedProps returns the entries of cur that differ from published. The
// Position property is never reported: the MPRIS spec reserves it from
// PropertiesChanged (clients poll it; there is no seek support to emit
// Seeked with).
func changedProps(published, cur map[string]dbus.Variant) map[string]dbus.Variant {
	changed := make(map[string]dbus.Variant, len(cur))
	for k, v := range cur {
		if k == positionProp {
			continue
		}
		if old, ok := published[k]; !ok || !reflect.DeepEqual(old, v) {
			changed[k] = v
		}
	}
	return changed
}

// Close releases the name, drops the bus connection and cancels any commands
// still in flight. Idempotent.
func (s *Server) Close() {
	s.closeOnce.Do(
		func() {
			s.cancel() // release in-flight command goroutines
			s.mu.Lock()
			conn := s.conn
			s.conn, s.published = nil, nil
			s.mu.Unlock()
			if conn != nil {
				_, _ = conn.ReleaseName(s.name)
				_ = conn.Close()
			}
		},
	)
}

// dispatch hands a transport command to the controller on its own goroutine
// so the D-Bus reply is never delayed by the app's async machinery.
func (s *Server) dispatch(name string, fn func(context.Context) error) {
	go func() {
		ctx, cancel := context.WithTimeout(s.baseCtx, commandTimeout)
		defer cancel()
		if err := fn(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("media command failed", "command", name, "err", err)
		}
	}()
}

// rootIface implements org.mpris.MediaPlayer2. The app can neither raise
// itself nor quit on request, and advertises both as false; the methods exist
// so stray calls get a clean reply instead of an error.
type rootIface struct{}

func (rootIface) Raise() *dbus.Error { return nil }
func (rootIface) Quit() *dbus.Error  { return nil }

// playerIface implements the org.mpris.MediaPlayer2.Player transport methods.
// Each replies immediately and dispatches the command, so a media key press
// never waits on a wedged mpv.
type playerIface struct {
	svc *Server
}

func (p *playerIface) Play() *dbus.Error {
	p.svc.dispatch("play", p.svc.ctrl.Play)
	return nil
}

func (p *playerIface) Pause() *dbus.Error {
	p.svc.dispatch("pause", p.svc.ctrl.Pause)
	return nil
}

func (p *playerIface) PlayPause() *dbus.Error {
	p.svc.dispatch("playpause", p.svc.ctrl.PlayPause)
	return nil
}

func (p *playerIface) Stop() *dbus.Error {
	p.svc.dispatch("stop", p.svc.ctrl.Stop)
	return nil
}

func (p *playerIface) Next() *dbus.Error {
	p.svc.dispatch("next", p.svc.ctrl.Next)
	return nil
}

func (p *playerIface) Previous() *dbus.Error {
	p.svc.dispatch("previous", p.svc.ctrl.Previous)
	return nil
}

// ratingIface implements com.chameth.gmusic.Rating, which lets other apps
// rate tracks: MPRIS can publish a rating but has no way to set one. Unlike
// the transport commands it waits for the outcome, so callers learn whether
// the server accepted the rating.
type ratingIface struct {
	svc *Server
}

func (r *ratingIface) SetRating(trackid dbus.ObjectPath, rating int32) *dbus.Error {
	if rating < 0 || rating > 5 {
		return dbus.NewError(ifaceRating+".Error.InvalidRating", []any{"rating must be 0 to 5"})
	}
	id, ok := trackIDFromPath(trackid)
	if !ok {
		return unknownTrack(trackid)
	}
	ctx, cancel := context.WithTimeout(r.svc.baseCtx, commandTimeout)
	defer cancel()
	err := r.svc.ctrl.SetRating(ctx, id, int(rating))
	switch {
	case errors.Is(err, ErrUnknownTrack):
		return unknownTrack(trackid)
	case err != nil:
		return dbus.NewError(ifaceRating+".Error.Failed", []any{err.Error()})
	}
	return nil
}

func unknownTrack(trackid dbus.ObjectPath) *dbus.Error {
	return dbus.NewError(ifaceRating+".Error.UnknownTrack", []any{"unknown track: " + string(trackid)})
}

// propsIface implements org.freedesktop.DBus.Properties for both MPRIS
// interfaces. All properties are read-only.
type propsIface struct {
	svc *Server
}

func (p *propsIface) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	props, derr := p.GetAll(iface)
	if derr != nil {
		return dbus.Variant{}, derr
	}
	v, ok := props[name]
	if !ok {
		return dbus.Variant{}, unknownProperty(name)
	}
	return v, nil
}

func (p *propsIface) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	switch iface {
	case ifaceRoot:
		return rootProps(p.svc.identity), nil
	case ifacePlayer:
		return statusProps(p.svc.ctrl.Status()), nil
	default:
		return nil, unknownInterface(iface)
	}
}

func (p *propsIface) Set(iface, name string, _ dbus.Variant) *dbus.Error {
	switch iface {
	case ifaceRoot, ifacePlayer:
		return readOnlyProperty(name)
	default:
		return unknownInterface(iface)
	}
}

// rootProps is constant for the process lifetime; no change signal is ever
// emitted for it.
func rootProps(identity string) map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"CanQuit":             dbus.MakeVariant(false),
		"CanRaise":            dbus.MakeVariant(false),
		"CanSetFullscreen":    dbus.MakeVariant(false),
		"HasTrackList":        dbus.MakeVariant(false),
		"Identity":            dbus.MakeVariant(identity),
		"SupportedUriSchemes": dbus.MakeVariant([]string{}),
		"SupportedMimeTypes":  dbus.MakeVariant([]string{}),
	}
}

// statusProps maps a Status onto the MPRIS Player property table. Volume is
// published on the 0.0–1.0 scale the spec defines; Position in microseconds.
func statusProps(st Status) map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"PlaybackStatus": dbus.MakeVariant(st.State.String()),
		"LoopStatus":     dbus.MakeVariant("None"),
		"Rate":           dbus.MakeVariant(1.0),
		"Shuffle":        dbus.MakeVariant(false),
		"Metadata":       dbus.MakeVariant(metadataFor(st.Track)),
		"Volume":         dbus.MakeVariant(unitVolume(st.Volume)),
		"Position":       dbus.MakeVariant(int64(st.Position / time.Microsecond)),
		"MinimumRate":    dbus.MakeVariant(1.0),
		"MaximumRate":    dbus.MakeVariant(1.0),
		"CanGoNext":      dbus.MakeVariant(st.CanNext),
		"CanGoPrevious":  dbus.MakeVariant(st.CanPrevious),
		"CanPlay":        dbus.MakeVariant(st.CanPlay),
		"CanPause":       dbus.MakeVariant(st.CanPause),
		"CanSeek":        dbus.MakeVariant(false),
		"CanControl":     dbus.MakeVariant(true),
	}
}

// unitVolume converts the app's 0–100 volume to the MPRIS 0.0–1.0 scale.
func unitVolume(v float64) float64 {
	switch {
	case v <= 0:
		return 0
	case v >= 100:
		return 1
	default:
		return v / 100
	}
}

// metadataFor builds the MPRIS Metadata a{sv}. The only URL it ever carries
// is a file:// URL built from a local cover path: stream and cover URLs
// embed this server's auth tokens, so only display metadata, a sanitized
// object-path track identifier and the local art file are shared.
func metadataFor(t Track) map[string]dbus.Variant {
	m := map[string]dbus.Variant{}
	if t.ID == "" {
		return m // nothing playing: deliberately empty
	}
	m["mpris:trackid"] = dbus.MakeVariant(trackObjectPath(t.ID))
	if t.Duration > 0 {
		m["mpris:length"] = dbus.MakeVariant(int64(t.Duration / time.Microsecond))
	}
	if t.Title != "" {
		m["xesam:title"] = dbus.MakeVariant(t.Title)
	}
	if t.Artist != "" {
		m["xesam:artist"] = dbus.MakeVariant([]string{t.Artist})
	}
	if t.Album != "" {
		m["xesam:album"] = dbus.MakeVariant(t.Album)
	}
	if t.Rating > 0 {
		m["xesam:userRating"] = dbus.MakeVariant(float64(min(t.Rating, 5)) / 5)
	}
	if filepath.IsAbs(t.ArtPath) {
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(t.ArtPath)}
		m["mpris:artUrl"] = dbus.MakeVariant(u.String())
	}
	return m
}

// trackObjectPath maps an arbitrary track ID onto a valid D-Bus object path
// component, reversibly (see trackIDFromPath): ASCII letters and digits are
// kept, every other byte (including anything URL-shaped) becomes '_'
// followed by its two lowercase hex digits.
func trackObjectPath(id string) dbus.ObjectPath {
	const hexDigits = "0123456789abcdef"
	b := []byte(trackPathPrefix)
	for i := range len(id) {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b = append(b, c)
		default:
			b = append(b, '_', hexDigits[c>>4], hexDigits[c&0xf])
		}
	}
	return dbus.ObjectPath(b)
}

// trackIDFromPath reverses trackObjectPath. Only paths trackObjectPath
// produces are accepted, so every track ID has exactly one path.
func trackIDFromPath(p dbus.ObjectPath) (string, bool) {
	enc, ok := strings.CutPrefix(string(p), trackPathPrefix)
	if !ok || enc == "" {
		return "", false
	}
	var b []byte
	for i := 0; i < len(enc); i++ {
		if enc[i] != '_' {
			b = append(b, enc[i])
			continue
		}
		if i+2 >= len(enc) {
			return "", false
		}
		v, err := strconv.ParseUint(enc[i+1:i+3], 16, 8)
		if err != nil {
			return "", false
		}
		b = append(b, byte(v))
		i += 2
	}
	id := string(b)
	return id, trackObjectPath(id) == p
}

// introspection builds the XML for the exported object. godbus's fallback
// only lists child nodes, so MPRIS clients are served the full description.
func introspection(name string) *introspect.Node {
	method := func(n string) introspect.Method { return introspect.Method{Name: n} }
	property := func(n, typ, emits string) introspect.Property {
		return introspect.Property{
			Name:   n,
			Type:   typ,
			Access: "read",
			Annotations: []introspect.Annotation{{
				Name:  "org.freedesktop.DBus.Property.EmitsChangedSignal",
				Value: emits,
			}},
		}
	}
	commands := []introspect.Method{
		method("Play"), method("Pause"), method("PlayPause"),
		method("Stop"), method("Next"), method("Previous"),
	}
	return &introspect.Node{
		Name: name,
		Interfaces: []introspect.Interface{
			{
				Name:    ifaceRoot,
				Methods: []introspect.Method{method("Raise"), method("Quit")},
				Properties: []introspect.Property{
					property("CanQuit", "b", "const"),
					property("CanRaise", "b", "const"),
					property("CanSetFullscreen", "b", "const"),
					property("HasTrackList", "b", "const"),
					property("Identity", "s", "const"),
					property("SupportedUriSchemes", "as", "const"),
					property("SupportedMimeTypes", "as", "const"),
				},
			},
			{
				Name:    ifacePlayer,
				Methods: commands,
				Properties: []introspect.Property{
					property("PlaybackStatus", "s", "true"),
					property("LoopStatus", "s", "false"),
					property("Rate", "d", "const"),
					property("Shuffle", "b", "const"),
					property("Metadata", "a{sv}", "true"),
					property("Volume", "d", "true"),
					property("Position", "x", "false"),
					property("MinimumRate", "d", "const"),
					property("MaximumRate", "d", "const"),
					property("CanGoNext", "b", "true"),
					property("CanGoPrevious", "b", "true"),
					property("CanPlay", "b", "true"),
					property("CanPause", "b", "true"),
					property("CanSeek", "b", "const"),
					property("CanControl", "b", "const"),
				},
			},
			{
				Name: ifaceRating,
				Methods: []introspect.Method{
					{
						Name: "SetRating",
						Args: []introspect.Arg{
							{Name: "trackid", Type: "o", Direction: "in"},
							{Name: "rating", Type: "i", Direction: "in"},
						},
					},
				},
			},
			{ // supplied by the propsIface export
				Name: ifaceProps,
				Methods: []introspect.Method{
					{
						Name: "Get",
						Args: []introspect.Arg{
							{Name: "interface", Type: "s", Direction: "in"},
							{Name: "property", Type: "s", Direction: "in"},
							{Name: "value", Type: "v", Direction: "out"},
						},
					},
					{
						Name: "GetAll",
						Args: []introspect.Arg{
							{Name: "interface", Type: "s", Direction: "in"},
							{Name: "props", Type: "a{sv}", Direction: "out"},
						},
					},
					{
						Name: "Set",
						Args: []introspect.Arg{
							{Name: "interface", Type: "s", Direction: "in"},
							{Name: "property", Type: "s", Direction: "in"},
							{Name: "value", Type: "v", Direction: "in"},
						},
					},
				},
			},
			// Introspectable and Peer are appended by godbus's
			// NewIntrospectable. Listing them here would duplicate Peer, as it
			// stops looking once it finds Introspectable, and strict clients
			// reject the duplicate.
		},
	}
}

func unknownProperty(name string) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", []any{"no such property: " + name})
}

func unknownInterface(name string) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.UnknownInterface", []any{"no such interface: " + name})
}

func readOnlyProperty(name string) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.PropertyReadOnly", []any{"property is read-only: " + name})
}
