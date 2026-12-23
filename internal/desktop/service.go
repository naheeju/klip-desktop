// Package desktop defines the UI-facing contract for the desktop adapter.
// It intentionally knows nothing about ws, pairing, store, or clipboard
// adapters; cmd/klip-desktop supplies the backend implementation.
package desktop

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrUnavailable is returned when the desktop backend has not started yet.
var ErrUnavailable = errors.New("desktop: backend unavailable")

// Backend is implemented by the composition root. It exposes use-case level
// operations, not transport or persistence details.
type Backend interface {
	State(ctx context.Context) (State, error)
	StartPairing(ctx context.Context) (PairingCode, error)
	CancelPairing(ctx context.Context) error
	ForgetDevice(ctx context.Context, id string) error
	ListHistory(ctx context.Context, filter string) ([]HistoryEntry, error)
	HistoryContent(ctx context.Context, id string) (HistoryContent, error)
	CopyHistory(ctx context.Context, id string) error
	SetAutostart(ctx context.Context, enabled bool) error
}

type State struct {
	Devices   []Device     `json:"devices"`
	Pairing   *PairingCode `json:"pairing,omitempty"`
	Listening bool         `json:"listening"`
	Address   string       `json:"address,omitempty"`
	Autostart bool         `json:"autostart"`
}

type Device struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	IP        string    `json:"ip,omitempty"`
	Connected bool      `json:"connected"`
	PairedAt  time.Time `json:"pairedAt"`
}

type PairingCode struct {
	ImageDataURL string    `json:"imageDataUrl"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

type HistoryEntry struct {
	ID       string    `json:"id"`
	Type     string    `json:"type"`
	MIME     string    `json:"mime"`
	Size     int       `json:"size"`
	Preview  string    `json:"preview,omitempty"`
	Source   string    `json:"source"`
	CopiedAt time.Time `json:"copiedAt"`
}

type HistoryContent struct {
	ID           string `json:"id"`
	Text         string `json:"text,omitempty"`
	ImageDataURL string `json:"imageDataUrl,omitempty"`
}

// Service is the only object exposed to the Wails frontend.
type Service struct {
	backend Backend
	mu      sync.RWMutex
	ctx     context.Context
}

func NewService(backend Backend) *Service {
	return &Service{backend: backend, ctx: context.Background()}
}

func (s *Service) currentContext() context.Context {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}

func (s *Service) setContext(ctx context.Context) {
	s.mu.Lock()
	s.ctx = ctx
	s.mu.Unlock()
}

func (s *Service) requireBackend() (Backend, error) {
	if s.backend == nil {
		return nil, ErrUnavailable
	}
	return s.backend, nil
}

func (s *Service) GetState() (State, error) {
	b, err := s.requireBackend()
	if err != nil {
		return State{}, err
	}
	return b.State(s.currentContext())
}

func (s *Service) StartPairing() (PairingCode, error) {
	b, err := s.requireBackend()
	if err != nil {
		return PairingCode{}, err
	}
	return b.StartPairing(s.currentContext())
}

func (s *Service) CancelPairing() error {
	b, err := s.requireBackend()
	if err != nil {
		return err
	}
	return b.CancelPairing(s.currentContext())
}

func (s *Service) ForgetDevice(id string) error {
	b, err := s.requireBackend()
	if err != nil {
		return err
	}
	return b.ForgetDevice(s.currentContext(), id)
}

func (s *Service) ListHistory(filter string) ([]HistoryEntry, error) {
	b, err := s.requireBackend()
	if err != nil {
		return nil, err
	}
	return b.ListHistory(s.currentContext(), filter)
}

func (s *Service) GetHistoryContent(id string) (HistoryContent, error) {
	b, err := s.requireBackend()
	if err != nil {
		return HistoryContent{}, err
	}
	return b.HistoryContent(s.currentContext(), id)
}

func (s *Service) CopyHistory(id string) error {
	b, err := s.requireBackend()
	if err != nil {
		return err
	}
	return b.CopyHistory(s.currentContext(), id)
}

func (s *Service) SetAutostart(enabled bool) error {
	b, err := s.requireBackend()
	if err != nil {
		return err
	}
	return b.SetAutostart(s.currentContext(), enabled)
}
