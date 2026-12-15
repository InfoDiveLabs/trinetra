// Package icmpecho sends ICMP echo requests for the daemon, so plugins never need raw sockets.
package icmpecho

import (
	"bytes"
	"errors"
	"fmt"
	"net"
)

const (
	typeEchoRequest4 = 8
	typeEchoReply4   = 0
	typeEchoRequest6 = 128
	typeEchoReply6   = 129

	// PayloadSize is the length of the data every echo carries.
	PayloadSize = 32
	maxPacket   = 1500
)

// ErrUnsupported is returned where echo sockets are not implemented.
var ErrUnsupported = errors.New("icmpecho: ping is not supported on this platform")

// Validate refuses targets that are not a single host: unspecified, multicast and the limited broadcast address.
func Validate(ip net.IP) error {
	switch {
	case len(ip) != net.IPv4len && len(ip) != net.IPv6len:
		return errors.New("not an IP address")
	case ip.IsUnspecified():
		return fmt.Errorf("%s is the unspecified address", ip)
	case ip.IsMulticast():
		return fmt.Errorf("%s is a multicast address", ip)
	case ip.Equal(net.IPv4bcast):
		return fmt.Errorf("%s is the broadcast address", ip)
	}
	return nil
}

func checksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

// marshalEcho builds an echo request; an ICMPv6 checksum is left for the kernel to fill.
func marshalEcho(v6 bool, id, seq uint16, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	b[0] = typeEchoRequest4
	if v6 {
		b[0] = typeEchoRequest6
	}
	b[4], b[5], b[6], b[7] = byte(id>>8), byte(id), byte(seq>>8), byte(seq)
	copy(b[8:], payload)
	if !v6 {
		c := checksum(b)
		b[2], b[3] = byte(c>>8), byte(c)
	}
	return b
}

// parseReply returns the sequence of pkt when it is an echo reply to one of sent: same sequence, same payload bytes and, on the raw path, same identifier.
// The Go net package has already removed any IPv4 header from pkt.
func parseReply(pkt []byte, v6, raw bool, id uint16, sent map[uint16][]byte) (uint16, bool) {
	if len(pkt) < 8 || len(pkt) > maxPacket {
		return 0, false
	}
	want := byte(typeEchoReply4)
	if v6 {
		want = typeEchoReply6
	}
	if pkt[0] != want || pkt[1] != 0 {
		return 0, false
	}
	if !v6 && checksum(pkt) != 0 {
		return 0, false
	}
	if raw && uint16(pkt[4])<<8|uint16(pkt[5]) != id {
		return 0, false
	}
	seq := uint16(pkt[6])<<8 | uint16(pkt[7])
	data, ok := sent[seq]
	if !ok || !bytes.Equal(pkt[8:], data) {
		return 0, false
	}
	return seq, true
}
