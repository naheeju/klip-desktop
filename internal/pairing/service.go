// Package pairing decides which devices may connect: it pairs new ones with a
// one-time token and recognises paired ones by their secret.
//
// Like every adapter it imports no other adapter; what it needs is declared
// here and wired together in main.
package pairing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/naheeju/klip-desktop/domain"
)

// Store persists paired devices.
type Store interface {
	Find(ctx context.Context, id string) (domain.Device, error)
	Save(ctx context.Context, d domain.Device) error
}

// Secrets generates and checks device secrets.
type Secrets interface {
	New() (string, error)
	Hash(secret string) string
	Verify(secret, hash string) bool
}

// Token is a one-time pairing token.
type Token interface {
	Consume(candidate string) bool
}

// ErrPairingAlreadyActive means a pairing window is already accepting a new
// device. Cancel it explicitly before starting another one.
var ErrPairingAlreadyActive = errors.New("pairing: a pairing window is already active")

type pairingWindow struct {
	token   Token
	confirm Confirm
}

// Confirm asks the user whether to accept a new device.
type Confirm func(ctx context.Context, name string) bool

// maxNameRunes keeps a device name to one tidy line.
const maxNameRunes = 40

// Service authenticates devices. Pairing can be enabled and disabled while
// the WebSocket server is running. The pairing window is protected separately
// from device storage so ordinary reconnects are not blocked by UI changes.
type Service struct {
	store   Store
	secrets Secrets

	pairMu  sync.RWMutex
	pairing *pairingWindow
}

// NewService wires a Service.
func NewService(store Store, secrets Secrets) *Service {
	return &Service{store: store, secrets: secrets}
}

// StartPairing opens a pairing window while the server is running. A token is
// consumed once and is also responsible for enforcing its own expiry.
func (s *Service) StartPairing(token Token, confirm Confirm) error {
	if token == nil || confirm == nil {
		return errors.New("pairing: token and confirm are required")
	}
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	if s.pairing != nil {
		return ErrPairingAlreadyActive
	}
	s.pairing = &pairingWindow{token: token, confirm: confirm}
	return nil
}

// CancelPairing closes the active pairing window. A handshake that has already
// consumed the token is rejected at the persistence boundary if cancellation
// wins the race; new handshakes are rejected immediately.
func (s *Service) CancelPairing() {
	s.pairMu.Lock()
	s.pairing = nil
	s.pairMu.Unlock()
}

// PairingActive reports whether a pairing window is currently open.
func (s *Service) PairingActive() bool {
	s.pairMu.RLock()
	defer s.pairMu.RUnlock()
	return s.pairing != nil
}

// Authenticate accepts a paired device, or pairs a new one. A non-empty secret
// is returned only for a newly paired device.
func (s *Service) Authenticate(ctx context.Context, c domain.Credentials) (string, error) {
	if c.DeviceID == "" {
		return "", fmt.Errorf("%w: missing device_id", domain.ErrUnauthorized)
	}
	if c.Token != "" {
		return s.pair(ctx, c)
	}

	d, err := s.store.Find(ctx, c.DeviceID)
	switch {
	case errors.Is(err, domain.ErrDeviceNotFound):
		return "", fmt.Errorf("%w: not paired", domain.ErrUnauthorized)
	case err != nil:
		return "", fmt.Errorf("find device: %w", err)
	case c.Secret == "" || !s.secrets.Verify(c.Secret, d.SecretHash):
		return "", fmt.Errorf("%w: wrong secret", domain.ErrUnauthorized)
	}
	return "", nil
}

func (s *Service) pair(ctx context.Context, c domain.Credentials) (string, error) {
	// Consume while holding the service lock so CancelPairing cannot race with
	// a new handshake between reading the active token and consuming it.
	s.pairMu.RLock()
	window := s.pairing
	if window == nil || !window.token.Consume(c.Token) {
		s.pairMu.RUnlock()
		return "", fmt.Errorf("%w: invalid, inactive or expired pairing token", domain.ErrUnauthorized)
	}
	confirm := window.confirm
	s.pairMu.RUnlock()

	name := cleanName(c.Name)
	if !confirm(ctx, name) {
		return "", fmt.Errorf("%w: pairing declined", domain.ErrUnauthorized)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	secret, err := s.secrets.New()
	if err != nil {
		return "", err
	}

	// Re-check the same window immediately before persistence. Holding the
	// write lock through Save makes CancelPairing linearizable with the commit:
	// cancellation either wins before the save, or pairing completes first.
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	if s.pairing != window {
		return "", fmt.Errorf("%w: pairing was cancelled", domain.ErrUnauthorized)
	}
	if err := s.store.Save(ctx, domain.Device{
		ID:         c.DeviceID,
		Name:       name,
		SecretHash: s.secrets.Hash(secret),
		PairedAt:   time.Now().UTC(),
	}); err != nil {
		return "", fmt.Errorf("save device: %w", err)
	}
	// A token can pair only one device. Closing the window here avoids leaving
	// a consumed QR active after a successful handshake.
	s.pairing = nil
	return secret, nil
}

// cleanName makes a name chosen by the peer safe to print on a terminal, where
// control characters could rewrite the very prompt the user is answering.
func cleanName(name string) string {
	runes := make([]rune, 0, maxNameRunes)
	for _, r := range name {
		if unicode.IsPrint(r) && len(runes) < maxNameRunes {
			runes = append(runes, r)
		}
	}
	if clean := strings.TrimSpace(string(runes)); clean != "" {
		return clean
	}
	return "unknown device"
}
