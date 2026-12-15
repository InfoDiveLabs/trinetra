//go:build !linux

package hostlog

import (
	"os"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Open is not supported on this platform.
func Open(p Policy, path string) (*os.File, os.FileInfo, error) { return nil, nil, ErrUnsupported }

// List is not supported on this platform.
func List(p Policy, max int) ([]protocol.LogFileInfo, bool, error) { return nil, false, ErrUnsupported }
