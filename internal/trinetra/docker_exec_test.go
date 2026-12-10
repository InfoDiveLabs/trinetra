package trinetra

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
)

func TestVerifyArgvAndParse(t *testing.T) {
	for _, da := range []dockerAccess{{available: true}, {available: true, sudo: true}} {
		var got []string
		x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
			got = append([]string{name}, args...)
			return []byte(idA + "\t/web-1\n"), nil
		}}
		if err := da.verify(x, idA, "web-1"); err != nil {
			t.Fatal(err)
		}
		want := "docker inspect --type container --format {{.Id}}\t{{.Name}} -- " + idA
		if da.sudo {
			want = "sudo -n " + want
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("got %q", strings.Join(got, " "))
		}
	}
	run := func(out string, err error) error {
		return dockerAccess{available: true}.verify(fakeExec{fn: func(string, ...string) ([]byte, error) { return []byte(out), err }}, idA, "web-1")
	}
	for name, out := range map[string]string{
		"decoy named by the id": idB + "\t/" + idA + "\n",
		"renamed":               idA + "\t/web-2\n",
		"other id":              idB + "\t/web-1\n",
		"two lines":             idA + "\t/web-1\n" + idA + "\t/web-1\n",
		"no newline":            idA + "\t/web-1",
		"extra field":           idA + "\t/web-1\tx\n",
		"empty":                 "",
	} {
		if err := run(out, nil); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := run("", errors.New("exit status 1: Error: No such container: "+idA)); err == nil {
		t.Fatal("inspect failure accepted")
	}
	ran := false
	x := fakeExec{fn: func(string, ...string) ([]byte, error) { ran = true; return nil, nil }}
	if err := (dockerAccess{available: true}).verify(x, idA[:12], "web-1"); err == nil || ran {
		t.Fatal("short id")
	}
	if err := (dockerAccess{available: true}).verify(x, idA, "-f"); err == nil || ran {
		t.Fatal("bad name")
	}
}

func TestResolveReadsPidMode(t *testing.T) {
	x := fakeExec{fn: func(string, ...string) ([]byte, error) {
		return []byte(resolveLinePid(idA, "/web-1", `""`, "", "", "", "bridge", "container:"+idB)), nil
	}}
	f, _, _, err := dockerAccess{available: true}.resolve(x, "web-1")
	if err != nil || f.PidMode != "container:"+idB {
		t.Fatalf("%+v %v", f, err)
	}
	if !strings.HasSuffix(dockerResolveFormat, "\t{{.HostConfig.PidMode}}") {
		t.Fatal(dockerResolveFormat)
	}
}

func TestSudoRefusalMatchesSentinel(t *testing.T) {
	x := fakeExec{fn: func(string, ...string) ([]byte, error) {
		return nil, errors.New("exit status 1: sudo: a password is required")
	}}
	_, err := dockerAccess{available: true, sudo: true}.control(x, "start", 0, idA)
	if !errors.Is(err, pluginhost.ErrSudoRefused) {
		t.Fatalf("%v", err)
	}
	_, err = dockerAccess{available: true}.control(fakeExec{fn: func(string, ...string) ([]byte, error) { return nil, errors.New("exit status 1: boom") }}, "start", 0, idA)
	if errors.Is(err, pluginhost.ErrSudoRefused) {
		t.Fatal("plain failure matched sudo")
	}
}

func shortKill(t *testing.T, grace, linger time.Duration) {
	t.Helper()
	og, ol := killGrace, lingerMax
	killGrace, lingerMax = grace, linger
	t.Cleanup(func() { killGrace, lingerMax = og, ol })
}

