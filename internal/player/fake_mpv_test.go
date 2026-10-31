package player

import (
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// fakeProcess stands in for the mpv executable in unit tests.
type fakeProcess struct {
	mu   sync.Mutex
	done chan struct{}
}

func newFakeProcess() *fakeProcess { return &fakeProcess{done: make(chan struct{})} }

func (f *fakeProcess) Stop() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	select {
	case <-f.done:
	default:
		close(f.done)
	}
	return nil
}

func (f *fakeProcess) Done() <-chan struct{} { return f.done }

func (f *fakeProcess) exit() { _ = f.Stop() }

// fakeMPV emulates the subset of the mpv JSON IPC protocol the player uses.
// It serves one connection (in-memory net.Pipe in unit tests, a real unix
// socket in the dialer test).
type fakeMPV struct {
	conn net.Conn
	enc  *json.Encoder

	mu           sync.Mutex
	pause        bool
	pauseSets    int // number of set_property pause commands, toggles included
	volume       float64
	duration     float64
	current      string
	loaded       bool
	loadedCount  int
	autoLoad     bool
	slowBuffer   bool   // when set, file-loaded is not followed by demuxer-cache-idle
	failLoadfile string // when set, loadfile replies with this error text
	failSetPause string // when set, set_property pause replies with this error text and applies nothing
	failDuration bool   // when set, get_property duration replies "property unavailable"
	loads        []string
	stops        int // number of stop commands received
	seeks        []float64
	observed     map[uint64]string
	stopped      chan struct{}
	once         sync.Once
	gate         chan struct{} // non-nil while command replies are held
}

func newFakeMPV(t *testing.T) (*fakeMPV, net.Conn) {
	t.Helper()
	server, client := net.Pipe()
	return newFakeMPVServing(t, server, true), client
}

// newFakeMPVServing serves the fake protocol on an established connection.
// registerCleanup must only be true from the test goroutine.
func newFakeMPVServing(t *testing.T, conn net.Conn, registerCleanup bool) *fakeMPV {
	t.Helper()
	f := &fakeMPV{
		conn:     conn,
		enc:      json.NewEncoder(conn),
		autoLoad: true,
		duration: 180,
		observed: make(map[uint64]string),
		stopped:  make(chan struct{}),
		volume:   100,
	}
	go func() {
		defer f.once.Do(func() { close(f.stopped) })
		f.serve()
	}()
	if registerCleanup {
		t.Cleanup(func() { f.closeAndWait(t) })
	}
	return f
}

// SetSlowBuffer stops loads from reporting the demuxer cache idle on their
// own, holding streams in the still-buffering state until Buffered.
func (f *fakeMPV) SetSlowBuffer(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slowBuffer = v
}

// Buffered reports the current file's demuxer cache as idle (fully read).
func (f *fakeMPV) Buffered() { f.property(obsDemuxIdle, "demuxer-cache-idle", true) }

// LoadedCount reports how many file-loaded events the fake has emitted.
// State.Index flips before a replacement file is confirmed; this does not.
func (f *fakeMPV) LoadedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loadedCount
}

// SetAutoLoad turns the automatic file-loaded emission after loadfile on
// or off, letting tests hold a load in the accepted-but-not-loaded state.
func (f *fakeMPV) SetAutoLoad(v bool) {
	f.mu.Lock()
	f.autoLoad = v
	f.mu.Unlock()
}

// SetFailSetPause makes set_property pause fail with msg, leaving the
// property untouched; "" restores normal behaviour.
func (f *fakeMPV) SetFailSetPause(msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failSetPause = msg
}

// SetDuration sets the duration reported by get_property and file-loaded.
// Non-positive values stand in for an invalid duration (JSON has no NaN).
func (f *fakeMPV) SetDuration(v float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.duration = v
}

// SetFailDuration makes get_property duration reply "property unavailable",
// as real mpv does before a file is loaded.
func (f *fakeMPV) SetFailDuration(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failDuration = v
}

