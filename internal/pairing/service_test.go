package pairing

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/naheeju/klip-desktop/domain"
)

type testStore struct {
	mu      sync.Mutex
	devices map[string]domain.Device
}

func (s *testStore) Find(_ context.Context, id string) (domain.Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devices[id]
	if !ok {
		return domain.Device{}, domain.ErrDeviceNotFound
	}
	return d, nil
}
func (s *testStore) Save(_ context.Context, d domain.Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.devices[d.ID] = d
	return nil
}

type testSecrets struct{}

func (testSecrets) New() (string, error)           { return "device-secret", nil }
func (testSecrets) Hash(value string) string       { return "hash:" + value }
func (testSecrets) Verify(value, hash string) bool { return "hash:"+value == hash }

type testToken struct {
	value string
	used  bool
}

func (t *testToken) Consume(candidate string) bool {
	if t.used || candidate != t.value {
		return false
	}
	t.used = true
	return true
}

func TestStartPairingAuthenticatesOneNewDevice(t *testing.T) {
	store := &testStore{devices: make(map[string]domain.Device)}
	service := NewService(store, testSecrets{})
	token := &testToken{value: "one-time"}
	var confirmed string
	if err := service.StartPairing(token, func(_ context.Context, name string) bool { confirmed = name; return true }); err != nil {
		t.Fatal(err)
	}
	if err := service.StartPairing(&testToken{value: "second"}, func(context.Context, string) bool { return true }); !errors.Is(err, ErrPairingAlreadyActive) {
		t.Fatalf("second StartPairing error = %v", err)
	}
	secret, err := service.Authenticate(context.Background(), domain.Credentials{DeviceID: "phone-1", Token: "one-time", Name: "Phone\nOne"})
	if err != nil {
		t.Fatal(err)
	}
	if secret != "device-secret" {
		t.Fatalf("secret = %q", secret)
	}
	if confirmed != "PhoneOne" {
		t.Fatalf("confirmed name = %q", confirmed)
	}
	saved, err := store.Find(context.Background(), "phone-1")
	if err != nil || saved.SecretHash != "hash:device-secret" {
		t.Fatalf("saved device = %+v, err=%v", saved, err)
	}
	if service.PairingActive() {
		t.Fatal("pairing window should close after successful pairing")
	}
}

func TestCancelPairingWinsBeforeDevicePersistence(t *testing.T) {
	store := &testStore{devices: make(map[string]domain.Device)}
	service := NewService(store, testSecrets{})
	token := &testToken{value: "one-time"}
	entered := make(chan struct{})
	release := make(chan struct{})
	if err := service.StartPairing(token, func(context.Context, string) bool { close(entered); <-release; return true }); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := service.Authenticate(context.Background(), domain.Credentials{DeviceID: "phone-1", Token: "one-time", Name: "Phone"})
		result <- err
	}()
	<-entered
	service.CancelPairing()
	close(release)
	select {
	case err := <-result:
		if !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("Authenticate error = %v, want unauthorized", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Authenticate did not return")
	}
	if _, err := store.Find(context.Background(), "phone-1"); !errors.Is(err, domain.ErrDeviceNotFound) {
		t.Fatalf("device was persisted after cancellation: %v", err)
	}
}
