// Package store keeps the paired devices in a JSON file.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/naheeju/klip-desktop/domain"
)

// File is a device store backed by one JSON file.
//
// It reads the file on every lookup, so a running daemon sees a device paired
// by another process without a restart.
type File struct {
	path string
	mu   sync.Mutex
}

// New returns a store that keeps its data in dir.
func New(dir string) *File {
	return &File{path: filepath.Join(dir, "devices.json")}
}

// Find returns the device with the given ID, or domain.ErrDeviceNotFound.
func (f *File) Find(_ context.Context, id string) (domain.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	devices, err := f.load()
	if err != nil {
		return domain.Device{}, err
	}
	d, ok := devices[id]
	if !ok {
		return domain.Device{}, domain.ErrDeviceNotFound
	}
	return d, nil
}

// List returns all paired devices, newest pair first. The returned slice is a
// snapshot and may be modified by the caller without affecting the store.
func (f *File) List(ctx context.Context) ([]domain.Device, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	devices, err := f.load()
	if err != nil {
		return nil, err
	}
	out := make([]domain.Device, 0, len(devices))
	for _, device := range devices {
		out = append(out, device)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PairedAt.Equal(out[j].PairedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].PairedAt.After(out[j].PairedAt)
	})
	return out, nil
}

// Delete removes a paired device. It is idempotent so UI retries are safe.
func (f *File) Delete(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	devices, err := f.load()
	if err != nil {
		return err
	}
	if _, ok := devices[id]; !ok {
		return nil
	}
	delete(devices, id)
	return f.save(devices)
}

// HasDevices reports whether at least one device is paired.
func (f *File) HasDevices(_ context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	devices, err := f.load()
	return len(devices) > 0, err
}

// Save adds d, replacing any device with the same ID.
func (f *File) Save(_ context.Context, d domain.Device) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	devices, err := f.load()
	if err != nil {
		return err
	}
	devices[d.ID] = d

	return f.save(devices)
}

func (f *File) save(devices map[string]domain.Device) error {
	data, err := json.MarshalIndent(devices, "", "  ")
	if err != nil {
		return fmt.Errorf("store: encode: %w", err)
	}
	// Write a temporary file and rename it over the old one, so a crash never
	// leaves a half-written device list. CreateTemp uses mode 0600.
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return fmt.Errorf("store: create directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), "devices-*.tmp")
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename

	_, werr := tmp.Write(data)
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	if err := errors.Join(werr, syncErr, closeErr); err != nil {
		return fmt.Errorf("store: write: %w", err)
	}
	if err := os.Rename(tmp.Name(), f.path); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	return nil
}

func (f *File) load() (map[string]domain.Device, error) {
	devices := map[string]domain.Device{}
	data, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return devices, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if err := json.Unmarshal(data, &devices); err != nil {
		return nil, fmt.Errorf("store: %s is corrupt: %w", f.path, err)
	}
	return devices, nil
}
