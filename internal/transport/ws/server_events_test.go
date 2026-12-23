package ws

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/naheeju/klip-desktop/clip"
	"github.com/naheeju/klip-desktop/domain"
)

type eventAuth struct{}

func (eventAuth) Authenticate(context.Context, domain.Credentials) (string, error) { return "", nil }

func TestConnectionEventsAndSnapshot(t *testing.T) {
	server := NewServer(eventReceiverAdapter{}, eventAuth{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var events []ConnectionEvent
	server.OnConnectionEvent(func(event ConnectionEvent) { events = append(events, event) })
	connection := &session{
		srv: server, deviceID: "phone-1", deviceName: "Phone", remoteIP: "192.168.1.20",
	}
	if !server.track(connection) {
		t.Fatal("track rejected a new connection")
	}
	if _, accepted := server.bind(connection); !accepted {
		t.Fatal("bind rejected an authenticated connection")
	}
	if !server.announceConnected(connection) {
		t.Fatal("connection was not announced")
	}
	snapshot := server.Connections()
	if len(snapshot) != 1 || snapshot[0].IP != "192.168.1.20" {
		t.Fatalf("unexpected connections: %+v", snapshot)
	}
	server.untrack(connection)
	if len(server.Connections()) != 0 {
		t.Fatal("disconnected session remained in snapshot")
	}
	if len(events) != 2 || !events[0].Connected || events[1].Connected {
		t.Fatalf("unexpected event sequence: %+v", events)
	}
}

// Adapter methods use the public use-case contract without constructing X11.
type eventReceiverAdapter struct{}

func (eventReceiverAdapter) Receive(context.Context, domain.ClipItem) (clip.Outcome, error) {
	return clip.OutcomeWritten, nil
}

func TestForgetDeviceRevokesInFlightHandshake(t *testing.T) {
	server := NewServer(eventReceiverAdapter{}, eventAuth{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	connection := &session{srv: server}
	if !server.track(connection) {
		t.Fatal("track rejected a new connection")
	}
	if !server.identify(connection, "phone-1") {
		t.Fatal("identify rejected an active connection")
	}
	server.ForgetDevice("phone-1")
	if _, accepted := server.bind(connection); accepted {
		t.Fatal("forgotten in-flight handshake was allowed to bind")
	}
	server.untrack(connection)
}
