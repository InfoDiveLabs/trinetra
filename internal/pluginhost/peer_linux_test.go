//go:build linux

package pluginhost

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyPeerUID(t *testing.T) {
	sock := filepath.Join(sockDir(t), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := verifyPeerUID(conn, os.Getuid()); err != nil {
		t.Fatalf("own uid refused: %v", err)
	}
	if err := verifyPeerUID(conn, os.Getuid()+1); err == nil {
		t.Fatal("foreign uid accepted")
	}
}
