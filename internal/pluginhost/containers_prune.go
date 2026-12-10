package pluginhost

import (
	"context"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var pruneJobTimeout = 10 * time.Minute

// DockerPrune starts a job that prunes dangling images, the build cache, or images no container uses that were created more than 24 hours ago.
func (h *Host) DockerPrune(id string, r protocol.DockerPruneRequest) (protocol.DockerPruneResponse, error) {
	var none protocol.DockerPruneResponse
	if err := h.need(id, protocol.MethodDockerPrune, manifest.PermDockerPrune); err != nil {
		return none, err
	}
	if !slices.Contains(manifest.InfoOf(manifest.PermDockerPrune).Verbs, r.What) {
		return none, denied("unknown prune %s", show(r.What))
	}
	if h.d.Actions == nil || h.d.Jobs == nil || h.d.DockerPrune == nil {
		return none, protocol.ErrUnavailable
	}
	c := Call{Plugin: id, Perm: manifest.PermDockerPrune, Verb: r.What, Target: "host", Ticket: r.Ticket, Kind: KindHost}
	if err := h.d.Actions.Precheck(c); err != nil {
		return none, err
	}
	run, err := h.d.Actions.Begin(c)
	if err != nil {
		return none, err
	}
	jid, err := h.d.Jobs.Start(id, KindHost, c.Target, JobOpts{Timeout: pruneJobTimeout, Done: run.End},
		func(ctx context.Context, out io.Writer) (any, error) {
			tail := &tailBuf{max: 4 << 10}
			ctx, tr := WithExecTrace(ctx)
			if raw := h.d.DockerPrune(ctx, r.What, io.MultiWriter(out, tail)); raw != nil {
				err := jobErr(ctx, raw, pruneJobTimeout)
				err = h.brokerFail(ctx, c, pruneJobTimeout, raw, err, tr)
				return nil, err
			}
			return protocol.PruneResult{ReclaimedBytes: reclaimedBytes(tail.String())}, nil
		})
	if err != nil {
		run.End(err)
		return none, err
	}
	return protocol.DockerPruneResponse{Job: jid}, nil
}

func reclaimedBytes(out string) int64 {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		v, ok := strings.CutPrefix(l, "Total reclaimed space:")
		if !ok {
			v, ok = strings.CutPrefix(l, "Total:")
		}
		if !ok {
			continue
		}
		mb, ok := ParseDecimalSize(strings.TrimSpace(v))
		if !ok || !(mb >= 0 && mb <= 9e12) {
			return 0
		}
		return int64(math.Round(mb * 1e6))
	}
	return 0
}

var decimalSizeUnits = []struct {
	suffix string
	toMB   float64
}{
	{"PB", 1000 * 1000 * 1000},
	{"TB", 1000 * 1000},
	{"GB", 1000},
	{"MB", 1},
	{"kB", 1.0 / 1000},
	{"B", 1.0 / (1000 * 1000)},
}

// ParseDecimalSize parses a Docker decimal (1000-based) size such as "2.1MB", "500kB", "1.2GB", "1.5TB" or "900B" into MB.
func ParseDecimalSize(s string) (float64, bool) {
	for _, u := range decimalSizeUnits {
		if strings.HasSuffix(s, u.suffix) {
			n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, u.suffix)), 64)
			if err != nil {
				return 0, false
			}
			return n * u.toMB, true
		}
	}
	return 0, false
}
