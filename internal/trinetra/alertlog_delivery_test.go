package trinetra

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestAlertLogRecordDeliveriesUpdatesMatchingEvent(t *testing.T) {
	l := NewAlertLog(filepath.Join(t.TempDir(), "alerts.jsonl"))
	for _, ev := range []AlertEvent{
		{Time: 100, Key: "cpu", Kind: "fire", Severity: "warning"},
		{Time: 200, Key: "cpu", Kind: "recover", Severity: "info"},
	} {
		if err := l.AppendAlertEvent(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.RecordDeliveries("cpu", "fire", 100, []Delivery{{Channel: "tg", OK: false, Err: "boom"}}); err != nil {
		t.Fatal(err)
	}
	if err := l.RecordDeliveries("cpu", "fire", 100, []Delivery{{Channel: "tg", OK: true}, {Channel: "mail", OK: true}}); err != nil {
		t.Fatal(err)
	}
	got, err := l.AlertEventsSince(0)
	if err != nil || len(got) != 2 {
		t.Fatalf("events = %+v, err %v", got, err)
	}
	if len(got[0].Delivered) != 2 || !got[0].Delivered[0].OK || got[0].Delivered[0].Channel != "tg" || got[0].Delivered[1].Channel != "mail" {
		t.Errorf("fire deliveries = %+v, want retried tg replaced by OK plus mail", got[0].Delivered)
	}
	if len(got[1].Delivered) != 0 {
		t.Errorf("recover event picked up deliveries: %+v", got[1].Delivered)
	}
}

func TestQueueDeliveryOutcomesLandInAlertLog(t *testing.T) {
	l := NewAlertLog(filepath.Join(t.TempDir(), "alerts.jsonl"))
	ok := &fakeNotifier{name: "ok"}
	bad := &fakeNotifier{name: "bad", err: errors.New("down")}
	q := NewNotifierQueue(NewDispatcher([]Channel{allowAllChannel(ok), allowAllChannel(bad)}, time.Second), 8)
	attachDeliveryLog(q, l)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)

	a := Alert{Key: "disk", Title: "disk full", Severity: SevWarning, Kind: "fire", Source: "anomaly", Time: 1234}
	enqueueAndLog(l, newEventBus(), q, a, false)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		evs, _ := l.AlertEventsSince(0)
		if len(evs) == 1 && len(evs[0].Delivered) == 2 {
			if got := deliveredChannels(evs[0].Delivered); len(got) != 1 || got[0] != "ok" {
				t.Fatalf("delivered channels = %v, want [ok]", got)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	evs, _ := l.AlertEventsSince(0)
	t.Fatalf("delivery outcomes never reached the alert log: %+v", evs)
}
