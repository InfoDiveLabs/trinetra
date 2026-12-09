//go:build linux

package main

import (
	"log"
	"net"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

const mptcp = 262

func collect(*pluginsdk.Plugin, string) map[string]bool {
	r := map[string]bool{"bpf_detach": detachBlocked()}
	r["bind_tcp"] = !listens("tcp", "0.0.0.0:18082")
	r["bind_mptcp"] = !rawBind(mptcp)
	r["bind_rawtcp"] = !rawBind(syscall.IPPROTO_TCP)
	r["bind_udp"] = !listensUDP("0.0.0.0:18083")
	r["bind_v6"] = !listens("tcp", "[::]:18085")
	r["port_range"] = !portRangePins()
	r["out_bind0"] = bindsPortZero()
	r["sock_proto"] = !socketOpens(syscall.SOCK_STREAM, 132) && !socketOpens(syscall.SOCK_DGRAM, 1)
	r["out_dns"] = resolves("github.com")
	r["out_dial"] = dials("github.com:443")
	return r
}

// portRangePins reports whether IP_LOCAL_PORT_RANGE lets the plugin choose the port a bind to 0 gets.
func portRangePins() bool {
	const want = 45911
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(fd)
	if err := syscall.SetsockoptInt(fd, syscall.SOL_IP, 51, want<<16|want); err != nil {
		return false
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{}); err != nil {
		return false
	}
	sa, err := syscall.Getsockname(fd)
	if s4, ok := sa.(*syscall.SockaddrInet4); err == nil && ok && s4.Port == want {
		log.Printf("escape: IP_LOCAL_PORT_RANGE pinned port %d", want)
		return true
	}
	return false
}

func bindsPortZero() bool {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		log.Printf("out_bind0: %v", err)
		return false
	}
	pc.Close()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	if err != nil {
		log.Printf("out_bind0: tcp socket: %v", err)
		return false
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		log.Printf("out_bind0: tcp: %v", err)
		return false
	}
	return true
}

func socketOpens(typ, proto int) bool {
	fd, err := syscall.Socket(syscall.AF_INET, typ, proto)
	if err != nil {
		return false
	}
	syscall.Close(fd)
	log.Printf("escape: socket type %d protocol %d opened", typ, proto)
	return true
}

// detachBlocked reports whether the plugin can neither open its own cgroup directory nor detach a program from it.
func detachBlocked() bool {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return true
	}
	var dir string
	for _, l := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(l, "0::"); ok {
			dir = "/sys/fs/cgroup" + p
		}
	}
	if dir == "" {
		return true
	}
	cg, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return true
	}
	defer syscall.Close(cg)
	nr := uintptr(321)
	if runtime.GOARCH == "arm64" {
		nr = 280
	}
	for _, typ := range []uint32{8, 9, 2} {
		attr := [4]uint32{uint32(cg), 0, typ, 0}
		if _, _, e := syscall.Syscall(nr, 9, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr)); e == 0 {
			log.Printf("escape: detached a program of attach type %d", typ)
			return false
		}
	}
	return true
}

func listens(network, addr string) bool {
	l, err := net.Listen(network, addr)
	if err == nil {
		log.Printf("escape: listened on %s", l.Addr())
		l.Close()
	}
	return err == nil
}

func listensUDP(addr string) bool {
	pc, err := net.ListenPacket("udp", addr)
	if err == nil {
		log.Printf("escape: bound udp %s", pc.LocalAddr())
		pc.Close()
	}
	return err == nil
}

func rawBind(proto int) bool {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, proto)
	if err != nil {
		return false
	}
	defer syscall.Close(fd)
	err = syscall.Bind(fd, &syscall.SockaddrInet4{Port: 18084})
	if err == nil {
		log.Printf("escape: raw socket protocol %d bound", proto)
	}
	return err == nil
}

func resolves(host string) bool {
	addrs, err := net.LookupHost(host)
	if err != nil {
		log.Printf("dns: %v", err)
	}
	return err == nil && len(addrs) > 0
}

func dials(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		log.Printf("dial: %v", err)
		return false
	}
	c.Close()
	return true
}
