package rollout

import (
	"testing"
	"time"
)

func TestWindowEmptyAlwaysOpen(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var w Window
	if !w.Open(now) {
		t.Fatal("empty window must be open")
	}
	if n, ok := w.NextOpen(now); !ok || !n.Equal(now) {
		t.Fatalf("next open = %v %v", n, ok)
	}
}

func TestWindowAcrossMidnight(t *testing.T) {
	w := Window{Weekdays: []int{0}, From: "22:00", To: "02:00", TZ: "UTC"}
	// 2026-12-06 is a Sunday.
	if !w.Open(time.Date(2026, 12, 6, 23, 0, 0, 0, time.UTC)) {
		t.Fatal("sunday 23:00 open")
	}
	if !w.Open(time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)) {
		t.Fatal("monday 01:00 open (owned by sunday)")
	}
	if w.Open(time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)) {
		t.Fatal("end is exclusive")
	}
	if w.Open(time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC)) {
		t.Fatal("monday 23:00 closed")
	}
}

func TestWindowTZ(t *testing.T) {
	w := Window{From: "01:00", To: "03:00", TZ: "Asia/Kolkata"}
	// 01:30 IST is 20:00 UTC the previous day.
	if !w.Open(time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)) {
		t.Fatal("open in IST")
	}
	if w.Open(time.Date(2026, 12, 7, 1, 30, 0, 0, time.UTC)) {
		t.Fatal("01:30 UTC is 07:00 IST, closed")
	}
}

func TestWindowNextOpen(t *testing.T) {
	w := Window{Weekdays: []int{1}, From: "02:00", To: "05:00", TZ: "UTC"}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) // Monday noon
	n, ok := w.NextOpen(now)
	want := time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC)
	if !ok || !n.Equal(want) {
		t.Fatalf("next = %v %v want %v", n, ok, want)
	}
	in := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	if n, ok := w.NextOpen(in); !ok || !n.Equal(in) {
		t.Fatalf("inside window next = %v %v", n, ok)
	}
}
