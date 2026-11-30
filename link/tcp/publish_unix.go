//go:build !windows

package tcp

import (
	"os"
	"path/filepath"
)

// Link is atomic and never replaces an existing claim or certificate.
func publishFile(tmp, path string) error {
	if err := os.Link(tmp, path); os.IsExist(err) {
		return denied
	} else if err != nil {
		return unavailable
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return unavailable
	}
	defer d.Close()
	if err = d.Sync(); err != nil {
		return unavailable
	}
	return nil
}
