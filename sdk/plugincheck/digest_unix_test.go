//go:build unix

package plugincheck

import (
	"path/filepath"
	"syscall"
	"testing"
)

func TestDigestV2NonRegular(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skip(err)
	}
	if _, err := SourceDigest(dir, "1"); err == nil {
		t.Fatal("fifo accepted")
	}
}
