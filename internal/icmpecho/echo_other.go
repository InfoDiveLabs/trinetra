//go:build !linux

package icmpecho

import (
	"context"
	"net"
	"time"
)

// ErrNotPermitted is returned when the host allows neither unprivileged nor raw ICMP sockets.
var ErrNotPermitted = ErrUnsupported

// Echo is unsupported off linux.
func Echo(context.Context, net.IP, int, time.Duration, time.Duration) ([]time.Duration, error) {
	return nil, ErrUnsupported
}

// Probe is unsupported off linux.
func Probe() (string, error) { return "", ErrUnsupported }
