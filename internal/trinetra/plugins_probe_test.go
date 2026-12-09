//go:build linux

package trinetra

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestProbeRunEnvironment(t *testing.T) {
	out, exit, err := runHostProbe(context.Background(), []string{"env"}, 4096)
	if err != nil || exit != 0 {
		t.Fatalf("%v %d", err, exit)
	}
	s := string(out)
	if !strings.Contains(s, "LC_ALL=C\n") || !strings.Contains(s, "PATH="+probePath+"\n") || strings.Count(s, "\n") != 2 {
		t.Fatalf("env: %q", s)
	}
}

func TestProbeRunKillsGroupAndCapsOutput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := runHostProbe(ctx, []string{"sh", "-c", "sleep 30 & sleep 30"}, 64)
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
	out, exit, err := runHostProbe(context.Background(), []string{"sh", "-c", "yes | head -c 100000; exit 4"}, 100)
	if err != nil || exit != 4 || len(out) != 100 {
		t.Fatalf("%d %d %v", len(out), exit, err)
	}
	if _, _, err := runHostProbe(context.Background(), []string{"no-such-binary-x"}, 10); err == nil {
		t.Fatal("want error")
	}
}