func TestTimedCmdTermsThenKills(t *testing.T) {
	shortKill(t, 400*time.Millisecond, time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	ctx, tr := pluginhost.WithExecTrace(ctx)
	start := time.Now()
	_, err := (cancelExec{ctx}).Run("sh", "-c", `trap "" TERM; sleep 30`)
	el := time.Since(start)
	if err == nil || el < 550*time.Millisecond || el > 3*time.Second {
		t.Fatalf("%v after %v", err, el)
	}
	rec := traceOf(tr)
	var sigs []string
	for _, k := range rec.Kills {
		sigs = append(sigs, k.Signal+" "+strings.Fields(k.To)[0])
	}
	if strings.Join(sigs, ",") != "SIGTERM pid,SIGTERM group,SIGKILL pid,SIGKILL group" {
		t.Fatalf("%+v", rec.Kills)
	}
	if rec.Signal != "SIGKILL" || rec.ExitCode != nil || rec.Argv[0] != "sh" || rec.StillRunning {
		t.Fatalf("%+v", rec)
	}
}

func TestTimedCmdTermSuffices(t *testing.T) {
	shortKill(t, 5*time.Second, time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	ctx, tr := pluginhost.WithExecTrace(ctx)
	start := time.Now()
	if _, err := (cancelExec{ctx}).Run("sleep", "30"); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	rec := traceOf(tr)
	if rec.Signal != "SIGTERM" || len(rec.Kills) != 2 {
		t.Fatalf("%+v", rec)
	}
}

func TestLingerHoldsUntilGroupGone(t *testing.T) {
	shortKill(t, 100*time.Millisecond, 600*time.Millisecond)
	og := groupAlive
	t.Cleanup(func() { groupAlive = og })
	var polls atomic.Int32
	groupAlive = func(int) bool { return polls.Add(1) < 4 }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	ctx, tr := pluginhost.WithExecTrace(ctx)
	if _, err := (cancelExec{ctx}).Run("sleep", "30"); err == nil {
		t.Fatal("want error")
	}
	if rec := traceOf(tr); rec.StillRunning || rec.LingerMS < 200 {
		t.Fatalf("%+v", rec)
	}
	groupAlive = func(int) bool { return true }
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	ctx2, tr2 := pluginhost.WithExecTrace(ctx2)
	start := time.Now()
	_, _ = (cancelExec{ctx2}).Run("sleep", "30")
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("blocked %v", el)
	}
	if rec := traceOf(tr2); !rec.StillRunning || rec.LingerMS < 600 {
		t.Fatalf("%+v", rec)
	}
}

func TestExecTraceTails(t *testing.T) {
	ctx, tr := pluginhost.WithExecTrace(context.Background())
	out, err := (cancelExec{ctx}).Run("sh", "-c", `head -c 5000 /dev/zero | tr '\0' o; printf END; head -c 5000 /dev/zero | tr '\0' e >&2; printf ERR >&2; exit 3`)
	if err == nil || len(out) != 5003 || !strings.Contains(err.Error(), "exit status 3: eee") {
		t.Fatalf("%d %v", len(out), err)
	}
	rec := traceOf(tr)
	if rec.ExitCode == nil || *rec.ExitCode != 3 || len(rec.Stdout) != 2048 || !strings.HasSuffix(rec.Stdout, "oEND") ||
		len(rec.Stderr) != 2048 || !strings.HasSuffix(rec.Stderr, "eERR") || rec.Signal != "" || len(rec.Kills) != 0 {
		t.Fatalf("%+v", rec)
	}
	ctx, tr = pluginhost.WithExecTrace(context.Background())
	if _, err := (cancelExec{ctx}).Run("sh", "-c", "echo labels; echo warn >&2"); err != nil {
		t.Fatal(err)
	}
	if rec := traceOf(tr); rec.Stdout != "" || rec.Stderr != "warn\n" {
		t.Fatalf("stdout of a successful command must not be recorded: %+v", rec)
	}
	ctx, tr = pluginhost.WithExecTrace(context.Background())
	b, err := (combinedExec{ctx}).Run("sh", "-c", "echo out; echo err >&2; exit 2")
	rec = traceOf(tr)
	if err == nil || !strings.Contains(string(b), "out") || !strings.Contains(string(b), "err") || rec.Stdout != "out\n" || rec.Stderr != "err\n" || *rec.ExitCode != 2 {
		t.Fatalf("%q %v %+v", b, err, rec)
	}
}

func traceOf(tr *pluginhost.ExecTrace) pluginhost.ExecRecord { return tr.Last() }

func TestComposeOwnerWhenPluginsShareUID(t *testing.T) {
	if !PluginsShareDaemonUID(1000) || PluginsShareDaemonUID(0) {
		t.Fatal("share")
	}
}

func TestComposeProjectReadsPidMode(t *testing.T) {
	id1 := strings.Repeat("1", 64)
	line := composeInspectLine(id1, "shop-web-1", shopLabels("/srv/shop/compose.yaml", "/srv/shop"), "bridge") + "container:" + idB + "\n"
	calls := 0
	x := fakeExec{fn: func(string, ...string) ([]byte, error) {
		if calls++; calls == 1 {
			return []byte(id1 + "\n"), nil
		}
		return []byte(line), nil
	}}
	p, err := (dockerAccess{available: true}).composeProject(x, "shop")
	if err != nil || p.Containers[0].PidMode != "container:"+idB || !strings.HasSuffix(dockerComposeFormat, "\t{{.HostConfig.PidMode}}") {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestRunWithTimeoutStopsItsKiller(t *testing.T) {
	shortKill(t, 200*time.Millisecond, time.Second)
	start := time.Now()
	_, k, err := runCombinedTimeout(100*time.Millisecond, "sleep", "30")
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	time.Sleep(500 * time.Millisecond)
	for _, a := range k.stop() {
		if a.Signal == "SIGKILL" {
			t.Fatalf("SIGKILL sent after SIGTERM ended the command: %+v", a)
		}
	}
}
