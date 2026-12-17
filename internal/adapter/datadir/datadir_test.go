package datadir_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/datadir"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

func TestDir(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "data")

	storage, err := datadir.New(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := storage.Read("missing.json"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("reading a missing document = %v, want port.ErrNotFound", err)
	}

	for _, content := range []string{"first", "second"} {
		if err := storage.Write("cookies/prod.0.json", []byte(content)); err != nil {
			t.Fatal(err)
		}
	}

	if data, err := storage.Read("cookies/prod.0.json"); err != nil || string(data) != "second" {
		t.Errorf("read %q, %v, want the last write", data, err)
	}

	info, err := os.Stat(filepath.Join(path, "cookies", "prod.0.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the document is stored with mode %v, %v, want 0600", info.Mode().Perm(), err)
	}

	if err := storage.Write("../outside.json", []byte("x")); err == nil {
		t.Error("a document was written outside the directory")
	}

	if err := storage.Close(); err != nil {
		t.Error(err)
	}
}
