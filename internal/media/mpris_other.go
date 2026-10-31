//go:build !linux

package media

import "log/slog"

// dbusService is inert off Linux, where there is no MPRIS.
type dbusService struct{}

// newService returns nil: Server then no-ops on every method.
func newService(identity string, ctrl Controller, log *slog.Logger) *dbusService {
	return nil
}

func (s *dbusService) start()  {}
func (s *dbusService) update() {}
func (s *dbusService) close()  {}

func (s *dbusService) active() bool { return false }
