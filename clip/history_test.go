package clip

import (
	"context"
	"fmt"
	"testing"

	"github.com/naheeju/klip-desktop/domain"
)

func textItem(t *testing.T, value string) domain.ClipItem {
	t.Helper()
	item, err := domain.NewClipItem(domain.ClipText, []byte(value))
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func pngItem(t *testing.T, size int, fill byte) domain.ClipItem {
	t.Helper()
	payload := make([]byte, size)
	copy(payload, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	for i := 8; i < len(payload); i++ {
		payload[i] = fill
	}
	item, err := domain.NewClipItem(domain.ClipImage, payload)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestHistoryDeduplicatesAndMovesToTop(t *testing.T) {
	history := NewHistory()
	first := textItem(t, "alpha")
	second := textItem(t, "beta")
	history.Add(first, "phone")
	history.Add(second, "laptop")
	before := history.List("")
	if len(before) != 2 || before[0].Preview != "beta" || before[1].Preview != "alpha" {
		t.Fatalf("unexpected initial order: %+v", before)
	}
	history.Add(first, "laptop")
	after := history.List("")
	if len(after) != 2 || after[0].Preview != "alpha" || after[0].Source != "laptop" {
		t.Fatalf("duplicate was not moved to top: %+v", after)
	}
	if after[0].ID != before[1].ID {
		t.Fatalf("duplicate should retain ID: got %q want %q", after[0].ID, before[1].ID)
	}
}

func TestHistoryKeepsFiftyEntriesAndFilters(t *testing.T) {
	history := NewHistory()
	for i := 0; i < 60; i++ {
		history.Add(textItem(t, fmt.Sprintf("clip-%d", i)), "phone")
	}
	entries := history.List("")
	if len(entries) != MaxHistoryEntries {
		t.Fatalf("got %d entries, want %d", len(entries), MaxHistoryEntries)
	}
	if entries[0].Preview != "clip-59" || entries[len(entries)-1].Preview != "clip-10" {
		t.Fatalf("unexpected bounded history range: first=%q last=%q", entries[0].Preview, entries[len(entries)-1].Preview)
	}
	if got := history.List("image"); len(got) != 0 {
		t.Fatalf("image filter returned %d items", len(got))
	}
	if got := history.List("text"); len(got) != MaxHistoryEntries {
		t.Fatalf("text filter returned %d items", len(got))
	}
}

func TestHistoryImageBudgetEvictsOldestImages(t *testing.T) {
	history := NewHistory()
	const size = 24 << 20
	for i := 0; i < 3; i++ {
		history.Add(pngItem(t, size, byte(i+1)), "phone")
	}
	entries := history.List("image")
	if len(entries) != 2 {
		t.Fatalf("got %d images, want 2 under 48 MiB", len(entries))
	}
	if entries[0].Size+entries[1].Size > MaxHistoryImageBytes {
		t.Fatalf("retained images use %d bytes", entries[0].Size+entries[1].Size)
	}
	if _, err := history.Get(entries[0].ID); err != nil {
		t.Fatalf("newest image missing: %v", err)
	}
	if _, err := history.Get("1"); err == nil {
		t.Fatal("oldest image should have been evicted")
	}
}

func TestHistoryContentLoadsImageOnlyOnDemand(t *testing.T) {
	history := NewHistory()
	item := pngItem(t, 64, 0x7)
	history.Add(item, "laptop")
	entries := history.List("")
	if len(entries) != 1 || entries[0].Preview != "" {
		t.Fatalf("image list leaked preview: %+v", entries)
	}
	content, err := history.Get(entries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(content.ImageDataURL) < 32 || content.Text != "" {
		t.Fatalf("unexpected image content: %+v", content)
	}
}

type historyTestWriter struct{ writes int }

func (w *historyTestWriter) Write(_ context.Context, _ domain.ClipItem) error { w.writes++; return nil }

func TestServiceReceiveAndCopyHistoryMovesCopiedItemToTop(t *testing.T) {
	writer := &historyTestWriter{}
	service := NewService(writer, nil, NewDeduper(DefaultDedupWindow), nil)
	service.EnableHistory()
	older := textItem(t, "clipboard secret")
	newer := textItem(t, "newer clip")
	if _, err := service.Receive(context.Background(), older); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Receive(context.Background(), newer); err != nil {
		t.Fatal(err)
	}
	entries := service.HistoryEntries("")
	if len(entries) != 2 || entries[1].Source != "phone" {
		t.Fatalf("unexpected receive history: %+v", entries)
	}
	olderID := entries[1].ID
	if err := service.CopyHistory(context.Background(), olderID); err != nil {
		t.Fatal(err)
	}
	if writer.writes != 3 {
		t.Fatalf("writer called %d times, want 3", writer.writes)
	}
	entries = service.HistoryEntries("")
	if len(entries) != 2 || entries[0].ID != olderID || entries[0].Source != "laptop" {
		t.Fatalf("copied item was not moved to top: %+v", entries)
	}
}

func TestServiceHistoryIsOptIn(t *testing.T) {
	writer := &historyTestWriter{}
	service := NewService(writer, nil, NewDeduper(DefaultDedupWindow), nil)
	if service.history != nil {
		t.Fatal("headless service should not retain clipboard history by default")
	}
	if _, err := service.Receive(context.Background(), textItem(t, "sensitive clipboard")); err != nil {
		t.Fatal(err)
	}
	if service.history != nil {
		t.Fatal("receiving a clip unexpectedly enabled history")
	}
}
