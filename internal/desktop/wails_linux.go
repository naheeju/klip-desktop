//go:build desktop && linux && cgo

package desktop

import (
	"context"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// ServiceStartup binds desktop calls to the application lifetime.
func (s *Service) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	s.setContext(ctx)
	if starter, ok := s.backend.(interface{ Start(context.Context) error }); ok {
		return starter.Start(ctx)
	}
	return nil
}

// ServiceShutdown detaches the Wails context and closes lifecycle-aware
// backends. The backend is started here rather than before app.Run so Wails can
// acquire its single-instance lock before the daemon binds the LAN port.
func (s *Service) ServiceShutdown() error {
	s.setContext(context.Background())
	if closer, ok := s.backend.(interface{ Close() error }); ok {
		return closer.Close()
	}
	return nil
}
