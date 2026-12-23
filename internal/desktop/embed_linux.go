//go:build desktop && linux && cgo

package desktop

import (
	"embed"
	"io/fs"
)

//go:embed frontend
var frontendAssets embed.FS

//go:embed assets/tray.png
var trayIcon []byte

func FrontendAssets() (fs.FS, error) { return fs.Sub(frontendAssets, "frontend") }
func TrayIcon() []byte               { return append([]byte(nil), trayIcon...) }
