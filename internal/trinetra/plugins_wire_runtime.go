package trinetra

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"runtime"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/internal/pluginsandbox"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// wireRuntime builds the plugin lifecycle manager and its process supervisor.
func wireRuntime(d *pluginDeps) {
	logf := d.logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	store, err := pluginrt.OpenStore(d.stateDir, d.libDir)
	if err != nil {
		logf("plugins: runtime disabled: %v", err)
		return
	}
	currentPluginDeps = d
	pluginAudit = store.AppendAudit
	pluginActionAudit = store.AppendAudit
	pluginsandbox.RemoveStaleProbeCgroups()
	info := detectIsolation(pluginExecutor, pluginsAllowUnisolated(d), true)
	pluginIsolation.put(info)
	plugin.HostBindGap = daemonBindGap
	logf("plugins: isolation %s", describeIsolation(d))
	if info.Reasons != "" {
		logf("plugins: isolation: %s", info.Reasons)
	}
	recordIsolation(d, info)
	var mgr *pluginrt.Manager
	sup := newPluginSupervisor(d, func(id, reason string, current func() bool) {
		if mgr != nil {
			mgr.MarkFailedIf(id, reason, current)
		}
	})
	allow := func() bool { return d.getCfg == nil || d.getCfg().PluginsAllowUnverified() }
	policy := func() pluginrt.EnablePolicy {
		if d.getCfg == nil || d.getCfg() == nil {
			return pluginrt.EnablePolicy{AllowUnverified: true, UnverifiedMaxRisk: manifest.TierHigh}
		}
		c := d.getCfg()
		top, err := manifest.ParseTier(c.PluginsUnverifiedMaxRisk())
		if err != nil {
			top = manifest.TierLow
		}
		return pluginrt.EnablePolicy{AllowUnverified: c.PluginsAllowUnverified(), UnverifiedMaxRisk: top, AcceptPushedControl: c.PluginsAcceptPushedControl()}
	}
	mgr = pluginrt.NewManager(pluginrt.Deps{
		Store:           store,
		Registry:        func() plugin.Registry { return d.registry },
		Host:            func() plugin.HostRegistry { return d.hostReg },
		Supervisor:      sup,
		Fetch:           pluginFetch,
		AllowUnverified: allow,
		Policy:          policy,
		CoreVersion:     d.coreVersion,
		GOOS:            runtime.GOOS,
		GOARCH:          runtime.GOARCH,
		Now:             d.now,
		Validate:        manifest.ValidateValues,
		Coerce:          manifest.CoerceStrings,
		WithDefaults:    manifest.WithDefaults,
		Redact:          manifest.Redact,
		Logf:            logf,
		AllocateUID:     func(used func(uid int) bool) (int, error) { return allocateSandboxUID(d, used) },
		Isolation:       func() string { return describeIsolation(d) },
		Unisolated:      func() bool { return pluginsUnisolated(d) },
		HostPolicy:      func() pluginrt.HostPolicy { return pluginHostPolicy(d) },
		Catalog:         func() capability.Catalog { return catalogOf(d.registry) },
	})
	d.lifecycle = mgr
	d.caps = mgr
	d.inventory = mgr.Inventory()
	if d.registry != nil {
		d.starts = append(d.starts, func() { d.registry.OnRevoke(mgr.ApplyRevocations) })
	}
	d.starts = append(d.starts, mgr.StartEnabled)
	d.stops = append(d.stops, mgr.StopAll)
}

// catalogOf returns the registry's capability catalog, or nil when there is no registry or it carries none.
func catalogOf(r plugin.Registry) capability.Catalog {
	if r == nil {
		return nil
	}
	c, ok := r.(capability.Catalog)
	if !ok {
		return nil
	}
	if rv := reflect.ValueOf(r); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return nil
	}
	return c
}

func pluginFetch(ctx context.Context, url string) (io.ReadCloser, error) {
	client := &http.Client{
		Timeout: 10 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect to %s", req.URL.Scheme)
			}
			if len(via) > 5 {
				return fmt.Errorf("too many redirects")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	return resp.Body, nil
}

// allocateSandboxUID hands out a per-plugin uid only where plugins run under the root namespace jail.
func allocateSandboxUID(d *pluginDeps, used func(uid int) bool) (int, error) {
	if !pluginIsRoot() || currentIsolation(d).Tier != pluginrt.TierNSRoot {
		return 0, nil
	}
	return pluginsandbox.AllocateUID(func(uid int) bool { return used(uid) || pluginsandbox.SystemUIDInUse(uid) })
}
