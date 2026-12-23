package domain

import "errors"

// Sentinel errors for everything that can be wrong with a clip.
//
// They are deliberately plain values so that outer layers can branch on them
// with errors.Is and map them to whatever they speak (a WebSocket close code,
// an ack with an error field, a log line) without the domain knowing about any
// of those. Wrap them with fmt.Errorf("%w: ...") to add detail; do not compare
// error strings.
var (
	// ErrEmptyPayload is returned for a clip with no bytes. An empty clipboard
	// write is never intentional and would silently wipe the user's clipboard.
	ErrEmptyPayload = errors.New("clip: empty payload")

	// ErrUnknownType is returned when the clip type is not one we support.
	ErrUnknownType = errors.New("clip: unknown type")

	// ErrPayloadTooLarge is returned when a clip exceeds the size ceiling for
	// its type. See MaxTextBytes and MaxImageBytes.
	ErrPayloadTooLarge = errors.New("clip: payload too large")

	// ErrInvalidText is returned when a text clip is not valid UTF-8.
	ErrInvalidText = errors.New("clip: text is not valid UTF-8")

	// ErrInvalidImage is returned when an image clip is not in a format we
	// recognise (see sniffImageMIME for the list).
	ErrInvalidImage = errors.New("clip: unrecognised image format")

	// ErrHashMismatch is returned when the hash a peer claimed for a payload
	// does not match the hash we computed. Treat it as corruption or tampering.
	ErrHashMismatch = errors.New("clip: hash mismatch")

	// ErrUnauthorized is returned when a peer fails to prove it is a paired
	// device. It lives here, not in the transport, so the pairing code can
	// return it without importing an adapter.
	ErrUnauthorized = errors.New("auth: unauthorized device")

	// ErrDeviceNotFound is returned by device storage for an unknown ID.
	ErrDeviceNotFound = errors.New("auth: device not found")
)
