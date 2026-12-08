//go:build !unix

package hostlog

import "os"

// FileID is the opaque identity "dev:inode" of fi, or "" when it has none.
func FileID(fi os.FileInfo) string { return "" }
