//go:build linux

package icmpecho

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func failDatagram(t *testing.T, e error) {
	t.Helper()
	prev := openSocket
	openSocket = func(v6, raw bool) (net.PacketConn, error) {
		if !raw {
			return nil, e
		}
		return prev(v6, raw)
	}
	t.Cleanup(func() { openSocket = prev })
}

func TestEchoLoopback(t *testing.T) {
	rtts, err := Echo(context.Background(), net.ParseIP("127.0.0.1"), 2, time.Second, 50*time.Millisecond)
	if errors.Is(err, ErrNotPermitted) && os.Geteuid() != 0 {
		t.Skipf("unprivileged ping unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(rtts) != 2 || rtts[0] < 0 || rtts[1] < 0 {
		t.Fatalf("rtts = %v", rtts)
	}
}

func TestEchoRawFallback(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	failDatagram(t, syscall.EACCES)
	rtts, err := Echo(context.Background(), net.ParseIP("127.0.0.1"), 1, time.Second, 50*time.Millisecond)
	if err != nil || len(rtts) != 1 || rtts[0] < 0 {
		t.Fatalf("rtts=%v err=%v", rtts, err)
	}
}

func TestEchoNotPermittedMessage(t *testing.T) {
	failDatagram(t, syscall.EPERM)
	prev := geteuid
	geteuid = func() int { return 1000 }
	t.Cleanup(func() { geteuid = prev })
	_, err := Echo(context.Background(), net.ParseIP("127.0.0.1"), 1, time.Second, 50*time.Millisecond)
	if !errors.Is(err, ErrNotPermitted) || !strings.Contains(err.Error(), "net.ipv4.ping_group_range") {
		t.Fatalf("err = %v", err)
	}
}

func TestEchoRefusesBadArguments(t *testing.T) {
	prev := openSocket
	openSocket = func(bool, bool) (net.PacketConn, error) { t.Fatal("socket opened"); return nil, nil }
	t.Cleanup(func() { openSocket = prev })
	for _, ip := range []string{"224.0.0.1", "0.0.0.0", "255.255.255.255"} {
		if _, err := Echo(context.Background(), net.ParseIP(ip), 1, time.Second, 0); err == nil {
			t.Errorf("%s pinged", ip)
		}
	}
	if _, err := Echo(context.Background(), net.ParseIP("127.0.0.1"), 0, time.Second, 0); err == nil {
		t.Error("count 0 accepted")
	}
}

func TestEchoLoopbackV6(t *testing.T) {
	rtts, err := Echo(context.Background(), net.ParseIP("::1"), 1, time.Second, 50*time.Millisecond)
	if err != nil {
		t.Skipf("ipv6 ping unavailable: %v", err)
	}
	if len(rtts) != 1 {
		t.Fatalf("rtts = %v", rtts)
	}
	if rtts[0] < 0 {
		t.Skip("no reply from ::1 (ipv6 disabled?)")
	}
}

func TestICMP6FilterPassesOnlyEchoReply(t *testing.T) {
	f := icmp6EchoReplyFilter()
	for i, w := range f {
		want := ^uint32(0)
		if i == typeEchoReply6/32 {
			want &^= 1 << (typeEchoReply6 % 32)
		}
		if w != want {
			t.Errorf("word %d = %#x, want %#x", i, w, want)
		}
	}
	b := icmp6FilterBytes(f)
	if len(b) != 32 || binary.NativeEndian.Uint32(b[16:]) != f[4] {
		t.Fatalf("bytes %x", b)
	}
}
