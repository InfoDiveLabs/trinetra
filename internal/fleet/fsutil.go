package fleet

import (
	"os"
	"path/filepath"
)

// writeFileAtomic writes b to a temp sibling, fsyncs, chmods and renames it over path, so a
// crash never leaves a torn file.
func writeFileAtomic(path string, b []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeFileAtomicNoMkdir(path, b, perm)
}

// writeFileAtomicNoMkdir is writeFileAtomic for a directory that must already exist, so a
// writer racing a removal of its directory fails instead of resurrecting it.
func writeFileAtomicNoMkdir(path string, b []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
