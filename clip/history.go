package clip

import (
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/naheeju/klip-desktop/domain"
)

const (
	// MaxHistoryEntries matches the Android history limit.
	MaxHistoryEntries = 50
	// MaxHistoryImageBytes bounds the total image payload retained in RAM.
	MaxHistoryImageBytes   = 48 << 20
	maxHistoryPreviewRunes = 180
)

// HistoryEntry is safe to send to the desktop UI. It contains only metadata
// and a short text preview; image bytes are loaded on demand.
type HistoryEntry struct {
	ID       string          `json:"id"`
	Type     domain.ClipType `json:"type"`
	MIME     string          `json:"mime"`
	Size     int             `json:"size"`
	Preview  string          `json:"preview,omitempty"`
	Source   string          `json:"source"`
	CopiedAt time.Time       `json:"copiedAt"`
}

// HistoryContent is returned only when the user expands a history row.
type HistoryContent struct {
	ID           string `json:"id"`
	Text         string `json:"text,omitempty"`
	ImageDataURL string `json:"imageDataUrl,omitempty"`
}

type historyRecord struct {
	HistoryEntry
	item domain.ClipItem
}

// History is an in-memory, bounded clipboard history. It never writes clip
// content to disk and returns immutable snapshots to callers.
type History struct {
	mu         sync.RWMutex
	nextID     uint64
	entries    []historyRecord // newest first
	imageBytes int
}

func NewHistory() *History { return &History{entries: make([]historyRecord, 0, MaxHistoryEntries)} }

// Add inserts an item at the top. Duplicate content moves to the top instead
// of creating another row. source must be "phone" or "laptop".
func (h *History) Add(item domain.ClipItem, source string) {
	if h == nil {
		return
	}
	if source != "laptop" {
		source = "phone"
	}
	now := time.Now().UTC()
	payload := append([]byte(nil), item.Payload()...)
	owned, err := domain.NewClipItem(item.Type(), payload)
	if err != nil {
		return
	}
	preview := ""
	if item.Type() == domain.ClipText {
		preview = truncateRunes(string(payload), maxHistoryPreviewRunes)
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	// Content identity includes type and hash. Keep the newest source/time and
	// retain the original ID so a row expanded by the UI remains addressable.
	for i := range h.entries {
		if h.entries[i].Type == item.Type() && h.entries[i].item.Hash() == item.Hash() {
			record := h.entries[i]
			if record.Type == domain.ClipImage {
				h.imageBytes -= record.Size
			}
			copy(h.entries[1:i+1], h.entries[0:i])
			record.item = owned
			record.MIME = item.MIME()
			record.Size = item.Size()
			record.Preview = preview
			record.Source = source
			record.CopiedAt = now
			h.entries[0] = record
			if record.Type == domain.ClipImage {
				h.imageBytes += record.Size
			}
			h.trimLocked()
			return
		}
	}

	h.nextID++
	record := historyRecord{HistoryEntry: HistoryEntry{
		ID: fmt.Sprintf("%d", h.nextID), Type: item.Type(), MIME: item.MIME(),
		Size: item.Size(), Preview: preview, Source: source, CopiedAt: now,
	}, item: owned}
	h.entries = append(h.entries, historyRecord{})
	copy(h.entries[1:], h.entries[:len(h.entries)-1])
	h.entries[0] = record
	if record.Type == domain.ClipImage {
		h.imageBytes += record.Size
	}
	h.trimLocked()
}

func (h *History) trimLocked() {
	for len(h.entries) > MaxHistoryEntries {
		last := h.entries[len(h.entries)-1]
		if last.Type == domain.ClipImage {
			h.imageBytes -= last.Size
		}
		h.entries = h.entries[:len(h.entries)-1]
	}
	// Keep the newest entry even if it alone exceeds the budget (domain's
	// per-image ceiling is 25 MiB, so this is primarily defensive). Evict the
	// oldest image entries until the aggregate image budget is satisfied.
	for h.imageBytes > MaxHistoryImageBytes {
		removed := false
		for i := len(h.entries) - 1; i >= 1; i-- {
			if h.entries[i].Type != domain.ClipImage {
				continue
			}
			h.imageBytes -= h.entries[i].Size
			copy(h.entries[i:], h.entries[i+1:])
			h.entries = h.entries[:len(h.entries)-1]
			removed = true
			break
		}
		if !removed {
			break
		}
	}
}

func (h *History) List(filter string) []HistoryEntry {
	if h == nil {
		return []HistoryEntry{}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]HistoryEntry, 0, len(h.entries))
	for _, record := range h.entries {
		if filter == "text" && record.Type != domain.ClipText || filter == "image" && record.Type != domain.ClipImage {
			continue
		}
		out = append(out, record.HistoryEntry)
	}
	return out
}

func (h *History) Get(id string) (HistoryContent, error) {
	if h == nil {
		return HistoryContent{}, ErrHistoryItemNotFound
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, record := range h.entries {
		if record.ID != id {
			continue
		}
		content := HistoryContent{ID: id}
		if record.Type == domain.ClipText {
			content.Text = string(record.item.Payload())
		} else {
			content.ImageDataURL = "data:" + record.MIME + ";base64," + base64.StdEncoding.EncodeToString(record.item.Payload())
		}
		return content, nil
	}
	return HistoryContent{}, ErrHistoryItemNotFound
}

func (h *History) item(id string) (domain.ClipItem, error) {
	if h == nil {
		return domain.ClipItem{}, ErrHistoryItemNotFound
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, record := range h.entries {
		if record.ID == id {
			payload := append([]byte(nil), record.item.Payload()...)
			return domain.NewClipItem(record.Type, payload)
		}
	}
	return domain.ClipItem{}, ErrHistoryItemNotFound
}

func truncateRunes(value string, max int) string {
	if utf8.RuneCountInString(value) <= max {
		return value
	}
	runes := []rune(value)
	return strings.TrimSpace(string(runes[:max])) + "…"
}
