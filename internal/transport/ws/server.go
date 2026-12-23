// Package ws is the WebSocket transport: it accepts connections from phones,
// authenticates them, decodes clips and hands them to the use case.
//
// It knows nothing about clipboards or notifications. It talks to the rest of
// the program only through the two small interfaces below, which is also what
// keeps it testable without X11.
package ws

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/naheeju/klip-desktop/clip"
	"github.com/naheeju/klip-desktop/domain"
)

// Path is where the daemon accepts WebSocket upgrades.
const Path = "/ws"

const (
	defaultHelloTimeout   = 5 * time.Second
	defaultPayloadTimeout = 30 * time.Second
	defaultWriteTimeout   = 10 * time.Second
	defaultPingInterval   = 25 * time.Second
	defaultPingTimeout    = 10 * time.Second

	// shutdownTimeout bounds how long Serve waits for the HTTP server to wind
	// down once its context is cancelled.
	shutdownTimeout = 5 * time.Second

	// helloReadLimit caps frames until the peer has authenticated. A hello is
	// a few hundred bytes; without this, any host on the LAN could make us
	// buffer 25 MiB before saying a word.
	helloReadLimit = 4 << 10

	// maxFrameBytes caps frames after authentication: the largest image plus
	// room for its header. A text clip is at most 1 MiB, or 6 MiB once JSON
	// escaping has expanded every byte, which fits comfortably below this.
	maxFrameBytes = domain.MaxImageBytes + 64<<10

	// maxDeviceIDLen keeps hostile input out of logs and map keys.
	maxDeviceIDLen = 64
)

// Receiver is what the transport needs from the use case. *clip.Service
// satisfies it. The interface lives here, on the consumer side, so ws never
// has to know how clips are processed.
type Receiver interface {
	Receive(ctx context.Context, item domain.ClipItem) (clip.Outcome, error)
}

var _ Receiver = (*clip.Service)(nil)

// Authenticator decides whether a device may connect.
//
// A non-empty secret means the device has just been paired: it is sent to the
// phone in the hello reply and is never shown or stored anywhere else in this
// package.
//
// Return an error wrapping domain.ErrUnauthorized to reject the device. Any
// other error is treated as an internal failure and also refuses the
// connection, but is logged.
type Authenticator interface {
	Authenticate(ctx context.Context, c domain.Credentials) (secret string, err error)
}

// ConnectionEvent is emitted when an authenticated phone connects or
// disconnects. IP contains only the remote host address, never its port.
type ConnectionEvent struct {
	Connected bool      `json:"connected"`
	DeviceID  string    `json:"deviceId"`
	Name      string    `json:"name"`
	IP        string    `json:"ip"`
	At        time.Time `json:"at"`
}

// DeviceConnection describes a currently authenticated phone connection.
type DeviceConnection struct {
	DeviceID string    `json:"deviceId"`
	Name     string    `json:"name"`
	IP       string    `json:"ip"`
	Since    time.Time `json:"since"`
}

const closeDeviceForgotten websocket.StatusCode = 4401

// Server accepts phone connections.
type Server struct {
	recv Receiver
	auth Authenticator
	log  *slog.Logger

	// Callbacks are read under mu and invoked after releasing it.
	onPaired     func()
	onConnection func(ConnectionEvent)

	// Timeouts are fields rather than constants only so tests can shorten them.
	helloTimeout   time.Duration
	payloadTimeout time.Duration
	writeTimeout   time.Duration
	pingInterval   time.Duration
	pingTimeout    time.Duration

	mu       sync.Mutex
	closing  bool
	active   map[*session]struct{} // every open connection, authenticated or not
	byDevice map[string]*session   // authenticated connections, by device ID
	wg       sync.WaitGroup        // one count per active connection
}

// NewServer wires a Server. log may be nil.
//
// Nil recv or auth is a wiring bug in main, so it panics at startup, matching
// clip.NewService.
func NewServer(recv Receiver, auth Authenticator, log *slog.Logger) *Server {
	if recv == nil || auth == nil {
		panic("ws: NewServer requires a Receiver and an Authenticator")
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Server{
		recv: recv, auth: auth, log: log,
		helloTimeout:   defaultHelloTimeout,
		payloadTimeout: defaultPayloadTimeout,
		writeTimeout:   defaultWriteTimeout,
		pingInterval:   defaultPingInterval,
		pingTimeout:    defaultPingTimeout,
		active:         make(map[*session]struct{}),
		byDevice:       make(map[string]*session),
	}
}

// OnPaired registers f to run once a newly paired device has been sent its
// secret. Register callbacks before Serve starts.
func (s *Server) OnPaired(f func()) {
	s.mu.Lock()
	s.onPaired = f
	s.mu.Unlock()
}

// OnConnectionEvent registers a callback for authenticated connection changes.
// The callback is invoked without the server lock held and may call back into
// Server methods. Register it before Serve starts.
func (s *Server) OnConnectionEvent(f func(ConnectionEvent)) {
	s.mu.Lock()
	s.onConnection = f
	s.mu.Unlock()
}

// Connections returns a snapshot of authenticated, currently connected phones.
func (s *Server) Connections() []DeviceConnection {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DeviceConnection, 0, len(s.byDevice))
	for _, c := range s.byDevice {
		if !c.announced || c.disconnected {
			continue
		}
		out = append(out, DeviceConnection{
			DeviceID: c.deviceID,
			Name:     c.deviceName,
			IP:       c.remoteIP,
			Since:    c.connectedAt,
		})
	}
	return out
}

