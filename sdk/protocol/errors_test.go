package protocol

import (
	"errors"
	"fmt"
	"testing"
)

func TestWireErrorRebuildsSentinels(t *testing.T) {
	for _, s := range Sentinels {
		msg := fmt.Errorf("%w: some reason", s).Error()
		err := WireError(msg)
		if !errors.Is(err, s) || err.Error() != msg {
			t.Fatalf("%v: %v", s, err)
		}
		for _, o := range Sentinels {
			if o != s && errors.Is(err, o) {
				t.Fatalf("%v also is %v", s, o)
			}
		}
	}
	if err := WireError("boom"); err == nil || err.Error() != "boom" || errors.Is(err, ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	if WireError("") != nil {
		t.Fatal("empty")
	}
}
