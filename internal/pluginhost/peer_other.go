//go:build !linux

package pluginhost

import "net"

func verifyPeerUID(net.Conn, int) error { return nil }
