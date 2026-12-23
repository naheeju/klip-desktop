//go:build desktop && linux && cgo

package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/naheeju/klip-desktop/internal/desktop"
)

// runtimeBackend defers opening the clipboard and listen socket until Wails
// has entered its single-instance lifecycle. This prevents a second launch
// from racing the primary process for :8787 before Wails can forward it.
type runtimeBackend struct {
	mu      sync.RWMutex
	logger  *slog.Logger
	runtime *desktopRuntime
}

func newRuntimeBackend(logger *slog.Logger) *runtimeBackend {
	return &runtimeBackend{logger: logger}
}

func (b *runtimeBackend) Start(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.runtime != nil {
		return nil
	}
	migrateLegacyAutostart(b.logger)
	runtime, err := newDesktopRuntime(ctx, b.logger)
	if err != nil {
		return err
	}
	b.runtime = runtime
	return nil
}

func (b *runtimeBackend) Close() error {
	b.mu.Lock()
	runtime := b.runtime
	b.runtime = nil
	b.mu.Unlock()
	if runtime != nil {
		runtime.Close()
	}
	return nil
}

func (b *runtimeBackend) acquire() (*desktopRuntime, func(), error) {
	b.mu.RLock()
	if b.runtime == nil {
		b.mu.RUnlock()
		return nil, nil, errors.New("desktop runtime is not running")
	}
	return b.runtime, b.mu.RUnlock, nil
}

func (b *runtimeBackend) State(ctx context.Context) (desktop.State, error) {
	runtime, release, err := b.acquire()
	if err != nil {
		return desktop.State{}, err
	}
	defer release()
	return runtime.State(ctx)
}

func (b *runtimeBackend) StartPairing(ctx context.Context) (desktop.PairingCode, error) {
	runtime, release, err := b.acquire()
	if err != nil {
		return desktop.PairingCode{}, err
	}
	defer release()
	return runtime.StartPairing(ctx)
}

func (b *runtimeBackend) CancelPairing(ctx context.Context) error {
	runtime, release, err := b.acquire()
	if err != nil {
		return err
	}
	defer release()
	return runtime.CancelPairing(ctx)
}

func (b *runtimeBackend) ForgetDevice(ctx context.Context, id string) error {
	runtime, release, err := b.acquire()
	if err != nil {
		return err
	}
	defer release()
	return runtime.ForgetDevice(ctx, id)
}

func (b *runtimeBackend) ListHistory(ctx context.Context, filter string) ([]desktop.HistoryEntry, error) {
	runtime, release, err := b.acquire()
	if err != nil {
		return nil, err
	}
	defer release()
	return runtime.ListHistory(ctx, filter)
}

func (b *runtimeBackend) HistoryContent(ctx context.Context, id string) (desktop.HistoryContent, error) {
	runtime, release, err := b.acquire()
	if err != nil {
		return desktop.HistoryContent{}, err
	}
	defer release()
	return runtime.HistoryContent(ctx, id)
}

func (b *runtimeBackend) CopyHistory(ctx context.Context, id string) error {
	runtime, release, err := b.acquire()
	if err != nil {
		return err
	}
	defer release()
	return runtime.CopyHistory(ctx, id)
}

func (b *runtimeBackend) SetAutostart(ctx context.Context, enabled bool) error {
	runtime, release, err := b.acquire()
	if err != nil {
		return err
	}
	defer release()
	return runtime.SetAutostart(ctx, enabled)
}

var _ desktop.Backend = (*runtimeBackend)(nil)
var _ interface{ Start(context.Context) error } = (*runtimeBackend)(nil)
var _ interface{ Close() error } = (*runtimeBackend)(nil)
