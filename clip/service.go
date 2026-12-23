package clip

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"unicode/utf8"

	"github.com/naheeju/klip-desktop/domain"
)

// Outcome describes what Receive did with a clip.
type Outcome int

const (
	// OutcomeWritten means the clip was placed on the clipboard.
	OutcomeWritten Outcome = iota + 1 // zero value is deliberately invalid
	// OutcomeDuplicate means an identical clip was just delivered and this one
	// was dropped. It is a success: the phone should still get its ack, or it
	// would keep retrying a clip that is already on the laptop.
	OutcomeDuplicate
)

func (o Outcome) String() string {
	switch o {
	case OutcomeWritten:
		return "written"
	case OutcomeDuplicate:
		return "duplicate"
	default:
		return "unknown"
	}
}

// Service is the heart of the daemon: clip in, clipboard updated.
type Service struct {
	// mu serialises check-duplicate / write / remember. Two phones (or one
	// phone with a double-firing observer) can deliver concurrently, and the
	// final clipboard content must be one whole clip, not an interleaving.
	mu sync.Mutex

	writer   ClipboardWriter
	notifier Notifier // may be nil: notifications are optional
	dedup    *Deduper
	log      *slog.Logger
	history  *History
}

// NewService wires a Service. notifier and log may be nil.
//
// A nil writer is a wiring bug in main, not a runtime condition, so it panics
// at startup instead of surfacing as a confusing nil dereference mid-request.
func NewService(w ClipboardWriter, n Notifier, d *Deduper, log *slog.Logger) *Service {
	if w == nil || d == nil {
		panic("clip: NewService requires a ClipboardWriter and a Deduper")
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{writer: w, notifier: n, dedup: d, log: log}
}

// EnableHistory opts into bounded, RAM-only history. Composition roots should
// call it only for runtimes that expose clipboard history to a user interface.
func (s *Service) EnableHistory() {
	if s.history == nil {
		s.history = NewHistory()
	}
}

// Receive puts item on the clipboard unless it is a recent duplicate.
//
// The returned Outcome is meaningful only when err is nil. A non-nil error
// means the clipboard was not updated and the caller should NOT ack, so the
// phone can retry.
func (s *Service) Receive(ctx context.Context, item domain.ClipItem) (Outcome, error) {
	outcome, err := s.write(ctx, item)
	if err != nil {
		return outcome, err
	}
	s.history.Add(item, "phone")
	if outcome == OutcomeDuplicate {
		return outcome, nil
	}

	// Notify after releasing the lock: spawning notify-send must not delay the
	// next clip, and a slow notification daemon is not our problem.
	s.notify(ctx, item)
	return outcome, nil
}

// write is the critical section: it runs under the lock.
func (s *Service) write(ctx context.Context, item domain.ClipItem) (Outcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.dedup.IsDuplicate(item.Hash()) {
		s.log.Debug("dropping duplicate clip",
			"type", item.Type(), "hash", shortHash(item.Hash()))
		return OutcomeDuplicate, nil
	}

	if err := s.writer.Write(ctx, item); err != nil {
		return 0, fmt.Errorf("write clipboard: %w", err)
	}
	s.dedup.Remember(item.Hash())

	// Clipboard content can be passwords. Log metadata only, never payload.
	s.log.Info("clip written",
		"type", item.Type(), "bytes", item.Size(), "hash", shortHash(item.Hash()))
	return OutcomeWritten, nil
}

// notify shows a short summary. Failures are logged and swallowed: the clip is
// already on the clipboard, which is all the user cares about.
func (s *Service) notify(ctx context.Context, item domain.ClipItem) {
	if s.notifier == nil || ctx.Err() != nil {
		return
	}
	title, body := summarize(item)
	if err := s.notifier.Notify(ctx, title, body); err != nil {
		s.log.Warn("notification failed", "err", err)
	}
}

// summarize builds notification text that is safe to display: sizes only,
// never the content itself. A notification can be read over a shoulder or end
// up in a notification history.
func summarize(item domain.ClipItem) (title, body string) {
	switch item.Type() {
	case domain.ClipImage:
		return "Gambar diterima", fmt.Sprintf("%d KB, siap ditempel", (item.Size()+1023)/1024)
	default:
		return "Teks diterima",
			fmt.Sprintf("%d karakter, siap ditempel", utf8.RuneCount(item.Payload()))
	}
}

// shortHash trims a hash to a log-friendly prefix.
func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// HistoryEntries returns metadata for the desktop history list.
func (s *Service) HistoryEntries(filter string) []HistoryEntry {
	return s.history.List(filter)
}

// HistoryContent returns a selected item. Image data is included only on demand.
func (s *Service) HistoryContent(id string) (HistoryContent, error) {
	return s.history.Get(id)
}

// RecordLocal records a clip copied on the laptop. The clip is retained only in RAM.
func (s *Service) RecordLocal(item domain.ClipItem) { s.history.Add(item, "laptop") }

// CopyHistory writes a selected history item back to the system clipboard.
func (s *Service) CopyHistory(ctx context.Context, id string) error {
	item, err := s.history.item(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writer.Write(ctx, item); err != nil {
		return fmt.Errorf("copy history item: %w", err)
	}
	s.dedup.Remember(item.Hash())
	s.history.Add(item, "laptop")
	return nil
}
