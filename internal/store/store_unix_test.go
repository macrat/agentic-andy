//go:build unix

package store

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// andy.db と、あとから作る -wal と -shm のファイルは、本人だけが読める。
func TestDatabaseFilesArePrivate(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	dir := t.TempDir()
	d := openAt(t, dir)
	if err := d.StoreSet("k", 1); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"andy.db", "andy.db-wal", "andy.db-shm"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v", name, info.Mode().Perm())
		}
	}
}
