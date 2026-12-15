package trinetra

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

type releaseOpener interface {
	OpenRelease(ctx context.Context, version, name string) (io.ReadCloser, error)
	OpenChannel(ctx context.Context, name string) (io.ReadCloser, error)
}

// fleetReleaseSource reads releases from the fleet master. It is transport only: callers
// verify everything it returns with update.FetchRelease, FetchVerified and CheckPolicy.
type fleetReleaseSource struct{ c releaseOpener }

var _ update.Source = fleetReleaseSource{}

func mapReleaseErr(err error) error {
	if errors.Is(err, fleet.ErrReleaseNotFound) && !errors.Is(err, fleet.ErrNoRelay) {
		return fmt.Errorf("%w: %v", update.ErrNotFound, err)
	}
	return err
}

func (s fleetReleaseSource) ReleaseAsset(ctx context.Context, version, name string) (io.ReadCloser, error) {
	if !update.ValidAssetName(name) {
		return nil, fmt.Errorf("update: bad asset name %q", name)
	}
	rc, err := s.c.OpenRelease(ctx, version, name)
	return rc, mapReleaseErr(err)
}

func (s fleetReleaseSource) ChannelAsset(ctx context.Context, name string) (io.ReadCloser, error) {
	if !update.ValidAssetName(name) {
		return nil, fmt.Errorf("update: bad asset name %q", name)
	}
	rc, err := s.c.OpenChannel(ctx, name)
	return rc, mapReleaseErr(err)
}
