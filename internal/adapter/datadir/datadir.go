// Package datadir keeps the bridge's documents as private files in one directory.
package datadir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sync"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	dirMode  = 0o700
	fileMode = 0o600
)

// Dir is a directory that only the bridge reads and writes.
type Dir struct {
	root *os.Root
	mu   sync.Mutex
}

var _ port.Storage = (*Dir)(nil)

// New opens the directory, creating it when missing.
func New(dir string) (*Dir, error) {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, fmt.Errorf("creating data directory: %w", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("opening data directory: %w", err)
	}

	return &Dir{root: root}, nil
}

// Read returns a document, or port.ErrNotFound.
func (d *Dir) Read(name string) ([]byte, error) {
	data, err := d.root.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, port.ErrNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", name, err)
	}

	return data, nil
}

// Write replaces a document atomically.
func (d *Dir) Write(name string, data []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if dir := path.Dir(name); dir != "." {
		if err := d.root.MkdirAll(dir, dirMode); err != nil {
			return fmt.Errorf("creating %s: %w", dir, err)
		}
	}

	tmp := name + ".tmp"
	if err := d.root.WriteFile(tmp, data, fileMode); err != nil {
		return fmt.Errorf("writing %s: %w", name, err)
	}

	if err := d.root.Rename(tmp, name); err != nil {
		return fmt.Errorf("replacing %s: %w", name, err)
	}

	return nil
}

// Close releases the directory handle.
func (d *Dir) Close() error {
	if err := d.root.Close(); err != nil {
		return fmt.Errorf("closing data directory: %w", err)
	}

	return nil
}
