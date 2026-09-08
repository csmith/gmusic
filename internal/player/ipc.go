package player

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"time"
)

// ipcConn is the JSON message transport to the mpv process. The production
// implementation speaks newline-delimited JSON over a unix socket; tests
// inject an in-memory transport.
type ipcConn interface {
	// Send writes one complete JSON message (framing, e.g. the trailing
	// newline, is added by the implementation).
	Send(ctx context.Context, b []byte) error
	// Recv receives the next message (either a command reply or an event).
	Recv(ctx context.Context) ([]byte, error)
	Close() error
}

// ipcMsg is a superset of all mpv JSON IPC messages: command replies
// (request_id set, event empty) and events (event set).
type ipcMsg struct {
	Event     string          `json:"event"`
	RequestID uint64          `json:"request_id"`
	Error     string          `json:"error"`
	Data      json.RawMessage `json:"data"`
	// property-change fields
	ID   uint64 `json:"id"`
	Name string `json:"name"`
	// end-file fields
	Reason    string `json:"reason"`
	FileError string `json:"file_error"`
}

// unixIPC is the production ipcConn over a unix domain socket.
type unixIPC struct {
	c   net.Conn
	wmu sync.Mutex
	dec *json.Decoder
}

// unixDialer dials the mpv IPC socket. It is the default ipcDialer seam.
func unixDialer(ctx context.Context, socket string) (ipcConn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	return &unixIPC{c: c, dec: json.NewDecoder(c)}, nil
}

func (u *unixIPC) Send(ctx context.Context, b []byte) error {
	u.wmu.Lock()
	defer u.wmu.Unlock()
	if dl, ok := ctx.Deadline(); ok {
		_ = u.c.SetWriteDeadline(dl)
	} else {
		_ = u.c.SetWriteDeadline(time.Time{})
	}
	buf := make([]byte, 0, len(b)+1)
	buf = append(buf, b...)
	buf = append(buf, '\n')
	_, err := u.c.Write(buf)
	return err
}

// Recv blocks until the next complete message arrives. Cancellation is
// handled by closing the connection (Close), which unblocks the read with an
// error; a ctx deadline is honoured when set.
func (u *unixIPC) Recv(ctx context.Context) ([]byte, error) {
	if dl, ok := ctx.Deadline(); ok {
		_ = u.c.SetReadDeadline(dl)
	} else {
		_ = u.c.SetReadDeadline(time.Time{})
	}
	var raw json.RawMessage
	if err := u.dec.Decode(&raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func (u *unixIPC) Close() error { return u.c.Close() }
