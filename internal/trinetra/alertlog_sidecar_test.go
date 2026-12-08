package trinetra

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordDeliveriesNeverRewritesAlertLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alertlog.jsonl")
	l := NewAlertLog(path)
	_ = l.AppendAlertEvent(AlertEvent{Time: 100, Key: "cpu", Kind: "fire"})
	before, _ := os.ReadFile(path)
	for i := 0; i < 5; i++ {
		if err := l.RecordDeliveries("cpu", "fire", 100, []Delivery{{Channel: "tg", OK: i == 4}}); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Errorf("alert log changed by deliveries:\nbefore %q\nafter  %q", before, after)
	}
	_ = l.AppendAlertEvent(AlertEvent{Time: 200, Key: "cpu", Kind: "recover"})
	grown, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(grown), string(before)) {
		t.Error("append did not preserve byte prefix")
	}
	evs, _ := l.AlertEventsSince(0)
	if len(evs) != 2 || len(evs[0].Delivered) != 1 || !evs[0].Delivered[0].OK {
		t.Errorf("merged = %+v", evs)
	}
}

func TestDeliverySidecarMergesWithInlineDelivered(t *testing.T) {
	l := NewAlertLog(filepath.Join(t.TempDir(), "alertlog.jsonl"))
	_ = l.AppendAlertEvent(AlertEvent{Time: 100, Key: "cpu", Kind: "fire", Delivered: []Delivery{{Channel: "tg", OK: false, Err: "x"}, {Channel: "old", OK: true}}})
	_ = l.RecordDeliveries("cpu", "fire", 100, []Delivery{{Channel: "tg", OK: true}, {Channel: "mail", OK: true}})
	evs, _ := l.AlertEventsSince(0)
	if len(evs) != 1 {
		t.Fatalf("evs = %+v", evs)
	}
	got := map[string]bool{}
	for _, d := range evs[0].Delivered {
		got[d.Channel] = d.OK
	}
	if len(evs[0].Delivered) != 3 || !got["tg"] || !got["old"] || !got["mail"] {
		t.Errorf("delivered = %+v", evs[0].Delivered)
	}
}

func TestDeliverySidecarIgnoresMalformedAndMissing(t *testing.T) {
	l := NewAlertLog(filepath.Join(t.TempDir(), "alertlog.jsonl"))
	_ = l.AppendAlertEvent(AlertEvent{Time: 100, Key: "cpu", Kind: "fire"})
	evs, err := l.AlertEventsSince(0)
	if err != nil || len(evs) != 1 || len(evs[0].Delivered) != 0 {
		t.Fatalf("missing sidecar: %+v %v", evs, err)
	}
	_ = l.RecordDeliveries("cpu", "fire", 100, []Delivery{{Channel: "tg", OK: true}})
	f, _ := os.OpenFile(l.deliveriesPath(), os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString("{not json\n\n")
	f.Close()
	evs, err = l.AlertEventsSince(0)
	if err != nil || len(evs[0].Delivered) != 1 {
		t.Errorf("malformed line broke merge: %+v %v", evs, err)
	}
}

func TestPruneAlertLogPrunesDeliverySidecar(t *testing.T) {
	l := NewAlertLog(filepath.Join(t.TempDir(), "alertlog.jsonl"))
	_ = l.AppendAlertEvent(AlertEvent{Time: 100, Key: "a", Kind: "fire"})
	_ = l.AppendAlertEvent(AlertEvent{Time: 900, Key: "b", Kind: "fire"})
	_ = l.RecordDeliveries("a", "fire", 100, []Delivery{{Channel: "tg", OK: true}})
	_ = l.RecordDeliveries("b", "fire", 900, []Delivery{{Channel: "tg", OK: true}})
	if err := l.PruneAlertLog(500); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(l.deliveriesPath())
	if strings.Contains(string(b), `"key":"a"`) || !strings.Contains(string(b), `"key":"b"`) {
		t.Errorf("sidecar after prune = %q", b)
	}
	evs, _ := l.AlertEventsSince(0)
	if len(evs) != 1 || len(evs[0].Delivered) != 1 {
		t.Errorf("evs = %+v", evs)
	}
}
