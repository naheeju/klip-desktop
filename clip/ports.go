// Package clip is the use-case layer: it decides what happens when a clip
// arrives, and delegates the actual I/O to the ports defined in this file.
package clip

import (
	"context"

	"github.com/naheeju/klip-desktop/domain"
)

// Ports are declared here, next to the code that consumes them, rather than
// next to their implementations. That is the idiomatic Go way to do dependency
// inversion: the use case states exactly what it needs, and adapters under
// internal/ satisfy it without this package ever importing them.

// ClipboardWriter puts a clip on the system clipboard.
//
// Implementations: X11 today (internal/clipboard/x11), Wayland later.
type ClipboardWriter interface {
	// Write replaces the current clipboard contents with item.
	//
	// It should return only once the clipboard has actually been updated, so the
	// caller can safely record success. It must honour ctx cancellation, since
	// implementations may shell out to an external tool that can hang.
	Write(ctx context.Context, item domain.ClipItem) error
}

// Notifier tells the user something happened, e.g. via a desktop notification.
//
// Notifications are strictly best effort: a failure here must never fail a
// clip. Implementations must not be handed clip content, only short summaries.
type Notifier interface {
	Notify(ctx context.Context, title, body string) error
}