// LoadNow emits the file-loaded sequence for the current file on demand,
// the manual counterpart of SetAutoLoad(false).
func (f *fakeMPV) LoadNow() { f.fileLoaded() }

// EndFile makes the fake emit an end-file event with the given reason.
func (f *fakeMPV) EndFile(reason string) {
	f.emit(map[string]any{"event": "end-file", "reason": reason})
}

// TimePos emits a time-pos property change.
func (f *fakeMPV) TimePos(v float64) { f.property(obsTimePos, "time-pos", v) }

// StopCount reports how many stop commands the fake has received.
func (f *fakeMPV) StopCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stops
}

// LoadFiles returns a copy of the targets passed to loadfile, in order.
func (f *fakeMPV) LoadFiles() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.loads))
	copy(out, f.loads)
	return out
}

// Seeks returns a copy of the absolute seek targets issued so far, in order.
func (f *fakeMPV) Seeks() []float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]float64(nil), f.seeks...)
}

func (f *fakeMPV) Paused() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pause
}

// PauseSets reports how many set_property pause commands arrived.
func (f *fakeMPV) PauseSets() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pauseSets
}

func (f *fakeMPV) Volume() float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.volume
}

func (f *fakeMPV) closeAndWait(t *testing.T) {
	t.Helper()
	f.conn.Close()
	select {
	case <-f.stopped:
	case <-time.After(3 * time.Second):
		assert.Fail(t, "fake mpv serve loop did not exit")
	}
}

func (f *fakeMPV) serve() {
	dec := json.NewDecoder(f.conn)
	for {
		var m struct {
			Command   []any  `json:"command"`
			RequestID uint64 `json:"request_id"`
		}
		if err := dec.Decode(&m); err != nil {
			return
		}
		if len(m.Command) == 0 {
			continue
		}
		f.handle(m.Command, m.RequestID)
	}
}

func (f *fakeMPV) handle(cmd []any, id uint64) {
	name, _ := cmd[0].(string)
	switch name {
	case "loadfile":
		f.handleLoadfile(cmd, id)
	case "set_property":
		f.handleSetProperty(cmd, id)
	case "observe_property":
		if len(cmd) >= 3 {
			oid, _ := cmd[1].(float64)
			oname, _ := cmd[2].(string)
			f.mu.Lock()
			f.observed[uint64(oid)] = oname
			f.mu.Unlock()
			f.emitCurrent(uint64(oid), oname)
		}
		f.reply(id, nil, "success")
	case "stop":
		f.mu.Lock()
		f.current = ""
		f.loaded = false
		f.stops++
		f.mu.Unlock()
		f.reply(id, nil, "success")
		f.emit(map[string]any{"event": "end-file", "reason": "stop"})
		f.emit(map[string]any{"event": "idle"})
	case "seek":
		pos := 0.0
		if len(cmd) > 1 {
			pos = toFloat(cmd[1])
		}
		f.mu.Lock()
		f.seeks = append(f.seeks, pos)
		f.mu.Unlock()
		f.property(obsTimePos, "time-pos", pos)
		f.reply(id, nil, "success")
	case "get_property":
		f.handleGetProperty(cmd, id)
	default:
		f.reply(id, nil, "unknown command")
	}
}

func (f *fakeMPV) handleLoadfile(cmd []any, id uint64) {
	target := ""
	if len(cmd) > 1 {
		target, _ = cmd[1].(string)
	}
	f.mu.Lock()
	f.loads = append(f.loads, target)
	fail := f.failLoadfile
	prev, prevLoaded := f.current, f.loaded
	f.current = target
	f.mu.Unlock()
	if fail != "" {
		f.reply(id, nil, fail)
		return
	}
	if prev != "" && prevLoaded {
		f.emit(map[string]any{"event": "end-file", "reason": "stop"})
	}
	f.reply(id, nil, "success")
	f.mu.Lock()
	auto := f.autoLoad
	f.mu.Unlock()
	if auto {
		f.fileLoaded()
	}
}

