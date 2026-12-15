package trinetra

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func channelPluginStatus(state plugin.State, granted ...manifest.Permission) plugin.Status {
	var st plugin.Status
	st.ID, st.State, st.Granted = "channels", state, granted
	st.Manifest = manifest.Manifest{ID: "channels", Name: "Channels", Contributes: manifest.Contributes{Channels: []manifest.ChannelDecl{
		{Kind: "teams", Title: "Microsoft Teams", Fields: []manifest.ChannelField{
			{Key: "url", Title: "Webhook URL", Secret: true, Required: true},
			{Key: "room", Title: "Room"},
		}},
	}}}
	return st
}

func captureOut(t *testing.T) (out, errOut *bytes.Buffer) {
	t.Helper()
	prevO, prevE := stdout, stderr
	out, errOut = &bytes.Buffer{}, &bytes.Buffer{}
	stdout, stderr = out, errOut
	t.Cleanup(func() { stdout, stderr = prevO, prevE })
	return out, errOut
}

func TestChannelTypesListsPluginKinds(t *testing.T) {
	out, _ := captureOut(t)
	prev := pluginWithClient
	t.Cleanup(func() { pluginWithClient = prev })
	mgr := &fakePluginMgr{list: []plugin.Status{
		channelPluginStatus(plugin.StateEnabled, manifest.PermAlertsDeliver),
		func() plugin.Status {
			s := channelPluginStatus(plugin.StateInstalled, manifest.PermAlertsDeliver)
			s.ID = "other"
			return s
		}(),
	}}
	pluginWithClient = func(f func(plugin.Manager) error) error { return f(mgr) }

	if code := cmdChannel([]string{"types"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	got := out.String()
	for _, want := range []string{"telegram", "webhook", "plugin:channels/teams", "Microsoft Teams", "url", "secret", "required", "room"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "plugin:other/") {
		t.Errorf("a plugin that is not enabled is listed:\n%s", got)
	}
}

func TestChannelTypesWithoutDaemonListsBuiltins(t *testing.T) {
	out, errOut := captureOut(t)
	prev := pluginWithClient
	t.Cleanup(func() { pluginWithClient = prev })
	pluginWithClient = func(func(plugin.Manager) error) error { return errDaemonDown }
	if code := cmdChannel([]string{"types"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "telegram") || !strings.Contains(errOut.String(), "plugin channel types") {
		t.Fatalf("out=%q err=%q", out.String(), errOut.String())
	}
}

func TestChannelTestPluginTypeGoesThroughDaemon(t *testing.T) {
	out, errOut := captureOut(t)
	prev := daemonTestChannel
	t.Cleanup(func() { daemonTestChannel = prev })
	var tested string
	daemonTestChannel = func(name string) error { tested = name; return nil }
	c := config.Default()
	c.AddChannel(config.ChannelConfig{Name: "ops-teams", Type: "plugin:channels/teams", Enabled: true})
	if code := cmdChannelTest(c, []string{"ops-teams"}); code != 0 || tested != "ops-teams" {
		t.Fatalf("code=%d tested=%q err=%s", code, tested, errOut.String())
	}
	if !strings.Contains(out.String(), "sent test notification") {
		t.Fatalf("out=%q", out.String())
	}

	daemonTestChannel = func(string) error { return errors.New("plugin channels is not running") }
	if code := cmdChannelTest(c, []string{"ops-teams"}); code != 1 || !strings.Contains(errOut.String(), "plugin channels is not running") {
		t.Fatalf("code=%d err=%s", code, errOut.String())
	}
}
