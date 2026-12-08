package pluginhost

import (
	"fmt"
	"slices"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
)

// needCap runs need(id, method), resolves ref to id's bound provider and checks id holds the contract's permissions, extra, and for an unofficial contract the read permissions the provider holds.
func (h *Host) needCap(id, method, ref string, extra ...plugin.Permission) (capability.Bound, error) {
	if err := h.need(id, method); err != nil {
		return capability.Bound{}, err
	}
	if h.d.Caps == nil {
		return capability.Bound{}, plugin.ErrUnavailable
	}
	b, err := h.d.Caps.Resolve(id, ref)
	if err != nil {
		return capability.Bound{}, err
	}
	want := append(slices.Clone(b.Contract.RequiresPermissions), extra...)
	if err := h.need(id, method, want...); err != nil {
		return capability.Bound{}, err
	}
	if !b.Official {
		for _, p := range b.ProviderGranted {
			if !slices.Contains(capability.ReadPermissions, p) {
				continue
			}
			if err := h.need(id, method, p); err != nil {
				return capability.Bound{}, fmt.Errorf("%w: capability provider is not official; bind it explicitly", plugin.ErrPermissionDenied)
			}
		}
	}
	return b, nil
}

const (
	capSeriesBudget   = plugin.MaxMessageBytes * 3 / 4
	capPointBytes     = 52
	capSeriesOverhead = 8
)

// newerThanProvider returns the since of a series declaration that query selects but the provider's minor predates.
func newerThanProvider(c capability.Contract, query string) (int, bool) {
	for _, s := range c.Series {
		if s.Since <= c.Minor {
			continue
		}
		one := c
		one.Series = []capability.SeriesDecl{s}
		if _, err := one.Select(query); err == nil {
			return s.Since, true
		}
	}
	return 0, false
}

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
func (h *Host) CapSeries(id string, r plugin.CapSeriesRequest) (plugin.CapSeriesResponse, error) {
	b, err := h.needCap(id, plugin.MethodCapSeries, r.Capability)
	if err != nil {
		return plugin.CapSeriesResponse{}, err
	}
	if since, ok := newerThanProvider(b.Contract, r.Pattern); ok {
		return plugin.CapSeriesResponse{}, fmt.Errorf("%w: %s requires %s.%d", plugin.ErrPermissionDenied, r.Pattern, b.Contract.Capability, since)
	}
	match, err := b.Contract.Select(r.Pattern)
	if err != nil {
		return plugin.CapSeriesResponse{}, fmt.Errorf("%w: %v", plugin.ErrPermissionDenied, err)
	}
	if h.d.Series == nil || h.d.Core == nil {
		return plugin.CapSeriesResponse{}, plugin.ErrUnavailable
	}
	res := core.Resolution(r.Res)
	if res < core.ResRaw || res > core.ResAuto {
		res = core.ResAuto
	}
	out := plugin.CapSeriesResponse{Series: map[string][]core.SeriesPoint{}}
	size := 0
	for _, name := range h.d.Series.Names(b.Provider) {
		if !match(name) || !contractVisible(b.Contract, name) {
			continue
		}
		if len(out.Series) == plugin.MaxCapSeries {
			out.Truncated = true
			break
		}
		pts, err := h.d.Core.Series("plugin."+b.Provider+"."+name, r.From, r.To, res)
		if err != nil {
			return plugin.CapSeriesResponse{}, err
		}
		if size += len(pts)*capPointBytes + len(name) + capSeriesOverhead; size > capSeriesBudget {
			if len(out.Series) == 0 {
				return plugin.CapSeriesResponse{}, fmt.Errorf("%w: series %s is too large", plugin.ErrTooLarge, name)
			}
			out.Truncated = true
			break
		}
		out.Series[name] = pts
	}
	return out, nil
}
