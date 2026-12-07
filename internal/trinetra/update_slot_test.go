package trinetra

import (
	"errors"
	"testing"
)

func TestUpdateSlotExclusive(t *testing.T) {
	s := &updateSlot{}
	done, err := s.begin()
	if err != nil {
		t.Fatal(err)
	}
	if busy, _ := s.progress(); !busy {
		t.Fatal("slot must report in progress")
	}
	if _, err := s.begin(); !errors.Is(err, errUpdateAlreadyRunning) {
		t.Fatalf("second begin = %v, want errUpdateAlreadyRunning", err)
	}
	done(nil)
	if busy, _ := s.progress(); busy {
		t.Fatal("slot must be free after done")
	}
	if _, err := s.begin(); err != nil {
		t.Fatalf("begin after done: %v", err)
	}
}

func TestUpdateSlotRecordsLastError(t *testing.T) {
	s := &updateSlot{}
	done, _ := s.begin()
	done(errors.New("boom"))
	if busy, last := s.progress(); busy || last != "boom" {
		t.Fatalf("progress = %v %q", busy, last)
	}
	done, _ = s.begin()
	done(nil)
	if _, last := s.progress(); last != "" {
		t.Fatalf("a success must clear the last error, got %q", last)
	}
	done, _ = s.begin()
	done(errors.New("again"))
	s.abort()
	if busy, last := s.progress(); busy || last != "again" {
		t.Fatalf("abort must free the slot and keep the error: %v %q", busy, last)
	}
}

func TestInprocAPISharesInjectedSlot(t *testing.T) {
	slot := &updateSlot{}
	a := &inprocAPI{updates: slot}
	if _, err := slot.begin(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.beginUpdateWork(); !errors.Is(err, errUpdateAlreadyRunning) {
		t.Fatalf("inprocAPI must see the shared slot busy: %v", err)
	}
	var zero inprocAPI
	if _, err := zero.beginUpdateWork(); err != nil {
		t.Fatalf("a literal inprocAPI must get its own slot: %v", err)
	}
}
