package clip

import (
	"context"

	"github.com/naheeju/klip-desktop/domain"
)

// ClipboardSource reports what other programs copy on this machine.
type ClipboardSource interface {
	// Watch calls onCopy for every new clip until ctx is cancelled. It must not
	// report clips that klip itself put on the clipboard, or they would echo.
	Watch(ctx context.Context, onCopy func(domain.ClipItem)) error
}

// Publisher delivers a clip to the connected phones. Delivery is best effort.
type Publisher interface {
	Publish(ctx context.Context, item domain.ClipItem)
}

// Forward is the laptop-to-phone use case. It blocks until ctx is cancelled.
func Forward(ctx context.Context, src ClipboardSource, pub Publisher) error {
	return ForwardWithHistory(ctx, src, pub, nil)
}

// HistoryRecorder optionally records clips copied locally before they are
// forwarded to paired phones.
type HistoryRecorder interface{ RecordLocal(domain.ClipItem) }

// ForwardWithHistory forwards local clipboard changes and records metadata plus
// payload in the same bounded RAM-only history used for received clips.
func ForwardWithHistory(ctx context.Context, src ClipboardSource, pub Publisher, history HistoryRecorder) error {
	return src.Watch(ctx, func(item domain.ClipItem) {
		if history != nil {
			history.RecordLocal(item)
		}
		pub.Publish(ctx, item)
	})
}
