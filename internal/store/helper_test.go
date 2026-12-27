package store

import (
	"os"
	"path/filepath"
)

func writeGarbage(dir string) error {
	return os.WriteFile(filepath.Join(dir, "plugkeeper.db"), []byte("this is not a database, just text padding padding padding padding padding"), 0o600)
}
