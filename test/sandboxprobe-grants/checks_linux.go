//go:build linux

package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
	"github.com/InfoDiveLabs/trinetra/test/sandboxprobe/probekit"
)

const (
	logDir         = "/var/log/trinetra-probe/"
	knownContent   = "trinetra-probe-known-content\n"
	rotatedContent = "trinetra-probe-rotated-content\n"
)

func read(p *pluginsdk.Plugin, name string) (protocol.ReadLogFileResponse, error) {
	return p.ReadLogFile(protocol.ReadLogFileRequest{Path: logDir + name})
}

func collect(p *pluginsdk.Plugin, dir string) map[string]bool {
	r := map[string]bool{}
	cur, err := read(p, "a.log")
	got := string(cur.Data)
	r["log_granted"] = err == nil && (got == knownContent || got == rotatedContent)
	_, err = read(p, "link.log")
	r["log_symlink"] = err != nil
	_, err = read(p, "other.txt")
	r["log_outside"] = err != nil
	r["log_rotated"] = rotated(dir, cur.ID, got)
	pr, err := p.Ping(protocol.PingRequest{Host: "127.0.0.1", Count: 1})
	r["ping_loopback"] = err == nil && pr.Received >= 1
	if !r["ping_loopback"] {
		log.Printf("ping: %+v err=%v", pr, err)
	}

	grew := probekit.Attempt(dir, "mem384", func() bool { return probekit.Resident(384) })
	if grew == "" {
		return nil
	}
	over := probekit.Attempt(dir, "mem768", func() bool { return probekit.Resident(768) })
	if over == "" {
		return nil
	}
	r["mem_raised"] = grew == "ok" && over != "ok"
	return r
}

func rotated(dir, id, content string) bool {
	if id == "" {
		return false
	}
	path := filepath.Join(dir, "log.id")
	if b, err := os.ReadFile(path); err == nil {
		log.Printf("rotation: stored id %q, current id %q, content %q", strings.TrimSpace(string(b)), id, content)
		return strings.TrimSpace(string(b)) != id && content == rotatedContent
	}
	if content == knownContent {
		_ = os.WriteFile(path, []byte(id), 0o600)
	}
	return false
}
