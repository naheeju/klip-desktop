// Package config knows where klip keeps its files.
package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// Dir returns klip's private directory (usually ~/.config/klip), creating it
// if needed.
func Dir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("config: %w", err)
	}
	dir := filepath.Join(base, "klip")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("config: %w", err)
	}
	return dir, nil
}
