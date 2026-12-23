package ws

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coder/websocket"
	"github.com/naheeju/klip-desktop/domain"
)

// session is one phone connection.
type session struct {
	srv  *Server
	conn *websocket.Conn
	log  *slog.Logger

	// Set during the handshake. Mutable lifecycle flags are guarded by srv.mu.
	deviceID     string
	deviceName   string
	remoteIP     string
	connectedAt  time.Time
	announced    bool
	disconnected bool
	revoked      bool

	// writeMu keeps an image header and its payload together on the wire.
	writeMu sync.Mutex
}

// handle upgrades the request and runs the connection until it ends.
func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	// No AcceptOptions on purpose. By default the library refuses upgrades whose
	// Origin header does not match the Host, which stops a web page the user
	// happens to have open from talking to the daemon on 127.0.0.1. The Android
	// client sends no Origin, so it is unaffected.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		// Accept has already written the HTTP error response.
		s.log.Debug("websocket upgrade rejected", "remote", r.RemoteAddr, "err", err)
		return
	}
	defer conn.CloseNow() // safety net; harmless after a clean close

	c := &session{
		srv:      s,
		conn:     conn,
		log:      s.log.With("remote", r.RemoteAddr),
		remoteIP: remoteIP(r.RemoteAddr),
	}
	if !s.track(c) {
		conn.Close(websocket.StatusGoingAway, "server shutting down")
		return
	}
	defer s.untrack(c)

	c.finish(c.serve(r.Context()))
}

// serve runs the connection and returns why it ended.
func (c *session) serve(ctx context.Context) error {
	c.conn.SetReadLimit(helloReadLimit)
	if err := c.handshake(ctx); err != nil {
		return err
	}
	c.conn.SetReadLimit(maxFrameBytes)

	kctx, stop := context.WithCancel(ctx)
	defer stop()
	go c.keepAlive(kctx)

	return c.readLoop(ctx)
}

// handshake expects a hello, authenticates it and welcomes the device.
func (c *session) handshake(ctx context.Context) error {
	// A timer that closes the connection, not a context deadline: when a read's
	// context expires, the library drops the TCP connection without a close
	// frame, so the phone would never learn why it was cut off.
	timer := time.AfterFunc(c.srv.helloTimeout, func() {
		c.conn.Close(websocket.StatusPolicyViolation, "hello timeout")
	})
	m, err := c.readHeader(ctx)
	timer.Stop()
	if err != nil {
		return err
	}
	if m.Type != typeHello {
		return &closeError{websocket.StatusPolicyViolation, "first message must be hello"}
	}
	if n := len(m.DeviceID); n == 0 || n > maxDeviceIDLen {
		return &closeError{websocket.StatusPolicyViolation, "invalid device_id"}
	}

	// This may block for a while: pairing waits for the user to confirm.
	if !c.srv.identify(c, m.DeviceID) {
		return &closeError{websocket.StatusGoingAway, "server shutting down"}
	}

	secret, err := c.srv.auth.Authenticate(ctx, domain.Credentials{
		DeviceID: m.DeviceID, Secret: m.Secret, Token: m.Token, Name: m.Name,
	})
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrUnauthorized):
		c.log.Info("device rejected", "device", m.DeviceID)
		return &closeError{closeUnauthorized, "unauthorized"}
	default:
		c.log.Error("authentication failed", "device", m.DeviceID, "err", err)
		return &closeError{websocket.StatusInternalError, "authentication failed"}
	}

	c.deviceName = cleanDeviceName(m.Name)
	c.log = c.log.With("device", c.deviceID)

	old, accepted := c.srv.bind(c)
	if !accepted {
		return &closeError{closeUnauthorized, "device was forgotten or server is shutting down"}
	}
	if old != nil {
		c.log.Info("replacing older connection of the same device")
		go old.conn.Close(closeReplaced, "replaced by a newer connection")
	}

	if err := c.send(ctx, Message{V: protocolVersion, Type: typeHello, Secret: secret}); err != nil {
		return err
	}
	if !c.srv.announceConnected(c) {
		return &closeError{closeUnauthorized, "device was forgotten"}
	}
	c.log.Info("device connected", "name", c.deviceName)
	if secret != "" {
		if callback := c.srv.pairedCallback(); callback != nil {
			callback()
		}
	}
	return nil
}

// readLoop handles clips until the connection ends.
func (c *session) readLoop(ctx context.Context) error {
	for {
		m, err := c.readHeader(ctx)
		if err != nil {
			return err
		}
		if err := c.handleClip(ctx, m); err != nil {
			return err
		}
	}
}

// readHeader reads one JSON header. Everything it returns is either an I/O
// error or a *closeError.
func (c *session) readHeader(ctx context.Context) (Message, error) {
	typ, data, err := c.conn.Read(ctx)
	if err != nil {
		return Message{}, err
	}
	if typ != websocket.MessageText {
		return Message{}, &closeError{websocket.StatusProtocolError, "expected a JSON text frame"}
	}

	m, err := decode(data)
	switch {
	case errors.Is(err, errUnsupportedVersion):
		return Message{}, &closeError{closeUnsupportedVersion, "unsupported protocol version"}
	case err != nil:
		return Message{}, &closeError{websocket.StatusProtocolError, "malformed message"}
	}
	return m, nil
}

