package pluginsdk

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestFollowerListResetsBackoffAfterSuccess(t *testing.T) {
	calls := 0
	f := &follower{ctx: context.Background(), poll: time.Millisecond}
	f.listFn = func() (plugin.LogFilesResponse, error) {
		calls++
		if calls < 3 {
			return plugin.LogFilesResponse{}, fmt.Errorf("%w: slow down", plugin.ErrRateLimited)
		}
		return plugin.LogFilesResponse{}, nil
	}
	if _, err := f.list(); err != nil {
		t.Fatal(err)
	}
	if f.cur != 0 {
		t.Fatalf("backoff %v kept after a successful listing", f.cur)
	}
}
