// Package domain holds the core types of klip.
//
// It must stay free of I/O and third-party dependencies: every other layer
// imports it, so anything we add here becomes a dependency of the whole
// program.
package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ClipType is the kind of content a ClipItem carries.
type ClipType string

const (
	// ClipText is UTF-8 text.
	ClipText ClipType = "text"
	// ClipImage is an image in any common format (PNG, JPEG, WebP, ...).
	ClipImage ClipType = "image"
)

// Size ceilings per clip type.
//
// These are a sanity limit, not a feature. A clipboard is held in memory by
// both the daemon and the X selection owner, so an unbounded payload is an easy
// way to exhaust RAM. The transport layer MUST also enforce a read limit before
// buffering a frame; this check is the last line of defence, not the first.
const (
	MaxTextBytes  = 1 << 20  // 1 MiB
	MaxImageBytes = 25 << 20 // 25 MiB
)

// ClipItem is one piece of clipboard content travelling from phone to laptop.
//
// Fields are unexported on purpose: the only way to obtain a valid ClipItem is
// NewClipItem, so any ClipItem that reaches the use case layer is already
// validated, typed and hashed. That removes a whole class of "did anyone check
// this?" questions further down the stack.
type ClipItem struct {
	typ     ClipType
	mime    string
	payload []byte
	hash    string
}

// NewClipItem validates payload against typ and returns a ready-to-use item.
//
// Ownership: the item keeps a reference to payload without copying it, because
// images can be tens of megabytes and the caller has just allocated that buffer
// for us. The caller must not modify payload afterwards.
//
// Images are passed through untouched, in whatever format they arrived. We only
// sniff the format from the leading bytes so the clipboard adapter can label the
// data with the right MIME type; we never re-encode, which keeps the copy fast
// and lossless. The format is detected from content, not taken from the sender,
// so a mislabelled payload cannot confuse the clipboard.
func NewClipItem(typ ClipType, payload []byte) (ClipItem, error) {
	if len(payload) == 0 {
		return ClipItem{}, ErrEmptyPayload
	}

	var mime string
	switch typ {
	case ClipText:
		if len(payload) > MaxTextBytes {
			return ClipItem{}, fmt.Errorf("%w: text is %d bytes, max %d",
				ErrPayloadTooLarge, len(payload), MaxTextBytes)
		}
		if !utf8.Valid(payload) {
			return ClipItem{}, ErrInvalidText
		}
		mime = "text/plain"
	case ClipImage:
		if len(payload) > MaxImageBytes {
			return ClipItem{}, fmt.Errorf("%w: image is %d bytes, max %d",
				ErrPayloadTooLarge, len(payload), MaxImageBytes)
		}
		m, ok := sniffImageMIME(payload)
		if !ok {
			return ClipItem{}, ErrInvalidImage
		}
		mime = m
	default:
		return ClipItem{}, fmt.Errorf("%w: %q", ErrUnknownType, typ)
	}

	sum := sha256.Sum256(payload)
	return ClipItem{
		typ:     typ,
		mime:    mime,
		payload: payload,
		hash:    hex.EncodeToString(sum[:]),
	}, nil
}

// Type returns the kind of content.
func (c ClipItem) Type() ClipType { return c.typ }

// MIME returns the content type to label the clipboard data with, e.g.
// "text/plain" or "image/jpeg". Clipboard adapters should use this instead of
// guessing from the payload themselves.
func (c ClipItem) MIME() string { return c.mime }

// Payload returns the raw bytes. The slice is shared, not copied: treat it as
// read-only.
func (c ClipItem) Payload() []byte { return c.payload }

// Size returns the payload length in bytes.
func (c ClipItem) Size() int { return len(c.payload) }

// Hash returns the lowercase hex SHA-256 of the payload. It is the item's
// identity for deduplication and for acknowledging receipt to the phone.
func (c ClipItem) Hash() string { return c.hash }

// VerifyHash checks the hash claimed by a peer against the one we computed.
//
// This guards against corruption and protocol bugs, not against an attacker:
// authenticity comes from TLS and device pairing, not from this check. The
// comparison is case-insensitive because hex has no canonical case on the wire.
func (c ClipItem) VerifyHash(claimed string) error {
	if !strings.EqualFold(claimed, c.hash) {
		return ErrHashMismatch
	}
	return nil
}

// sniffImageMIME identifies an image format from its magic bytes.
//
// It is hand-rolled rather than net/http.DetectContentType so the domain stays
// light and so we can recognise modern phone formats (HEIC, AVIF) that the
// standard library does not know about. If a phone ever sends a format that is
// missing here, add it to this list; the rest of the pipeline is format-agnostic.
func sniffImageMIME(b []byte) (string, bool) {
	switch {
	case bytes.HasPrefix(b, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "image/png", true
	case bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg", true
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "image/gif", true
	case len(b) >= 12 && bytes.Equal(b[0:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")):
		return "image/webp", true
	case len(b) >= 14 && bytes.HasPrefix(b, []byte("BM")):
		return "image/bmp", true
	case len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp")):
		// ISO base media container: the 4-byte "brand" says what is inside.
		switch string(b[8:12]) {
		case "avif", "avis":
			return "image/avif", true
		case "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1":
			return "image/heic", true
		}
	}
	return "", false
}
