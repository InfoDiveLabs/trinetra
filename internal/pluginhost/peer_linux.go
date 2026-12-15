//go:build linux

package pluginhost

import (
	"fmt"
	"net"
	"syscall"
)

// verifyPeerUID fails unless the unix socket's listener runs as uid, so a plugin cannot redirect the daemon to another socket by swapping the path.
func verifyPeerUID(conn net.Conn, uid int) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("not a unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	if int(cred.Uid) != uid {
		return fmt.Errorf("plugin socket is owned by uid %d, want %d", cred.Uid, uid)
	}
	return nil
}
