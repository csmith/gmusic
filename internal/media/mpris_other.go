//go:build !linux

package media

import "log/slog"

// MPRIS is a freedesktop/Linux facility; elsewhere the server is inert and
// the app builds unchanged. Everything still compiles so the UI wiring has
// one cross-platform API.

type dbusService struct{}

// newService returns nil: Server then no-ops on every method.
func newService(identity string, ctrl Controller, log *slog.Logger) *dbusService {
	return nil
}

func (s *dbusService) start()  {}
func (s *dbusService) update() {}
func (s *dbusService) close()  {}

func (s *dbusService) active() bool { return false }
