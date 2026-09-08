//go:build linux

package media

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// TestMPRISRoundTrip exercises the exported objects against a real session
// bus: name ownership, property reads, a transport command, a change signal
// and the read-only enforcement. It needs dbus-run-session (or any session
// bus) and skips otherwise, so plain `go test ./...` never requires one:
//
//	dbus-run-session -- go test ./internal/media/ -run TestMPRISRoundTrip -v
func TestMPRISRoundTrip(t *testing.T) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		t.Skip("no DBUS_SESSION_BUS_ADDRESS; run under dbus-run-session to exercise MPRIS")
	}

	ctrl := newFakeController()
	const identity = "gmusic-inttest"
	srv := New(identity, ctrl, testLogger())
	srv.Start()
	if !srv.Active() {
		t.Fatal("server did not come up on the session bus")
	}
	defer srv.Close()

	name := mprisNamePrefix + identity
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer conn.Close()
	obj := conn.Object(name, dbus.ObjectPath(mprisObjectPath))

	// The name is owned by the server: a competing request must lose.
	reply, err := conn.RequestName(name, dbus.NameFlagDoNotQueue)
	if err != nil {
		t.Fatalf("name probe: %v", err)
	}
	if reply != dbus.RequestNameReplyExists {
		t.Errorf("name probe reply = %v, want Exists (server owns the name)", reply)
	}

	// Introspection describes both MPRIS interfaces and their properties.
	var xml string
	if err := obj.Call("org.freedesktop.DBus.Introspectable.Introspect", 0).Store(&xml); err != nil {
		t.Fatalf("introspect: %v", err)
	}
	for _, want := range []string{ifaceRoot, ifacePlayer, "PlaybackStatus", "Metadata", "CanGoNext"} {
		if !strings.Contains(xml, want) {
			t.Errorf("introspection XML missing %q:\n%s", want, xml)
		}
	}

	// Root interface: constant capability properties.
	var root map[string]dbus.Variant
	if err := obj.Call(ifaceProps+".GetAll", 0, ifaceRoot).Store(&root); err != nil {
		t.Fatalf("GetAll root: %v", err)
	}
	if got := root["Identity"].Value(); got != identity {
		t.Errorf("Identity = %v, want %q", got, identity)
	}
	if got := root["CanQuit"].Value(); got != false {
		t.Errorf("CanQuit = %v, want false", got)
	}

	// Player properties start at the controller's stopped state.
	var props map[string]dbus.Variant
	if err := obj.Call(ifaceProps+".GetAll", 0, ifacePlayer).Store(&props); err != nil {
		t.Fatalf("GetAll player: %v", err)
	}
	if got := props["PlaybackStatus"].Value(); got != "Stopped" {
		t.Errorf("PlaybackStatus = %v, want Stopped", got)
	}

	// Subscribe to property changes before mutating anything.
	signals := make(chan *dbus.Signal, 16)
	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath(dbus.ObjectPath(mprisObjectPath)),
		dbus.WithMatchInterface(ifaceProps),
	); err != nil {
		t.Fatalf("add match: %v", err)
	}
	conn.Signal(signals)

	// A transport command reaches the controller.
	if err := obj.Call(ifacePlayer+".Next", 0).Err; err != nil {
		t.Fatalf("Next call: %v", err)
	}
	select {
	case got := <-ctrl.calls:
		if got != "next" {
			t.Errorf("controller got %q, want %q", got, "next")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("controller never received the Next command")
	}

	// A state change publishes exactly the changed properties.
	ctrl.set(Status{
		State:   Playing,
		Track:   Track{ID: "tr-7", Title: "Seven", Artist: "Sevenish", Duration: 90 * time.Second},
		CanPlay: true, CanPause: true, CanNext: true, CanPrevious: true,
		Volume:   40,
		Position: 3 * time.Second,
	})
	srv.Update()

	var sig *dbus.Signal
	select {
	case sig = <-signals:
	case <-time.After(5 * time.Second):
		t.Fatal("no PropertiesChanged signal arrived")
	}
	if sig.Name != ifaceProps+".PropertiesChanged" {
		t.Fatalf("signal = %v, want PropertiesChanged", sig.Name)
	}
	iface, changed := sig.Body[0].(string), sig.Body[1].(map[string]dbus.Variant)
	if iface != ifacePlayer {
		t.Errorf("signal interface = %q, want %q", iface, ifacePlayer)
	}
	if got := changed["PlaybackStatus"].Value(); got != "Playing" {
		t.Errorf("signalled PlaybackStatus = %v, want Playing", got)
	}
	meta := changed["Metadata"].Value().(map[string]dbus.Variant)
	if got := meta["xesam:title"].Value(); got != "Seven" {
		t.Errorf("signalled title = %v, want Seven", got)
	}
	if _, has := changed["Position"]; has {
		t.Error("PropertiesChanged contained Position, which must never be signalled")
	}

	// A second update with only the position moved emits nothing.
	ctrl.set(Status{
		State:   Playing,
		Track:   Track{ID: "tr-7", Title: "Seven", Artist: "Sevenish", Duration: 90 * time.Second},
		CanPlay: true, CanPause: true, CanNext: true, CanPrevious: true,
		Volume:   40,
		Position: 4 * time.Second,
	})
	srv.Update()
	select {
	case sig := <-signals:
		t.Fatalf("unexpected extra signal: %v %v", sig.Name, sig.Body)
	case <-time.After(300 * time.Millisecond):
	}

	// Every published property is read-only.
	err = obj.Call(ifaceProps+".Set", 0, ifacePlayer, "Volume", dbus.MakeVariant(0.5)).Err
	var derr dbus.Error
	if err == nil {
		t.Error("Set on Volume succeeded, want a read-only error")
	} else if !errors.As(err, &derr) {
		t.Fatalf("Set on Volume = %v, want a dbus read-only error", err)
	} else if derr.Name != "org.freedesktop.DBus.Error.PropertyReadOnly" {
		t.Errorf("Set error = %v (%s), want PropertyReadOnly", derr, derr.Name)
	}

	// Close releases the name.
	srv.Close()
	waitFor(t, "name released", func() bool {
		var has bool
		if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, name).Store(&has); err != nil {
			return false
		}
		return !has
	})
}

// waitFor polls fn until true or a short deadline passes.
func waitFor(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
