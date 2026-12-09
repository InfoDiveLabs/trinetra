package trinetra

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPruneAlertLogSkipsRewriteWhenNothingIsOld(t *testing.T) {
	l := NewAlertLog(filepath.Join(t.TempDir(), "alertlog.jsonl"))
	if err := l.AppendAlertEvent(AlertEvent{Time: 100, Key: "cpu", Kind: "fire"}); err != nil {
		t.Fatal(err)
	}
	if err := l.RecordDeliveries("cpu", "fire", 100, []Delivery{{Channel: "tg", OK: true}}); err != nil {
		t.Fatal(err)
	}
	logBefore, _ := os.Stat(l.path)
	sideBefore, _ := os.Stat(l.deliveriesPath())
	if err := l.PruneAlertLog(50); err != nil {
		t.Fatal(err)
	}
	logAfter, _ := os.Stat(l.path)
	sideAfter, _ := os.Stat(l.deliveriesPath())
	if !os.SameFile(logBefore, logAfter) {
		t.Fatal("alert log was rewritten although no event was older than the cutoff")
	}
	if !os.SameFile(sideBefore, sideAfter) {
		t.Fatal("delivery sidecar was rewritten although no record was older than the cutoff")
	}
	if err := l.PruneAlertLog(101); err != nil {
		t.Fatal(err)
	}
	if evs, _ := l.AlertEventsSince(0); len(evs) != 0 {
		t.Fatalf("events after prune = %v", evs)
	}
}
