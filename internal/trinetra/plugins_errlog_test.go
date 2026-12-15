package trinetra

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestPluginLogLinesUnchanged(t *testing.T) {
	fastSupervisor(t)
	buf, j := withJournal(t)

	sink := pluginhost.NewLogSink(errlog.For("plugins"), nil)
	if err := sink.Log("demo", protocol.LogEntry{Level: "error", Message: "bad\nthing"}); err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1000, 0)
	lim := &logLimiter{now: func() time.Time { return now }}
	l := &lineLogger{log: errlog.For("plugin:demo"), prefix: "plugin demo: ", lim: lim}
	for i := 0; i < pluginLogLinesPerS+2; i++ {
		_, _ = l.Write([]byte("x\n"))
	}
	now = now.Add(2 * time.Second)
	_, _ = l.Write([]byte("y\n"))

	rec, bin := pluginTestRecord(t, "binary")
	var mu sync.Mutex
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		mu.Lock()
		defer mu.Unlock()
		p := newFakeProc()
		p.exit(errors.New("boom"))
		return p, nil
	})
	failed := make(chan string, 1)
	clock := time.Unix(1_700_000_000, 0)
	var cmu sync.Mutex
	d := &pluginDeps{deliverAlert: func(Alert) {}, now: func() time.Time {
		cmu.Lock()
		defer cmu.Unlock()
		clock = clock.Add(10 * time.Second)
		return clock
	}}
	sup := newPluginSupervisor(d, func(id, reason string, _ func() bool) { failed <- reason })
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("breaker did not trip")
	}
	_ = sup.Stop("demo")

	var want strings.Builder
	want.WriteString("plugin demo: [error] bad thing\n")
	for i := 0; i < pluginLogLinesPerS; i++ {
		want.WriteString("plugin demo: x\n")
	}
	want.WriteString("plugin demo: 2 lines dropped\nplugin demo: y\n")
	for i := 0; i < 5; i++ {
		want.WriteString("plugin-demo: trinetra-plugin-demo exited: boom\n")
	}
	want.WriteString("plugin demo: crash loop: 5 crashes in 10 minutes; last error: boom\n")
	if got := buf.String(); got != want.String() {
		t.Fatalf("stderr:\n%s\nwant:\n%s", got, want.String())
	}

	var crash int
	for _, r := range flushedRecords(t, j) {
		if r.Component != "plugin:demo" {
			t.Errorf("record from %s: %s", r.Component, r.Msg)
		}
		if strings.Contains(r.Msg, "crash loop") {
			crash++
		}
	}
	if crash != 1 {
		t.Fatalf("crash-loop records = %d, want 1", crash)
	}
}
