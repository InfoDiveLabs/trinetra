package registry

import (
	"context"
	"errors"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestRefreshWithoutKeysDoesNotLog(t *testing.T) {
	log, logs := errlogtest.New(t)
	r := New(Options{Dir: t.TempDir(), Log: log})
	if err := r.Refresh(context.Background()); !errors.Is(err, protocol.ErrNoRegistryKeys) {
		t.Fatalf("err = %v, want ErrNoRegistryKeys", err)
	}
	if got := logs(); len(got) != 0 {
		t.Fatalf("logged %d lines for a build without registry keys: %v", len(got), got)
	}
}
