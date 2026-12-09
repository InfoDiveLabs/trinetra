package pluginsdk_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestJobStatusRoundTrip(t *testing.T) {
	h := pluginsdktest.New(t, "jb", nil, nil)
	h.SetJob(protocol.JobStatus{ID: "j1", State: protocol.JobOK, Output: "done", Started: 5, Ended: 9})
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("jb")})
	h.Start(p)
	var got pluginsdk.JobStatus
	got, err := p.JobStatus("j1")
	if err != nil || got.State != protocol.JobOK || got.Output != "done" || got.Ended != 9 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := p.JobStatus("nope"); !errors.Is(err, pluginsdk.ErrUnknownJob) || !strings.Contains(err.Error(), "unknown job") {
		t.Fatalf("%v", err)
	}
}

func withProbePerm(t *testing.T, name string, perm manifest.Permission) {
	t.Helper()
	protocol.ProbePerm[name] = perm
	t.Cleanup(func() { delete(protocol.ProbePerm, name) })
}

func TestProbeRoundTrip(t *testing.T) {
	withProbePerm(t, "uptime-raw", manifest.PermHostInfo)
	h := pluginsdktest.New(t, "pr", []manifest.Permission{manifest.PermHostInfo}, nil)
	h.SetProbe("uptime-raw", "", []byte("up 3 days"), 0, nil)
	h.SetProbe("unit-show", "a.service", []byte("x"), 2, nil)
	h.SetProbe("boom", "", nil, 0, protocol.ErrNeedsRoot)
	withProbePerm(t, "unit-show", manifest.PermHostInfo)
	withProbePerm(t, "boom", manifest.PermHostInfo)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("pr")})
	h.Start(p)
	var got pluginsdk.ProbeResponse
	got, err := p.Probe("uptime-raw", "")
	if err != nil || string(got.Output) != "up 3 days" || got.At == 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := p.Probe("unit-show", "a.service"); err != nil || got.ExitCode != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := p.Probe("unit-show", "b.service"); !errors.Is(err, pluginsdk.ErrProbeInstance) || !strings.Contains(err.Error(), "probe: unknown instance") {
		t.Fatalf("%v", err)
	}
	if _, err := p.Probe("boom", ""); !errors.Is(err, pluginsdk.ErrNeedsRoot) {
		t.Fatalf("%v", err)
	}
	if _, err := p.Probe("nothing-here", ""); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), `unknown probe "nothing-here"`) {
		t.Fatalf("%v", err)
	}
	if _, err := p.Probe("Bad Name", ""); !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "invalid probe name") {
		t.Fatalf("%v", err)
	}
}

func TestProbeNeedsItsPermission(t *testing.T) {
	withProbePerm(t, "ps-list", manifest.PermProcRead)
	h := pluginsdktest.New(t, "pr", []manifest.Permission{manifest.PermHostInfo}, nil)
	h.SetProbe("ps-list", "", []byte("x"), 0, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("pr")})
	h.Start(p)
	_, err := p.Probe("ps-list", "")
	if !errors.Is(err, pluginsdk.ErrPermissionDenied) || !strings.Contains(err.Error(), "probe ps-list needs proc.read") {
		t.Fatalf("%v", err)
	}
}

func TestProbeInstanceRules(t *testing.T) {
	withProbePerm(t, "unit-show", manifest.PermHostInfo)
	h := pluginsdktest.New(t, "pr", []manifest.Permission{manifest.PermHostInfo}, nil)
	h.SetProbe("unit-show", "", []byte("all"), 0, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("pr")})
	h.Start(p)
	if got, err := p.Probe("unit-show", ""); err != nil || string(got.Output) != "all" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := p.Probe("unit-show", "-bad name"); !errors.Is(err, pluginsdk.ErrProbeInstance) || !strings.Contains(err.Error(), "probe: unknown instance") {
		t.Fatalf("%v", err)
	}
}
