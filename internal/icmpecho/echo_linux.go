//go:build linux

package icmpecho

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

const maxEchoCount = 16

// ErrNotPermitted is returned when the host allows neither unprivileged nor raw ICMP sockets.
var ErrNotPermitted = errors.New("this host does not allow unprivileged ping")

var geteuid = os.Geteuid

// openSocket opens one ICMP socket; raw selects a raw socket filtered to echo replies instead of an unprivileged datagram socket.
var openSocket = func(v6, raw bool) (net.PacketConn, error) {
	domain, proto := syscall.AF_INET, syscall.IPPROTO_ICMP
	if v6 {
		domain, proto = syscall.AF_INET6, syscall.IPPROTO_ICMPV6
	}
	typ := syscall.SOCK_DGRAM
	if raw {
		typ = syscall.SOCK_RAW
	}
	fd, err := syscall.Socket(domain, typ|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, proto)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "icmp")
	defer f.Close()
	if raw {
		if err := setEchoReplyFilter(fd, v6); err != nil {
			return nil, err
		}
	}
	return net.FilePacketConn(f)
}

func setEchoReplyFilter(fd int, v6 bool) error {
	if !v6 {
		// ICMP_FILTER at SOL_RAW: a set bit blocks that type, so pass only type 0.
		mask := ^uint32(1 << typeEchoReply4)
		return syscall.SetsockoptInt(fd, 255, 1, int(int32(mask)))
	}
	return syscall.SetsockoptString(fd, syscall.IPPROTO_ICMPV6, 1, string(icmp6FilterBytes(icmp6EchoReplyFilter())))
}

// icmp6EchoReplyFilter is an icmp6_filter that blocks every type but echo reply; a set bit blocks.
func icmp6EchoReplyFilter() [8]uint32 {
	var f [8]uint32
	for i := range f {
		f[i] = ^uint32(0)
	}
	f[typeEchoReply6/32] &^= 1 << (typeEchoReply6 % 32)
	return f
}

func icmp6FilterBytes(f [8]uint32) []byte {
	b := make([]byte, 32)
	for i, w := range f {
		binary.NativeEndian.PutUint32(b[4*i:], w)
	}
	return b
}

func isDenied(err error) bool {
	return errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)
}

func open(v6 bool) (pc net.PacketConn, raw bool, err error) {
	pc, err = openSocket(v6, false)
	if err == nil {
		return pc, false, nil
	}
	if !isDenied(err) {
		return nil, false, fmt.Errorf("icmp socket: %w", err)
	}
	if geteuid() != 0 {
		return nil, false, fmt.Errorf("%w; set net.ipv4.ping_group_range to include gid %d", ErrNotPermitted, os.Getegid())
	}
	if pc, err = openSocket(v6, true); err != nil {
		return nil, false, fmt.Errorf("icmp raw socket: %w", err)
	}
	return pc, true, nil
}

// Probe reports how Echo would open its socket: "datagram" or "raw (root)", or the reason it cannot.
func Probe() (string, error) {
	pc, raw, err := open(false)
	if err != nil {
		return "", err
	}
	pc.Close()
	if raw {
		return "raw (root)", nil
	}
	return "datagram", nil
}

func ipOf(a net.Addr) net.IP {
	switch v := a.(type) {
	case *net.UDPAddr:
		return v.IP
	case *net.IPAddr:
		return v.IP
	}
	return nil
}

// Echo sends count echo requests to ip, interval apart, and returns one round-trip time per echo, -1 for a lost one. It opens one socket and closes it before returning.
func Echo(ctx context.Context, ip net.IP, count int, timeout, interval time.Duration) ([]time.Duration, error) {
	if err := Validate(ip); err != nil {
		return nil, err
	}
	if count < 1 || count > maxEchoCount || timeout <= 0 || interval < 0 {
		return nil, errors.New("icmpecho: count or timeout out of range")
	}
	v6 := ip.To4() == nil
	if !v6 {
		ip = ip.To4()
	}
	pc, raw, err := open(v6)
	if err != nil {
		return nil, err
	}
	defer pc.Close()
	stop := context.AfterFunc(ctx, func() {
		defer safego.Catch("icmpecho", nil)
		_ = pc.SetReadDeadline(time.Unix(1, 0))
	})
	defer stop()

	var ids [4]byte
	if _, err := rand.Read(ids[:]); err != nil {
		return nil, err
	}
	id, seq0 := uint16(ids[0])<<8|uint16(ids[1]), uint16(ids[2])<<8|uint16(ids[3])
	var dst net.Addr = &net.UDPAddr{IP: ip}
	if raw {
		dst = &net.IPAddr{IP: ip}
	}

	rtts := make([]time.Duration, count)
	sentAt := make([]time.Time, count)
	done := make([]bool, count)
	sent := make(map[uint16][]byte, count)
	for i := range rtts {
		rtts[i] = -1
	}
	start := time.Now()
	next, nsent, pending := start, 0, count
	buf := make([]byte, maxPacket+1)
	for {
		now := time.Now()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if nsent < count && !now.Before(next) {
			payload := make([]byte, PayloadSize)
			if _, err := rand.Read(payload); err != nil {
				return nil, err
			}
			seq := seq0 + uint16(nsent)
			sent[seq] = payload
			sentAt[nsent] = now
			if _, err := pc.WriteTo(marshalEcho(v6, id, seq, payload), dst); err != nil {
				return nil, fmt.Errorf("icmp send: %w", err)
			}
			nsent++
			next = start.Add(time.Duration(nsent) * interval)
			continue
		}
		deadline := now.Add(timeout)
		if nsent < count {
			deadline = next
		}
		for j := 0; j < nsent; j++ {
			if done[j] {
				continue
			}
			if exp := sentAt[j].Add(timeout); !exp.After(now) {
				done[j] = true
				pending--
			} else if exp.Before(deadline) {
				deadline = exp
			}
		}
		if nsent == count && pending == 0 {
			return rtts, nil
		}
		_ = pc.SetReadDeadline(deadline)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			if cerr := ctx.Err(); cerr != nil {
				return nil, cerr
			}
			return nil, fmt.Errorf("icmp receive: %w", err)
		}
		at := time.Now()
		if n > maxPacket || !ip.Equal(ipOf(from)) {
			continue
		}
		seq, ok := parseReply(buf[:n], v6, raw, id, sent)
		if !ok {
			continue
		}
		i := int(seq - seq0)
		if i < 0 || i >= nsent || done[i] || at.Sub(sentAt[i]) > timeout {
			continue
		}
		rtts[i], done[i] = at.Sub(sentAt[i]), true
		pending--
	}
}