// handleClip processes one text or image message and answers it.
//
// A bad clip is answered with an error message and the connection stays open.
// Only protocol violations and I/O failures are returned, and those end it.
func (c *session) handleClip(ctx context.Context, m Message) error {
	var (
		item domain.ClipItem
		err  error
	)

	switch m.Type {
	case typeText:
		item, err = domain.NewClipItem(domain.ClipText, []byte(m.Text))

	case typeImage:
		// Refuse before reading the payload. We cannot skip it either, since
		// the next frame would then be misread as a header, so this is fatal.
		if m.Len > domain.MaxImageBytes {
			return &closeError{websocket.StatusMessageTooBig, "image too large"}
		}
		payload, perr := c.readPayload(ctx)
		if perr != nil {
			return perr
		}
		if len(payload) != m.Len {
			err = fmt.Errorf("%w: header says %d bytes, got %d", errLenMismatch, m.Len, len(payload))
		} else {
			item, err = domain.NewClipItem(domain.ClipImage, payload)
		}

	default:
		return &closeError{websocket.StatusProtocolError, "unexpected message type"}
	}

	if err == nil && m.Hash != "" {
		err = item.VerifyHash(m.Hash)
	}
	if err != nil {
		return c.reject(ctx, m.Hash, err)
	}

	outcome, err := c.srv.recv.Receive(ctx, item)
	if err != nil {
		return c.reject(ctx, item.Hash(), err)
	}

	// Always ack the hash we computed, not the one the phone claimed. They are
	// equal here because VerifyHash passed or no hash was claimed.
	return c.send(ctx, newAck(item.Hash(), outcome.String()))
}

// readPayload reads the binary frame that follows an image header.
func (c *session) readPayload(ctx context.Context) ([]byte, error) {
	// A phone that sends a header and then stalls would otherwise hold the
	// connection (and its buffers) indefinitely. Same timer approach as the
	// handshake, for the same reason.
	timer := time.AfterFunc(c.srv.payloadTimeout, func() {
		c.conn.Close(websocket.StatusPolicyViolation, "timed out waiting for the image data")
	})
	typ, data, err := c.conn.Read(ctx)
	timer.Stop()
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageBinary {
		return nil, &closeError{websocket.StatusProtocolError, "expected a binary frame after the image header"}
	}
	return data, nil
}

// reject tells the phone why a clip was not accepted. The returned error is
// non-nil only if the reply itself could not be sent.
func (c *session) reject(ctx context.Context, hash string, err error) error {
	if isInvalidClip(err) {
		// Domain errors describe sizes and formats, never content.
		c.log.Info("clip rejected", "err", err)
		return c.send(ctx, newError(codeInvalidClip, err.Error(), hash))
	}

	// Anything else is our failure. Log the detail here and keep it off the
	// wire: the phone cannot act on it, and it may name local paths.
	c.log.Error("clip handling failed", "err", err)
	return c.send(ctx, newError(codeInternal, "failed to update the clipboard", hash))
}

func (c *session) send(ctx context.Context, m Message) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, c.srv.writeTimeout)
	defer cancel()
	return c.conn.Write(wctx, websocket.MessageText, m.encode())
}

// sendImage writes a header followed by its binary payload.
func (c *session) sendImage(ctx context.Context, m Message, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, c.srv.payloadTimeout)
	defer cancel()
	if err := c.conn.Write(wctx, websocket.MessageText, m.encode()); err != nil {
		return err
	}
	return c.conn.Write(wctx, websocket.MessageBinary, payload)
}

// keepAlive pings the phone so that a connection that silently died (phone out
// of Wi-Fi range, app killed by the ROM) is noticed and its resources freed.
// TCP alone can take hours to notice.
func (c *session) keepAlive(ctx context.Context) {
	t := time.NewTicker(c.srv.pingInterval)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, c.srv.pingTimeout)
			err := c.conn.Ping(pctx)
			cancel()
			if err != nil {
				// An unanswered ping already closes the connection. This
				// makes sure of it and ends the read loop either way.
				c.log.Debug("ping failed, dropping connection", "err", err)
				c.conn.CloseNow()
				return
			}
		}
	}
}

// finish closes the connection in the way that matches why it ended.
func (c *session) finish(err error) {
	var ce *closeError
	switch {
	case errors.As(err, &ce):
		c.log.Info("closing connection", "code", int(ce.code), "reason", ce.reason)
		c.conn.Close(ce.code, ce.reason)
	case websocket.CloseStatus(err) != -1:
		// The peer closed, or we did from another goroutine (replaced, shutdown).
		c.log.Debug("connection closed", "code", int(websocket.CloseStatus(err)))
	default:
		// Abrupt disconnects are routine on mobile networks.
		c.log.Debug("connection lost", "err", err)
	}
}

// remoteIP strips the peer port before connection details are exposed to UI.
func remoteIP(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err == nil {
		return strings.Trim(host, "[]")
	}
	return remote
}

// cleanDeviceName prevents control characters and oversized strings from
// reaching desktop labels or logs. Stored paired names are already sanitised,
// but reconnect handshakes may still supply an arbitrary display name.
func cleanDeviceName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if unicode.IsPrint(r) && b.Len() < 160 {
			b.WriteRune(r)
		}
	}
	if value := strings.TrimSpace(b.String()); value != "" {
		return value
	}
	return "Perangkat tidak dikenal"
}
