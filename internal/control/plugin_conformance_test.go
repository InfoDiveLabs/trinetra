package control_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type confInv struct{ p plugin.Installed }

func (i confInv) Get(id string) (plugin.Installed, bool) { return i.p, id == i.p.ID }
func (i confInv) Enabled() []plugin.Installed            { return []plugin.Installed{i.p} }
func (i confInv) ConfigValues(string) (protocol.ConfigResponse, error) {
	return protocol.ConfigResponse{Revision: 1}, nil
}
func (i confInv) Endpoint(string) (string, string, bool) { return "", "", false }

type confCore struct{ core.API }

func confManifest(id, hostAPI string, granted []manifest.Permission) manifest.Manifest {
	return manifest.Manifest{
		Schema: manifest.ManifestSchema, ID: id, Name: id, Version: "1.0.0", Publisher: "test",
		HostAPI: hostAPI, Permissions: granted, Binaries: []manifest.Binary{},
	}
}

func realHostEnv(t *testing.T, m manifest.Manifest) map[string]string {
	t.Helper()
	return realHostEnvWith(t, m, nil)
}

func realHostEnvWith(t *testing.T, m manifest.Manifest, errs pluginhost.ErrorJournal) map[string]string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	tokens := control.NewTokens()
	reg := pluginhost.NewRegistrar(tokens)
	tok, err := reg.Register(m.ID, m.Permissions, false)
	if err != nil {
		t.Fatal(err)
	}
	host := pluginhost.NewHost(pluginhost.HostDeps{
		Inventory: func() plugin.Inventory {
			return confInv{plugin.Installed{ID: m.ID, Version: m.Version, State: plugin.StateEnabled, Granted: m.Permissions, Manifest: m}}
		},
		Registrar: reg,
		Series:    pluginhost.NewSeriesGate(dir, func(int64, map[string]float64) bool { return true }, nil),
		Reports:   pluginhost.NewReports(func(pluginhost.AlertOut) {}, nil),
		Core:      confCore{},
		Errors:    errs,
	})
	ln, err := net.Listen("unix", filepath.Join(dir, "h.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go control.ServeAuth(confCore{}, host, ln, tokens)
	tokFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokFile, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		protocol.EnvPluginID: m.ID, protocol.EnvHostSocket: filepath.Join(dir, "h.sock"), protocol.EnvPluginSocket: filepath.Join(dir, "p.sock"),
		protocol.EnvTokenFile: tokFile, protocol.EnvDataDir: dir,
	}
}

func fakeHostEnv(t *testing.T, m manifest.Manifest) map[string]string {
	t.Helper()
	return pluginsdktest.New(t, m.ID, m.Permissions, nil).Env()
}

type outcome struct {
	err    error
	result string
}

