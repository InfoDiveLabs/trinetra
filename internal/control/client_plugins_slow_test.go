package control

import (
	"bufio"
	"net"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestPluginInstallAndUpdateOutlastCallTimeout(t *testing.T) {
	orig := callTimeout
	callTimeout = 100 * time.Millisecond
	t.Cleanup(func() { callTimeout = orig })

	path := shortSocketPath(t)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				r := bufio.NewReader(conn)
				var h hello
				if readFrame(r, &h) != nil || writeFrame(conn, hello{Hello: helloMagic, Version: ProtocolVersion}) != nil {
					return
				}
				for {
					var req request
					if readFrame(r, &req) != nil {
						return
					}
					time.Sleep(400 * time.Millisecond)
					res := `{}`
					if req.Method == "Plugins.Update" {
						res = `[]`
					}
					if writeFrame(conn, response{ID: req.ID, OK: true, Result: []byte(res)}) != nil {
						return
					}
				}
			}()
		}
	}()

	client, err := Dial(path, "")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()
	m := client.Plugins()

	if _, err := m.Install(plugin.InstallRequest{Ref: "uptime"}); err != nil {
		t.Errorf("Install slower than callTimeout: %v", err)
	}
	if _, err := m.Update(plugin.UpdateRequest{}); err != nil {
		t.Errorf("Update slower than callTimeout: %v", err)
	}
}
