//go:build unix

package hostlog

import (
	"fmt"
	"os"
	"syscall"
)

// FileID is the opaque identity "dev:inode" of fi, or "" when it has none.
func FileID(fi os.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%x:%x", uint64(st.Dev), uint64(st.Ino))
}