func runRow(t *testing.T, m manifest.Manifest, env map[string]string, call func(*pluginsdk.Plugin) (any, error)) outcome {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	p := pluginsdk.New(pluginsdk.Options{Manifest: raw})
	p.SetEnv(func(k string) string { return env[k] })
	ready := make(chan struct{})
	var once sync.Once
	p.OnConfig(func(pluginsdk.Config) { once.Do(func() { close(ready) }) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	select {
	case err := <-done:
		cancel()
		return outcome{err: err}
	case <-ready:
	}
	defer func() {
		cancel()
		<-done
	}()
	if call == nil {
		return outcome{}
	}
	res, err := call(p)
	return outcome{err: err, result: fmt.Sprintf("%+v", res)}
}

func TestFakeHostMatchesRealHost(t *testing.T) {
	rows := []struct {
		name     string
		hostAPI  string
		granted  []manifest.Permission
		call     func(*pluginsdk.Plugin) (any, error)
		sentinel error
		text     string
	}{
		{name: "method without its permission", hostAPI: "^1.3", text: "not permitted for this token",
			call: func(p *pluginsdk.Plugin) (any, error) { return p.Snapshot() }},
		{name: "hello from the next major", hostAPI: "^2.0", sentinel: protocol.ErrIncompatible},
		{name: "method above the declared floor", hostAPI: "^1.0", granted: []manifest.Permission{manifest.PermNotifySend}, sentinel: protocol.ErrPermissionDenied,
			call: func(p *pluginsdk.Plugin) (any, error) { return nil, p.Notify("t", "b", "info") }},
		{name: "publish within the limit", hostAPI: "^1.3", granted: []manifest.Permission{manifest.PermMetricsPublish},
			call: func(p *pluginsdk.Plugin) (any, error) { return p.Publish(0, map[string]float64{"a": 1}) }},
		{name: "publish above the point limit", hostAPI: "^1.3", granted: []manifest.Permission{manifest.PermMetricsPublish},
			call: func(p *pluginsdk.Plugin) (any, error) {
				ms := make(map[string]float64, protocol.MaxPublishPerCall+1)
				for i := 0; i <= protocol.MaxPublishPerCall; i++ {
					ms[fmt.Sprintf("m%04d", i)] = 1
				}
				return p.Publish(0, ms)
			}},
		{name: "notify within the limit", hostAPI: "^1.3", granted: []manifest.Permission{manifest.PermNotifySend},
			call: func(p *pluginsdk.Plugin) (any, error) { return nil, p.Notify("t", "b", "info") }},
		{name: "notify body above the limit", hostAPI: "^1.3", granted: []manifest.Permission{manifest.PermNotifySend}, text: "notify body is larger than",
			call: func(p *pluginsdk.Plugin) (any, error) {
				return nil, p.Notify("t", strings.Repeat("b", protocol.MaxNotifyBody+1), "info")
			}},
		{name: "journal errors without errors.read", hostAPI: "^1.4", sentinel: protocol.ErrPermissionDenied,
			call: func(p *pluginsdk.Plugin) (any, error) { return p.JournalErrors(protocol.ErrorsQuery{}) }},
		{name: "journal error without errors.read", hostAPI: "^1.4", sentinel: protocol.ErrPermissionDenied,
			call: func(p *pluginsdk.Plugin) (any, error) { return p.JournalError("0123456789ab") }},
		{name: "journal error with a bad id", hostAPI: "^1.4", granted: []manifest.Permission{manifest.PermErrorsRead}, text: `invalid error id "../x\n"`,
			call: func(p *pluginsdk.Plugin) (any, error) { return p.JournalError("../x\n") }},
		{name: "series of another plugin", hostAPI: "^1.3", granted: []manifest.Permission{manifest.PermMetricsRead}, sentinel: protocol.ErrPermissionDenied,
			call: func(p *pluginsdk.Plugin) (any, error) { return p.Series("plugin.other.x", 0, 1, 0) }},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			m := confManifest("conf", r.hostAPI, append([]manifest.Permission{}, r.granted...))
			got := map[string]outcome{
				"fake": runRow(t, m, fakeHostEnv(t, m), r.call),
				"real": runRow(t, m, realHostEnv(t, m), r.call),
			}
			for host, o := range got {
				switch {
				case r.sentinel != nil && !errors.Is(o.err, r.sentinel):
					t.Errorf("%s: err = %v, want %v", host, o.err, r.sentinel)
				case r.text != "" && (o.err == nil || !strings.Contains(o.err.Error(), r.text)):
					t.Errorf("%s: err = %v, want text %q", host, o.err, r.text)
				case r.sentinel == nil && r.text == "" && o.err != nil:
					t.Errorf("%s: unexpected err %v", host, o.err)
				}
			}
			if got["fake"].result != got["real"].result {
				t.Errorf("result differs:\nfake %s\nreal %s", got["fake"].result, got["real"].result)
			}
		})
	}
}

func oversizedFrameOutcome(t *testing.T, env map[string]string) string {
	t.Helper()
	c, err := net.Dial("unix", env[protocol.EnvHostSocket])
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	tok, err := os.ReadFile(env[protocol.EnvTokenFile])
	if err != nil {
		t.Fatal(err)
	}
	if err := protocol.WriteFrame(c, protocol.Hello{Hello: protocol.ControlHelloMagic, Version: protocol.ControlProtocolVersion, Token: strings.TrimSpace(string(tok))}); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	var h protocol.Hello
	if err := protocol.ReadFrame(r, &h); err != nil || h.Hello != protocol.ControlHelloMagic {
		t.Fatalf("handshake: %v %+v", err, h)
	}
	_, _ = c.Write(append(bytes.Repeat([]byte("x"), protocol.MaxMessageBytes+1), '\n'))
	var resp protocol.Response
	err = protocol.ReadFrame(r, &resp)
	if !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
		return fmt.Sprintf("not closed: %v %+v", err, resp)
	}
	return "closed without a reply"
}

