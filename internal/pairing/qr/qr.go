// Package qr draws a QR code on a terminal.
package qr

import (
	"fmt"
	"io"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

// Print writes text to w as a QR code.
//
// Colours are set explicitly (black on white) because scanners expect dark
// modules on a light background, whatever the terminal theme is. Each
// character holds two modules, one above the other.
func Print(w io.Writer, text string) error {
	code, err := qrcode.New(text, qrcode.Medium)
	if err != nil {
		return fmt.Errorf("qr: %w", err)
	}
	m := code.Bitmap() // true = dark; includes the quiet zone

	var b strings.Builder
	for y := 0; y < len(m); y += 2 {
		b.WriteString("\x1b[30;107m") // black foreground, white background
		for x := range m[y] {
			top := m[y][x]
			bottom := y+1 < len(m) && m[y+1][x]
			switch {
			case top && bottom:
				b.WriteRune('█')
			case top:
				b.WriteRune('▀')
			case bottom:
				b.WriteRune('▄')
			default:
				b.WriteRune(' ')
			}
		}
		b.WriteString("\x1b[0m\n")
	}
	_, err = io.WriteString(w, b.String())
	return err
}

// PNG encodes text as a QR-code PNG. It is used by the desktop window, while
// Print remains the terminal renderer for the headless CLI.
func PNG(text string, size int) ([]byte, error) {
	if size < 128 {
		size = 256
	}
	code, err := qrcode.New(text, qrcode.Medium)
	if err != nil {
		return nil, fmt.Errorf("qr: %w", err)
	}
	data, err := code.PNG(size)
	if err != nil {
		return nil, fmt.Errorf("qr: encode PNG: %w", err)
	}
	return data, nil
}
