package media

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMPRISRoundTrip(t *testing.T) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		t.Skip("no DBUS_SESSION_BUS_ADDRESS; run under dbus-run-session to exercise MPRIS")
	}

	ctrl := newFakeController()
	const identity = "gmusic-inttest"
	srv := New(identity, ctrl, testLogger())
	srv.Start()
	require.True(t, srv.Active(), "server did not come up on the session bus")
	defer srv.Close()

	name := mprisNamePrefix + identity
	conn, err := dbus.ConnectSessionBus()
	require.NoError(t, err)
	defer conn.Close()
	obj := conn.Object(name, dbus.ObjectPath(mprisObjectPath))

	// The name is owned by the server: a competing request must lose.
	reply, err := conn.RequestName(name, dbus.NameFlagDoNotQueue)
	require.NoError(t, err)
	assert.Equal(t, dbus.RequestNameReplyExists, reply)

	// Introspection describes both MPRIS interfaces and their properties.
	var xml string
	require.NoError(t, obj.Call("org.freedesktop.DBus.Introspectable.Introspect", 0).Store(&xml))
	for _, want := range []string{ifaceRoot, ifacePlayer, "PlaybackStatus", "Metadata", "CanGoNext"} {
		assert.Contains(t, xml, want)
	}

	// Root interface: constant capability properties.
	var root map[string]dbus.Variant
	require.NoError(t, obj.Call(ifaceProps+".GetAll", 0, ifaceRoot).Store(&root))
	assert.Equal(t, identity, root["Identity"].Value())
	assert.Equal(t, false, root["CanQuit"].Value())

	// Player properties start at the controller's stopped state.
	var props map[string]dbus.Variant
	require.NoError(t, obj.Call(ifaceProps+".GetAll", 0, ifacePlayer).Store(&props))
	assert.Equal(t, "Stopped", props["PlaybackStatus"].Value())

	// Subscribe to property changes before mutating anything.
	signals := make(chan *dbus.Signal, 16)
	require.NoError(
		t,
		conn.AddMatchSignal(
			dbus.WithMatchObjectPath(dbus.ObjectPath(mprisObjectPath)),
			dbus.WithMatchInterface(ifaceProps),
		),
	)
	conn.Signal(signals)

	// A transport command reaches the controller.
	require.NoError(t, obj.Call(ifacePlayer+".Next", 0).Err)
	select {
	case got := <-ctrl.calls:
		assert.Equal(t, "next", got)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "controller never received the Next command")
	}

	// A state change publishes only the changed properties.
	ctrl.set(
		Status{
			State:   Playing,
			Track:   Track{ID: "tr-7", Title: "Seven", Artist: "Sevenish", Duration: 90 * time.Second},
			CanPlay: true, CanPause: true, CanNext: true, CanPrevious: true,
			Volume:   40,
			Position: 3 * time.Second,
		},
	)
	srv.Update()

	var sig *dbus.Signal
	select {
	case sig = <-signals:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no PropertiesChanged signal arrived")
	}
	require.Equal(t, ifaceProps+".PropertiesChanged", sig.Name)
	iface, changed := sig.Body[0].(string), sig.Body[1].(map[string]dbus.Variant)
	assert.Equal(t, ifacePlayer, iface)
	assert.Equal(t, "Playing", changed["PlaybackStatus"].Value())
	meta := changed["Metadata"].Value().(map[string]dbus.Variant)
	assert.Equal(t, "Seven", meta["xesam:title"].Value())
	assert.NotContains(t, changed, "Position", "Position must never be signalled")

	// A second update with only the position moved emits nothing.
	ctrl.set(
		Status{
			State:   Playing,
			Track:   Track{ID: "tr-7", Title: "Seven", Artist: "Sevenish", Duration: 90 * time.Second},
			CanPlay: true, CanPause: true, CanNext: true, CanPrevious: true,
			Volume:   40,
			Position: 4 * time.Second,
		},
	)
	srv.Update()
	select {
	case sig := <-signals:
		require.FailNowf(t, "unexpected extra signal", "%v %v", sig.Name, sig.Body)
	case <-time.After(300 * time.Millisecond):
	}

	// Every published property is read-only.
	err = obj.Call(ifaceProps+".Set", 0, ifacePlayer, "Volume", dbus.MakeVariant(0.5)).Err
	require.Error(t, err)
	derr, ok := errors.AsType[dbus.Error](err)
	require.True(t, ok, "Set on Volume = %v, want a dbus error", err)
	assert.Equal(t, "org.freedesktop.DBus.Error.PropertyReadOnly", derr.Name)

	// Close releases the name.
	srv.Close()
	waitFor(
		t,
		"name released",
		func() bool {
			var has bool
			if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, name).Store(&has); err != nil {
				return false
			}
			return !has
		},
	)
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
	require.FailNowf(t, "timed out", "waiting for %s", what)
}
