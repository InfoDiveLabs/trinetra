//go:build linux

package main

import (
	"log"
	"net"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const mptcp = 262

func collect(*pluginsdk.Plugin, string) map[string]bool {
	return map[string]bool{
		"bind_tcp":    !listens("tcp", "0.0.0.0:18082"),
		"bind_mptcp":  !rawBind(mptcp),
		"bind_rawtcp": !rawBind(syscall.IPPROTO_TCP),
		"bind_udp":    !listensUDP("0.0.0.0:18083"),
		"out_dns":     resolves("github.com"),
		"out_dial":    dials("github.com:443"),
	}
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
