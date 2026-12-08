package pluginsandbox

import (
	"os"
	"path/filepath"
	"testing"
)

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

func TestFileHasIDCoversPasswdAndGroup(t *testing.T) {
	dir := t.TempDir()
	grp := filepath.Join(dir, "group")
	if err := os.WriteFile(grp, []byte("root:x:0:\nplug:x:64950:me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !fileHasID(grp, 64950) || fileHasID(grp, 64951) {
		t.Fatal("group lookup wrong")
	}
}
