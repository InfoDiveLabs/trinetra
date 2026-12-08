package trinetra

import (
	"net"
	"os"
)

var notifySocket string

// captureNotifySocket takes $NOTIFY_SOCKET out of the environment so no child process (docker logs --follow, systemctl, plugins) inherits it and sends notifications from a PID systemd does not accept.
func captureNotifySocket() {
	notifySocket = os.Getenv("NOTIFY_SOCKET")
	_ = os.Unsetenv("NOTIFY_SOCKET")
}

// sdNotify sends a service-manager notification (sd_notify(3)) over the unixgram socket
// named by $NOTIFY_SOCKET.
func sdNotify(state string) error {
	addr := notifySocket
	if addr == "" {
		return nil
	}
	// systemd advertises abstract-namespace sockets with a leading '@', which
	// corresponds to a leading NUL byte in the actual socket address.
	if addr[0] == '@' {
		addr = "\x00" + addr[1:]
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: addr, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write([]byte(state))
	return err
}
