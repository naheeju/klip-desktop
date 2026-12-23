package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/naheeju/klip-desktop/domain"
)

func TestListSortedNewestFirstAndDeletePersists(t *testing.T) {
	ctx := context.Background()
	file := New(t.TempDir())
	older := domain.Device{ID: "older", Name: "Older", SecretHash: "never-expose", PairedAt: time.Unix(10, 0)}
	newer := domain.Device{ID: "newer", Name: "Newer", SecretHash: "also-secret", PairedAt: time.Unix(20, 0)}
	if err := file.Save(ctx, older); err != nil {
		t.Fatal(err)
	}
	if err := file.Save(ctx, newer); err != nil {
		t.Fatal(err)
	}
	devices, err := file.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 2 || devices[0].ID != "newer" || devices[1].ID != "older" {
		t.Fatalf("unexpected device order: %+v", devices)
	}
	if err := file.Delete(ctx, "newer"); err != nil {
		t.Fatal(err)
	}
	if err := file.Delete(ctx, "newer"); err != nil {
		t.Fatalf("repeat delete should be harmless: %v", err)
	}
	reopened := &File{path: file.path}
	devices, err = reopened.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].ID != "older" {
		t.Fatalf("delete was not persisted: %+v", devices)
	}
}

func TestListHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(t.TempDir()).List(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("List error = %v", err)
	}
}
