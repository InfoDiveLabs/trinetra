package trinetra

import (
	"io"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
)

func TestFleetListenerHandshakeFloodKeepsDaemonRecord(t *testing.T) {
	j := errlog.Open(errlog.Options{Dir: t.TempDir(), Host: "me"})
	l := fleetListenerLog(io.Discard, j)
	for i := range 20000 {
		l.Printf("http: TLS handshake error from [2a01:4f8:c17:%x::%x]:%d: EOF", i, i%7, 40000+i%20000)
	}
	errlog.NewLogger(errlog.NewHandler(io.Discard, j), "daemon").Errorf("daemon: own record %d", 1)
	j.Flush(5 * time.Second)
	j.Close()
	var own, noise int
	if err := errlog.Scan(j.Dir(), func(r errlog.Record) bool {
		switch r.Component {
		case "daemon":
			own++
		case "fleet:listener":
			noise++
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if own != 1 || noise != 0 {
		t.Fatalf("daemon records %d, listener records %d", own, noise)
	}
}

func TestFleetListenerOtherLinesJournaled(t *testing.T) {
	j := errlog.Open(errlog.Options{Dir: t.TempDir(), Host: "me"})
	fleetListenerLog(io.Discard, j).Printf("http: panic serving %s: boom", "10.0.0.1:5")
	j.Close()
	var got []errlog.Record
	_ = errlog.Scan(j.Dir(), func(r errlog.Record) bool { got = append(got, r); return true })
	if len(got) != 1 || got[0].Component != "fleet:listener" {
		t.Fatalf("records %+v", got)
	}
}
