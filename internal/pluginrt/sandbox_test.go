package pluginrt

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

var updateGolden = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Fatalf("%s differs:\n%s", name, got)
	}
}

func dropIn(perms ...manifest.Permission) string {
	return RenderDropIn("demo", "/usr/local/lib/trinetra/plugins/demo/1.0.0/bin/linux-amd64/trinetra-plugin-demo",
		"/run/trinetra-plugins/host.sock", "/var/lib/trinetra/plugins/demo/token", perms, DefaultLimits, nil, "")
}

func TestRenderTemplateUnitGolden(t *testing.T) {
	golden(t, "template_unit.golden", RenderTemplateUnit())
}

func TestRenderDropInNoNetwork(t *testing.T) {
	golden(t, "dropin_nonet.golden", dropIn(manifest.PermMetricsRead))
}

func TestRenderDropInOutbound(t *testing.T) {
	golden(t, "dropin_outbound.golden", dropIn(manifest.PermNetOutbound))
}

func TestRenderDropInListen(t *testing.T) {
	golden(t, "dropin_listen.golden", dropIn(manifest.PermNetListen))
}

func TestRenderDropInGPU(t *testing.T) {
	golden(t, "dropin_gpu.golden", dropIn(manifest.PermHWGPU))
}

func TestRenderDropInGPUOnlyWithPermission(t *testing.T) {
	for _, perms := range [][]manifest.Permission{nil, {manifest.PermMetricsRead}, {manifest.PermNetOutbound, manifest.PermNetListen}} {
		got := dropIn(perms...)
		for _, bad := range []string{"PrivateDevices", "DevicePolicy", "DeviceAllow"} {
			if strings.Contains(got, bad) {
				t.Fatalf("%v: %s without hw.gpu:\n%s", perms, bad, got)
			}
		}
	}
	got := dropIn(manifest.PermHWGPU)
	for _, want := range []string{"\nPrivateDevices=no\n", "\nDevicePolicy=closed\n", "\nDeviceAllow=/dev/nvidiactl rw\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
}

func TestTemplateUnitKeepsPrivateDevices(t *testing.T) {
	if !strings.Contains(RenderTemplateUnit(), "\nPrivateDevices=yes\n") {
		t.Fatal("template unit must keep PrivateDevices=yes")
	}
}

func TestRenderDropInCPUQuotaIsLiteral(t *testing.T) {
	got := dropIn(manifest.PermMetricsRead)
	if !strings.Contains(got, "\nCPUQuota=50%\n") {
		t.Fatalf("CPUQuota must carry a single %% (systemd does not expand specifiers there):\n%s", got)
	}
}

func TestRenderDropInAvoidsSpecifiersMissingOnOlderSystemd(t *testing.T) {
	got := dropIn(manifest.PermMetricsRead)
	if strings.Contains(got, "%d") {
		t.Fatalf("%%d needs systemd 250; systemd 249 rejects it:\n%s", got)
	}
	if !strings.Contains(got, "=/run/credentials/%n/token\n") {
		t.Fatalf("token path must be derived with %%n:\n%s", got)
	}
}

func TestDynamicUserNameIsUniqueShortAndNotTheStaticUser(t *testing.T) {
	long := strings.Repeat("a", 32)
	seen := map[string]string{}
	for _, id := range []string{"uptime", "prometheus", "ab", long, long[:31] + "b", strings.Repeat("a", 31) + "c", "a-very-long-plugin-id-one", "a-very-long-plugin-id-two"} {
		n := DynamicUserName(id)
		if len(n) > 31 || n == "" {
			t.Errorf("%q -> %q: length %d, systemd accepts at most 31", id, n, len(n))
		}
		if n == "trinetra-plugin" {
			t.Errorf("%q maps to the static plugin user", id)
		}
		if prev, dup := seen[n]; dup {
			t.Errorf("%q and %q share the dynamic user %q", prev, id, n)
		}
		seen[n] = id
		if !strings.Contains(RenderDropIn(id, "/x", "/h", "/t", nil, DefaultLimits, nil, ""), "\nUser="+n+"\n") {
			t.Errorf("drop-in for %q lacks User=%s", id, n)
		}
	}
}

func TestRenderDropInRejectsBadID(t *testing.T) {
	for _, id := range []string{"../x", "A", "", "a b", "x\nExecStart=/bin/sh"} {
		if got := RenderDropIn(id, "/x", "/h", "/t", nil, DefaultLimits, nil, ""); got != "" {
			t.Errorf("id %q rendered %q", id, got)
		}
	}
}

func TestDropInPath(t *testing.T) {
	if DropInPath("demo") != "/etc/systemd/system/trinetra-plugin@demo.service.d/50-trinetra.conf" {
		t.Fatal(DropInPath("demo"))
	}
}

func TestRlimits(t *testing.T) {
	rl, err := Rlimits(DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]Rlimit{}
	for _, r := range rl {
		got[r.Resource] = r
	}
	if got[syscall.RLIMIT_DATA].Cur != 256<<20 || got[rlimitNproc].Cur != SharedNprocCap ||
		got[syscall.RLIMIT_NOFILE].Cur != 1024 || got[syscall.RLIMIT_CORE].Max != 0 || len(got) != 4 {
		t.Fatalf("rlimits = %+v", rl)
	}
	if _, ok := got[syscall.RLIMIT_AS]; ok {
		t.Fatalf("rlimits = %+v", rl)
	}
	if _, err := Rlimits(Limits{MemoryMax: "lots", TasksMax: 1}); err == nil {
		t.Fatal("expected size error")
	}
}

func TestDropInHidesLogRoots(t *testing.T) {
	roots := []string{"/var/log", "/srv/app/logs"}
	for _, perms := range [][]manifest.Permission{nil, {manifest.PermLogsFiles}, {manifest.PermMetricsRead, manifest.PermNetOutbound}} {
		got := RenderDropIn("demo", "/x", "/h", "/t", perms, DefaultLimits, roots, "")
		for _, r := range roots {
			if !strings.Contains(got, "\nInaccessiblePaths=-"+r+"\n") {
				t.Errorf("%v: no InaccessiblePaths for %s:\n%s", perms, r, got)
			}
		}
	}
	if strings.Contains(RenderDropIn("demo", "/x", "/h", "/t", nil, DefaultLimits, nil, ""), "InaccessiblePaths") {
		t.Error("no roots, no InaccessiblePaths")
	}
}

func TestDropInLogRootsCannotInjectDirectives(t *testing.T) {
	got := RenderDropIn("demo", "/x", "/h", "/t", nil, DefaultLimits, []string{"/var/log\nExecStartPre=/bin/sh", "/srv/a b", "/srv/q\"x", "/srv/b\\x", "relative", "/srv/x%y", "/ok"}, "")
	if strings.Contains(got, "ExecStartPre") || strings.Contains(got, "relative") {
		t.Fatalf("injected:\n%s", got)
	}
	if strings.Contains(got, "a b") || strings.Contains(got, "q\"x") || strings.Contains(got, "b\\x") {
		t.Fatalf("unsafe root rendered:\n%s", got)
	}
	for _, want := range []string{"InaccessiblePaths=-/srv/x%%y\n", "InaccessiblePaths=-/ok\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
}

func TestTemplateDeniedSyscallsReturnEPERM(t *testing.T) {
	if !strings.Contains(RenderTemplateUnit(), "\nSystemCallErrorNumber=EPERM\n") {
		t.Fatal("a denied syscall must fail with EPERM, not kill the plugin")
	}
}

func TestRenderDropInBindFilter(t *testing.T) {
	render := func(self string, perms ...manifest.Permission) string {
		return RenderDropIn("demo", "/x", "/h", "/t", perms, DefaultLimits, nil, self)
	}
	const self = "/usr/local/bin/trinetra"
	got := render(self, manifest.PermNetOutbound)
	if !strings.Contains(got, "ExecStartPre=\nExecStartPre=+"+self+" plugin-exec --bind-filter\n") || strings.Contains(got, "SocketBindDeny") {
		t.Fatalf("outbound with the filter:\n%s", got)
	}
	got = render(self, manifest.PermNetListen)
	if !strings.Contains(got, "ExecStartPre=\nExecStartPre=+"+self+" plugin-exec --sock-filter\n") || strings.Contains(got, "SocketBindDeny") || strings.Contains(got, "--bind-filter") {
		t.Fatalf("listen with the filter:\n%s", got)
	}
	got = render(self)
	if !strings.Contains(got, "plugin-exec --bind-filter\n") {
		t.Fatalf("no grants must still get the bind filter:\n%s", got)
	}
	if got = render("", manifest.PermNetOutbound); !strings.Contains(got, "SocketBindDeny=any\n") || strings.Contains(got, "ExecStartPre") {
		t.Fatalf("outbound without the filter:\n%s", got)
	}
	if got = render("", manifest.PermNetListen); strings.Contains(got, "SocketBindDeny") || strings.Contains(got, "ExecStartPre") {
		t.Fatalf("listen without the filter:\n%s", got)
	}
	if line, ok := BindFilterExecStartPre("/opt/my dir/trinetra", true); ok || line != "" {
		t.Fatalf("a path unit files cannot carry: %q %v", line, ok)
	}
	if line, ok := BindFilterExecStartPre(self, false); !ok || line != "+"+self+" plugin-exec --sock-filter" {
		t.Fatalf("sock line %q %v", line, ok)
	}
	if got := RenderDropIn("demo", "/x", "/h", "/t", nil, DefaultLimits, nil, "/opt/my dir/trinetra"); got != "" {
		t.Fatalf("an unusable self path must not render a weaker unit:\n%s", got)
	}
}
