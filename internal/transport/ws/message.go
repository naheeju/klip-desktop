package ws

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/coder/websocket"
	"github.com/naheeju/klip-desktop/domain"
)

// Wire protocol, version 1. ROADMAP.md section 1.4 is the contract shared with
// the Android app: change both together, and bump protocolVersion for anything
// that is not backwards compatible.
//
// Every message starts with a JSON header in a WebSocket TEXT frame:
//
//	phone  -> laptop   hello   device_id, secret | token, name
//	laptop -> phone    hello   (empty: "you are in")
//	phone  -> laptop   text    text, hash?
//	phone  -> laptop   image   len, hash?   + one BINARY frame with len bytes
//	laptop -> phone    ack     hash, status ("written" | "duplicate")
//	laptop -> phone    error   code, message, hash?
//
// Text travels inline in the header because it is small and keeps the protocol
// debuggable with a plain `websocat`. Images are too big to JSON-escape, so they
// follow as raw bytes. Decoding ignores unknown fields, which lets either side
// add optional fields without a version bump.
const protocolVersion = 1

// Application close codes. RFC 6455 reserves 4000-4999 for applications. The
// phone uses them to decide what to do next, e.g. 4401 means "re-pair", while
// 4001 means "another connection took over, do not fight it".
const (
	closeReplaced           websocket.StatusCode = 4001
	closeUnauthorized       websocket.StatusCode = 4401
	closeUnsupportedVersion websocket.StatusCode = 4426
)

// Error codes carried in "error" messages.
const (
	// codeInvalidClip means the clip itself is unacceptable. Retrying the same
	// bytes will fail the same way, so the phone should drop it.
	codeInvalidClip = "invalid_clip"
	// codeInternal means the laptop failed to handle a valid clip, for example
	// the clipboard write failed. Retrying later may work.
	codeInternal = "internal"
)

// msgType is the "type" field of a header.
type msgType string

const (
	typeHello msgType = "hello"
	typeText  msgType = "text"
	typeImage msgType = "image"
	typeAck   msgType = "ack"
	typeError msgType = "error"
)

// Message is the JSON header. It is one flat struct rather than one type per
// message because the set is small and unused fields cost nothing with
// omitempty.
//
// Never log a whole Message: hello carries credentials and text carries clip
// content.
type Message struct {
	V    int     `json:"v"`
	Type msgType `json:"type"`

	// Clip fields.
	Hash string `json:"hash,omitempty"` // lowercase hex SHA-256 of the payload
	Text string `json:"text,omitempty"`
	Len  int    `json:"len,omitempty"` // payload size of an image, in bytes

	// hello fields. A paired device sends device_id + secret; the very first
	// connection of a new device sends token instead.
	DeviceID string `json:"device_id,omitempty"`
	Secret   string `json:"secret,omitempty"`
	Token    string `json:"token,omitempty"`
	Name     string `json:"name,omitempty"`

	// ack and error fields.
	Status  string `json:"status,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

var (
	errMalformed          = errors.New("ws: malformed message")
	errUnsupportedVersion = errors.New("ws: unsupported protocol version")

	// errLenMismatch is a bad clip, not a protocol violation: the frame
	// boundaries are intact, so the connection can carry on.
	errLenMismatch = errors.New("clip: payload length does not match header")
)

// decode parses a header and checks the protocol version.
func decode(data []byte) (Message, error) {
	var m Message
	if err := json.Unmarshal(data, &m); err != nil {
		return Message{}, fmt.Errorf("%w: %v", errMalformed, err)
	}
	if m.V != protocolVersion {
		return Message{}, fmt.Errorf("%w: got %d, want %d", errUnsupportedVersion, m.V, protocolVersion)
	}
	return m, nil
}

// encode serialises a header.
func (m Message) encode() []byte {
	// Marshal can only fail for unsupported types (channels, funcs, cycles).
	// Message holds strings and ints, so the error is unreachable.
	b, _ := json.Marshal(m)
	return b
}

func newAck(hash, status string) Message {
	return Message{V: protocolVersion, Type: typeAck, Hash: hash, Status: status}
}

func newError(code, message, hash string) Message {
	return Message{V: protocolVersion, Type: typeError, Code: code, Message: message, Hash: hash}
}

// isInvalidClip reports whether err means "this clip is bad" as opposed to "we
// failed to handle a good clip".
func isInvalidClip(err error) bool {
	for _, target := range []error{
		domain.ErrEmptyPayload, domain.ErrUnknownType, domain.ErrPayloadTooLarge,
		domain.ErrInvalidText, domain.ErrInvalidImage, domain.ErrHashMismatch,
		errLenMismatch,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// closeError is a protocol violation: the stream can no longer be trusted, so
// the only sensible response is to close with a code and reason.
type closeError struct {
	code   websocket.StatusCode
	reason string // sent to the peer: keep it short and free of internals
}

func (e *closeError) Error() string {
	return fmt.Sprintf("close %d: %s", e.code, e.reason)
}
