package pluginsandbox

import "testing"

func TestAllocateUIDSkipsUsed(t *testing.T) {
	got, err := AllocateUID(func(uid int) bool { return uid == UIDMin || uid == UIDMin+1 })
	if err != nil || got != UIDMin+2 {
		t.Fatalf("got %d, %v", got, err)
	}
	got, err = AllocateUID(func(int) bool { return false })
	if err != nil || got != UIDMin {
		t.Fatalf("got %d, %v", got, err)
	}
}

func TestAllocateUIDExhausted(t *testing.T) {
	if _, err := AllocateUID(func(int) bool { return true }); err == nil {
		t.Fatal("expected exhaustion error")
	}
}
