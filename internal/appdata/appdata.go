// Package appdata resolves the directory wani stores its persistent state in
// (device key, joined-pond list, hosted pond data). No terminal I/O here.
package appdata

import (
	"fmt"
	"os"
	"path/filepath"
)

// Dir returns the directory wani should store its data in, creating it if
// necessary. If override is non-empty, it's used as-is (this is how -data
// lets two instances run side by side on one machine for testing). Otherwise
// it's os.UserConfigDir()/wani (%AppData%\wani on Windows).
func Dir(override string) (string, error) {
	dir := override
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("appdata.Dir: %w", err)
		}
		dir = filepath.Join(base, "wani")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("appdata.Dir: mkdir %s: %w", dir, err)
	}
	return dir, nil
}

// DeviceKeyPath returns where this device's persistent Ed25519 key lives
// within dataDir.
func DeviceKeyPath(dataDir string) string {
	return filepath.Join(dataDir, "device_key")
}

// PondsJSONPath returns where the list of ponds this device has joined (as
// a member, not a host) is recorded within dataDir.
func PondsJSONPath(dataDir string) string {
	return filepath.Join(dataDir, "ponds.json")
}