// ForgetDevice revokes every active session for a phone, including handshakes
// that authenticated just before the persistent record was deleted. A revoked
// handshake cannot bind or become visible after this call. The caller should
// delete the device from persistent storage first so new handshakes are denied.
func (s *Server) ForgetDevice(deviceID string) {
	s.mu.Lock()
	connections := make([]*session, 0, 1)
	var events []ConnectionEvent
	var callback func(ConnectionEvent)
	callback = s.onConnection
	for c := range s.active {
		if c.deviceID != deviceID {
			continue
		}
		c.revoked = true
		connections = append(connections, c)
		if c.announced && !c.disconnected {
			c.disconnected = true
			events = append(events, ConnectionEvent{
				Connected: false,
				DeviceID:  c.deviceID,
				Name:      c.deviceName,
				IP:        c.remoteIP,
				At:        time.Now().UTC(),
			})
		}
		if s.byDevice[deviceID] == c {
			delete(s.byDevice, deviceID)
		}
	}
	s.mu.Unlock()

	for _, event := range events {
		if callback != nil {
			callback(event)
		}
	}
	for _, c := range connections {
		if c.conn != nil {
			go c.conn.Close(closeDeviceForgotten, "device forgotten")
		}
	}
}

// Serve accepts connections on ln until ctx is cancelled, then closes every
// open connection with "going away" and waits for the handlers to finish.
//
// It takes a listener instead of an address so main decides where to bind and
// can report the real port, and tests can use port 0.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {

	mux := http.NewServeMux()
	mux.HandleFunc(Path, s.handle)
	srv := &http.Server{
		Handler: mux,
		// Slowloris protection for the HTTP upgrade. It does not apply to the
		// WebSocket afterwards.
		ReadHeaderTimeout: 10 * time.Second,
	}

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	var serveErr error
	select {
	case err := <-errc:
		// Serve only returns on its own when the listener fails.
		serveErr = fmt.Errorf("ws: serve: %w", err)
	case <-ctx.Done():
		// Detached from ctx on purpose: ctx is already cancelled, and the
		// shutdown needs its own time budget.
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			serveErr = fmt.Errorf("ws: shutdown: %w", err)
		}
	}

	// http.Server forgets a connection once it is hijacked, so Shutdown does
	// not wait for WebSockets and cannot close them. We track them ourselves.
	s.closeAll()
	s.wg.Wait()
	return serveErr
}

// track registers a new connection. It returns false once shutdown has begun,
// and the caller must then refuse the connection.
func (s *Server) track(c *session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.active[c] = struct{}{}
	s.wg.Add(1)
	return true
}

func (s *Server) untrack(c *session) {
	var (
		event ConnectionEvent
		cb    func(ConnectionEvent)
		emit  bool
	)
	s.mu.Lock()
	delete(s.active, c)
	// Only remove the device entry if it still points at us: a newer
	// connection of the same device may already have taken it over.
	if s.byDevice[c.deviceID] == c {
		delete(s.byDevice, c.deviceID)
		if c.announced && !c.disconnected {
			c.disconnected = true
			event = ConnectionEvent{
				Connected: false,
				DeviceID:  c.deviceID,
				Name:      c.deviceName,
				IP:        c.remoteIP,
				At:        time.Now().UTC(),
			}
			cb, emit = s.onConnection, true
		}
	}
	s.mu.Unlock()
	s.wg.Done()
	if emit && cb != nil {
		cb(event)
	}
}

// identify records the device ID before authentication completes, allowing a
// concurrent ForgetDevice to revoke an in-flight handshake safely.
//
// bind makes c the connection for its device and returns the one it displaces.
// One connection per device: when the phone reconnects after a network change,
// the server often has not noticed the old socket is dead yet. Keeping both
// would pile up zombie connections.
func (s *Server) identify(c *session, deviceID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || c.revoked {
		return false
	}
	c.deviceID = deviceID
	return true
}

func (s *Server) bind(c *session) (displaced *session, accepted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || c.revoked {
		return nil, false
	}
	displaced = s.byDevice[c.deviceID]
	if displaced != nil {
		displaced.disconnected = true
	}
	s.byDevice[c.deviceID] = c
	return displaced, true
}

func (s *Server) announceConnected(c *session) bool {
	s.mu.Lock()
	if s.closing || c.revoked || s.byDevice[c.deviceID] != c {
		s.mu.Unlock()
		return false
	}
	c.announced = true
	c.connectedAt = time.Now().UTC()
	cb := s.onConnection
	event := ConnectionEvent{
		Connected: true,
		DeviceID:  c.deviceID,
		Name:      c.deviceName,
		IP:        c.remoteIP,
		At:        c.connectedAt,
	}
	s.mu.Unlock()
	if cb != nil {
		cb(event)
	}
	return true
}

func (s *Server) pairedCallback() func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.onPaired
}

func (s *Server) closeAll() {
	s.mu.Lock()
	s.closing = true
	open := make([]*session, 0, len(s.active))
	for c := range s.active {
		open = append(open, c)
	}
	s.mu.Unlock()

	for _, c := range open {
		// Close does a handshake and can take seconds if the peer is
		// unresponsive, so never run it inline.
		go c.conn.Close(websocket.StatusGoingAway, "server shutting down")
	}
}