func (f *fakeMPV) handleSetProperty(cmd []any, id uint64) {
	if len(cmd) >= 3 {
		prop, _ := cmd[1].(string)
		f.mu.Lock()
		failPause := prop == "pause" && f.failSetPause != ""
		failMsg := f.failSetPause
		f.mu.Unlock()
		if failPause {
			// Real mpv leaves the property untouched when it rejects.
			f.reply(id, nil, failMsg)
			return
		}
		f.applyProperty(prop, cmd[2])
		if prop == "pause" {
			f.mu.Lock()
			f.pauseSets++
			f.mu.Unlock()
		}
	}
	f.reply(id, nil, "success")
}

func (f *fakeMPV) handleGetProperty(cmd []any, id uint64) {
	name := ""
	if len(cmd) > 1 {
		name, _ = cmd[1].(string)
	}
	f.mu.Lock()
	var data any
	ok := false
	switch name {
	case "duration":
		data, ok = f.duration, true
	}
	fail := ok && f.failDuration
	f.mu.Unlock()
	if !ok || fail {
		f.reply(id, nil, "property unavailable")
		return
	}
	f.reply(id, data, "success")
}

func (f *fakeMPV) applyProperty(prop string, val any) {
	switch prop {
	case "pause":
		b, _ := val.(bool)
		f.mu.Lock()
		f.pause = b
		f.mu.Unlock()
		f.property(obsPause, "pause", b)
	case "volume":
		fl := toFloat(val)
		f.mu.Lock()
		f.volume = fl
		f.mu.Unlock()
		f.property(obsVolume, "volume", fl)
	}
}

// emitCurrent mirrors real mpv, which reports observed properties right away.
func (f *fakeMPV) emitCurrent(id uint64, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch name {
	case "pause":
		f.propertyLocked(id, name, f.pause)
	case "volume":
		f.propertyLocked(id, name, f.volume)
	case "duration":
		if f.duration > 0 {
			f.propertyLocked(id, name, f.duration)
		}
	}
}

func (f *fakeMPV) fileLoaded() {
	f.mu.Lock()
	f.loaded = true
	f.loadedCount++
	dur := f.duration
	slow := f.slowBuffer
	f.mu.Unlock()
	f.emit(map[string]any{"event": "file-loaded"})
	if dur > 0 {
		f.property(obsDuration, "duration", dur)
	}
	f.property(obsTimePos, "time-pos", 0.0)
	if !slow {
		f.Buffered()
	}
}

// holdReplies makes the fake withhold command replies until releaseReplies,
// letting tests hold a command round-trip open while events arrive.
func (f *fakeMPV) holdReplies() {
	f.mu.Lock()
	if f.gate == nil {
		f.gate = make(chan struct{})
	}
	f.mu.Unlock()
}

// releaseReplies flushes all held replies.
func (f *fakeMPV) releaseReplies() {
	f.mu.Lock()
	g := f.gate
	f.gate = nil
	f.mu.Unlock()
	if g != nil {
		close(g)
	}
}

func (f *fakeMPV) waitGate() {
	f.mu.Lock()
	g := f.gate
	f.mu.Unlock()
	if g == nil {
		return
	}
	select {
	case <-g:
	case <-time.After(3 * time.Second):
	}
}

func (f *fakeMPV) write(m map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = f.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := f.enc.Encode(m); err != nil {
		return // the player hung up; serve exits on its own
	}
}

func (f *fakeMPV) reply(id uint64, data any, errStr string) {
	f.waitGate()
	f.write(map[string]any{"data": data, "request_id": id, "error": errStr})
}

func (f *fakeMPV) emit(m map[string]any) { f.write(m) }

func (f *fakeMPV) property(id uint64, name string, data any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.propertyLocked(id, name, data)
}

// propertyLocked requires f.mu held.
func (f *fakeMPV) propertyLocked(id uint64, name string, data any) {
	_ = f.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	err := f.enc.Encode(
		map[string]any{
			"event": "property-change",
			"id":    id,
			"name":  name,
			"data":  data,
		},
	)
	if err != nil {
		return // the player hung up; serve exits on its own
	}
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	default:
		return 0
	}
}