func TestOversizedFrameRefusedLikeRealHost(t *testing.T) {
	m := confManifest("conf", "^1.3", []manifest.Permission{manifest.PermMetricsPublish})
	fake, real := oversizedFrameOutcome(t, fakeHostEnv(t, m)), oversizedFrameOutcome(t, realHostEnv(t, m))
	if fake != real || fake != "closed without a reply" {
		t.Fatalf("fake %q, real %q", fake, real)
	}
}

type confJournal struct{ *errlog.Journal }

func (j confJournal) Groups(q errlog.Query) ([]errlog.Group, error) { return errlog.Groups(j.Dir(), q) }

func (j confJournal) Get(id string) (errlog.Detail, bool, error) { return errlog.Get(j.Dir(), id) }

func TestJournalReadsOverWireHaveNoTails(t *testing.T) {
	j := errlog.Open(errlog.Options{Dir: t.TempDir(), Host: "h"})
	const id = "0123456789ab"
	j.Write(errlog.Record{Level: errlog.LevelError, Component: "broker:docker.control", ErrID: id, Msg: "restart failed",
		Fields: map[string]string{"argv": "ARGV-X", "stderr_tail": "TAIL-ERR", "stdout_tail": "TAIL-OUT", "exit": "1"}})
	j.Close()
	m := confManifest("conf", "^1.4", []manifest.Permission{manifest.PermErrorsRead})
	o := runRow(t, m, realHostEnvWith(t, m, confJournal{j}), func(p *pluginsdk.Plugin) (any, error) {
		gs, err := p.JournalErrors(protocol.ErrorsQuery{})
		if err != nil {
			return nil, err
		}
		d, err := p.JournalError(id)
		return []any{gs, d}, err
	})
	if o.err != nil {
		t.Fatal(o.err)
	}
	if !strings.Contains(o.result, "restart failed") || !strings.Contains(o.result, "exit:1") {
		t.Fatalf("missing record: %s", o.result)
	}
	for _, s := range []string{"ARGV-X", "TAIL-", "argv", "stderr_tail", "stdout_tail"} {
		if strings.Contains(o.result, s) {
			t.Errorf("reply has %q: %s", s, o.result)
		}
	}
}

func TestFakeJournalComponentFilterMatchesRealHost(t *testing.T) {
	j := errlog.Open(errlog.Options{Dir: t.TempDir(), Host: "h"})
	for i, c := range []string{"plugin", "plugin:conf", "plugin:other", "pluginx", "daemon"} {
		j.Write(errlog.Record{Level: errlog.LevelError, Component: c, ErrID: fmt.Sprintf("%012x", i+1), Msg: "m " + c})
	}
	j.Close()
	m := confManifest("conf", "^1.4", []manifest.Permission{manifest.PermErrorsRead})
	read := func(env map[string]string, q protocol.ErrorsQuery) outcome {
		return runRow(t, m, env, func(p *pluginsdk.Plugin) (any, error) { return p.JournalErrors(q) })
	}
	realEnv := realHostEnvWith(t, m, confJournal{j})
	var all protocol.ErrorsResponse
	o := runRow(t, m, realEnv, func(p *pluginsdk.Plugin) (any, error) {
		var err error
		all, err = p.JournalErrors(protocol.ErrorsQuery{})
		return nil, err
	})
	if o.err != nil || len(all.Groups) != 5 {
		t.Fatalf("unfiltered read: %v %+v", o.err, all)
	}
	fake := pluginsdktest.New(t, m.ID, m.Permissions, nil)
	fake.SetJournalErrors(all, nil)
	for _, c := range []string{"plugin", "plugin:conf", "plug", "daemon"} {
		q := protocol.ErrorsQuery{Component: c}
		got, want := read(fake.Env(), q), read(realEnv, q)
		if got.err != nil || want.err != nil || got.result != want.result {
			t.Errorf("component %q:\nfake %v %s\nreal %v %s", c, got.err, got.result, want.err, want.result)
		}
	}
}
