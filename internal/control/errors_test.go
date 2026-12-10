package control

import (
	"bufio"
	"errors"
	"net"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type dirErrors struct {
	dir      string
	calls    atomic.Int32
	reported [][]core.ErrorRecord
}

func (d *dirErrors) Groups(q core.ErrorQuery) ([]core.ErrorGroup, error) {
	d.calls.Add(1)
	return errlog.Groups(d.dir, q)
}

func (d *dirErrors) Get(id string) (core.ErrorDetail, error) {
	d.calls.Add(1)
	v, ok, err := errlog.Get(d.dir, id)
	if err == nil && !ok {
		err = core.ErrNotFound
	}
	return v, err
}

func (d *dirErrors) Crashes() ([]core.CrashInfo, error) {
	d.calls.Add(1)
	return errlog.Crashes(d.dir)
}

func (d *dirErrors) Crash(name string) (core.CrashReport, error) {
	d.calls.Add(1)
	return errlog.ReadCrash(d.dir, name)
}

func (d *dirErrors) Report(recs []core.ErrorRecord) error {
	d.calls.Add(1)
	d.reported = append(d.reported, recs)
	return nil
}

type errorsServed struct {
	*fakeAPI
	e core.ErrorsAPI
}

func (s errorsServed) Errors() core.ErrorsAPI { return s.e }

func TestErrorsMethodsNeedFullGrant(t *testing.T) {
	d := &dirErrors{dir: t.TempDir()}
	api := errorsServed{fakeAPI: &fakeAPI{}, e: d}
	tk := NewTokens()
	tk.Set("tok", Grant{PluginID: "p", Methods: protocol.AllowedMethods(manifest.Permissions)})
	for i, m := range errorsMethods {
		env, ok := dialAuth(t, api, &fakeHost{}, tk, "tok")
		if !ok {
			t.Fatal("rejected")
		}
		r := env.call(t, i+1, m, map[string]any{"err_id": "x", "name": "x", "records": []core.ErrorRecord{{Msg: "m"}}}, "")
		if r.OK || !strings.Contains(r.Error, "not permitted") {
			t.Errorf("%s: ok=%v err=%q", m, r.OK, r.Error)
		}
		env.conn.Close()
	}
	if n := d.calls.Load(); n != 0 {
		t.Fatalf("implementation called %d times", n)
	}
	if len(errorsMethods) != 5 {
		t.Fatalf("errorsMethods = %v", errorsMethods)
	}
}

func seedJournal(t *testing.T, dir string) errlog.Record {
	t.Helper()
	j := errlog.Open(errlog.Options{Dir: dir, Host: "h1", Version: "v1", Stderr: os.Stderr})
	rec := errlog.Record{Time: time.Now().UTC().Format(time.RFC3339Nano), Level: errlog.LevelError, Component: "web", Msg: "boom 7", ErrID: errlog.ErrID("web", "boom 0", ""), Count: 1}
	if err := j.WriteSync(rec); err != nil {
		t.Fatal(err)
	}
	j.Close()
	if _, err := errlog.WriteCrash(dir, errlog.CrashReport{Time: rec.Time, Process: "trinetra", Source: "fatal", Record: rec, Stacks: "goroutine 1", Version: "v1"}); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestErrorsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	rec := seedJournal(t, dir)
	c, err := Dial(startTestServer(t, errorsServed{fakeAPI: &fakeAPI{}, e: &dirErrors{dir: dir}}, "tok"), "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	e := c.Errors()

	wantGroups, _ := errlog.Groups(dir, core.ErrorQuery{Component: "web"})
	groups, err := e.Groups(core.ErrorQuery{Component: "web"})
	if err != nil || len(groups) != 1 || !reflect.DeepEqual(groups, wantGroups) {
		t.Fatalf("Groups = %+v, %v; want %+v", groups, err, wantGroups)
	}
	wantDetail, _, _ := errlog.Get(dir, rec.ErrID)
	detail, err := e.Get(rec.ErrID)
	if err != nil || !reflect.DeepEqual(detail, wantDetail) || detail.Latest.Msg != "boom 7" {
		t.Fatalf("Get = %+v, %v", detail, err)
	}
	wantCrashes, _ := errlog.Crashes(dir)
	crashes, err := e.Crashes()
	if err != nil || len(crashes) != 1 || !reflect.DeepEqual(crashes, wantCrashes) {
		t.Fatalf("Crashes = %+v, %v", crashes, err)
	}
	wantCrash, _ := errlog.ReadCrash(dir, crashes[0].Name)
	crash, err := e.Crash(crashes[0].Name)
	if err != nil || !reflect.DeepEqual(crash, wantCrash) || crash.Stacks != "goroutine 1" {
		t.Fatalf("Crash = %+v, %v", crash, err)
	}
}

func TestReportOverWire(t *testing.T) {
	d := &dirErrors{dir: t.TempDir()}
	c, err := Dial(startTestServer(t, errorsServed{fakeAPI: &fakeAPI{}, e: d}, "tok"), "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	recs := []core.ErrorRecord{{Level: errlog.LevelWarn, Component: "web", Msg: "a"}, {Level: errlog.LevelError, Component: "web:render", Msg: "b", Stack: "s"}}
	if err := c.Errors().Report(recs); err != nil {
		t.Fatal(err)
	}
	if len(d.reported) != 1 || !reflect.DeepEqual(d.reported[0], recs) {
		t.Fatalf("reported %+v", d.reported)
	}
}

func TestGetUnknownIsNotFound(t *testing.T) {
	dir := t.TempDir()
	seedJournal(t, dir)
	c, err := Dial(startTestServer(t, errorsServed{fakeAPI: &fakeAPI{}, e: &dirErrors{dir: dir}}, "tok"), "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Errors().Get("0123456789ab"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Get unknown: %v", err)
	}
}

func TestErrorsUnavailableWithoutProvider(t *testing.T) {
	c, err := Dial(startTestServer(t, &fakeAPI{}, "tok"), "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Errors().Crashes(); err == nil {
		t.Fatal("Crashes without a provider succeeded")
	}
}

func TestCallWriteDeadline(t *testing.T) {
	path := shortSocketPath(t)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	stuck := make(chan struct{})
	defer close(stuck)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		var h hello
		if readFrame(r, &h) != nil || writeFrame(c, hello{Hello: helloMagic, Version: ProtocolVersion}) != nil {
			return
		}
		<-stuck
	}()
	c, err := Dial(path, "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	big := strings.Repeat("x", 32<<20)
	start := time.Now()
	err = c.callWithin(200*time.Millisecond, "Errors.Report", map[string]any{"records": []core.ErrorRecord{{Msg: big}}}, nil)
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("write to a stalled daemon: err=%v after %v", err, time.Since(start))
	}
	locked := make(chan struct{})
	go func() { c.mu.Lock(); c.mu.Unlock(); close(locked) }()
	select {
	case <-locked:
	case <-time.After(time.Second):
		t.Fatal("client mutex still held")
	}
}
