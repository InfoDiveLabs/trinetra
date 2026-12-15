package errlogtest

import (
	"fmt"
	"testing"
)

func TestNewCapturesLines(t *testing.T) {
	l, lines := New(t)
	l.Infof("a %d", 1)
	l.With("k", "v").Warnf("b")
	l.Errorf("c")
	l.Panic("x", nil, "")
	got := fmt.Sprint(lines())
	if want := "[{INFO a 1} {WARN b} {ERROR c} {ERROR panic: x}]"; got != want {
		t.Fatalf("got %s", got)
	}
}
