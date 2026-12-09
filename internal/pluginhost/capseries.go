package pluginhost

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// needCap runs need(id, method), resolves ref to id's bound provider and checks id holds the contract's permissions, extra, and for an unofficial, not explicitly bound contract the read permissions the provider holds.
func (h *Host) needCap(id, method, ref string, extra ...manifest.Permission) (capability.Bound, error) {
	if err := h.need(id, method); err != nil {
		return capability.Bound{}, err
	}
	if h.d.Caps == nil {
		return capability.Bound{}, protocol.ErrUnavailable
	}
	b, err := h.d.Caps.Resolve(id, ref)
	if err != nil {
		return capability.Bound{}, err
	}
	want := append(slices.Clone(b.Contract.RequiresPermissions), extra...)
	if err := h.need(id, method, want...); err != nil {
		return capability.Bound{}, err
	}
	if !b.Official && !b.Explicit {
		for _, p := range b.ProviderGranted {
			if !slices.Contains(capability.ReadPermissions, p) {
				continue
			}
			if err := h.need(id, method, p); err != nil {
				return capability.Bound{}, fmt.Errorf("%w: capability provider is not official; it needs the provider's read permissions or an explicit binding", protocol.ErrPermissionDenied)
			}
		}
	}
	return b, nil
}

// capSeriesBudget is the encoded size CapSeries fills, leaving room for the frame envelope.
const capSeriesBudget = protocol.MaxMessageBytes - 1024

func contractVisible(c capability.Contract, name string) bool {
	for _, s := range c.Series {
		if s.Since <= c.Minor {
			if _, ok := capability.MatchSeries(s.Pattern, name); ok {
				return true
			}
		}
	}
	return false
}

// CapSeries reads the bound provider's series that its contract declares, under their contract names; only this node is read.
func (h *Host) CapSeries(id string, r protocol.CapSeriesRequest) (protocol.CapSeriesResponse, error) {
	if err := h.need(id, protocol.MethodCapSeries); err != nil {
		return protocol.CapSeriesResponse{}, err
	}
	pair, tracked := h.limitPair(id, r.Capability)
	if tracked && !h.capCalls.take(pair, h.d.Now()) {
		h.capCalls.refuse(pair)
		return protocol.CapSeriesResponse{}, rateLimitedErr(pair.key)
	}
	b, err := h.needCap(id, protocol.MethodCapSeries, r.Capability)
	if err != nil {
		return protocol.CapSeriesResponse{}, err
	}
	if tracked {
		h.capCalls.note(pair, b.Provider)
	}
	match, err := b.Contract.Select(r.Pattern)
	if err != nil {
		return protocol.CapSeriesResponse{}, fmt.Errorf("%w: %v", protocol.ErrPermissionDenied, err)
	}
	if h.d.Series == nil || h.d.Core == nil {
		return protocol.CapSeriesResponse{}, protocol.ErrUnavailable
	}
	res := core.Resolution(r.Res)
	if res < core.ResRaw || res > core.ResAuto {
		res = core.ResAuto
	}
	out := protocol.CapSeriesResponse{Series: map[string][]protocol.SeriesPoint{}}
	size := 0
	for _, name := range h.d.Series.Names(b.Provider) {
		if !match(name) || !contractVisible(b.Contract, name) {
			continue
		}
		if len(out.Series) == protocol.MaxCapSeries {
			out.Truncated = true
			break
		}
		pts, err := h.d.Core.Series("plugin."+b.Provider+"."+name, r.From, r.To, res)
		if err != nil {
			return protocol.CapSeriesResponse{}, err
		}
		enc, err := json.Marshal(pts)
		if err != nil {
			return protocol.CapSeriesResponse{}, err
		}
		if size += len(enc) + len(name) + 4; size > capSeriesBudget {
			if len(out.Series) == 0 {
				return protocol.CapSeriesResponse{}, fmt.Errorf("%w: series too large; narrow the time range", protocol.ErrTooLarge)
			}
			out.Truncated = true
			break
		}
		out.Series[name] = pts
	}
	return out, nil
}
