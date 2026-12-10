package trinetra

import (
	"bufio"
	"bytes"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestConfirmPushPrintsScopeDetails(t *testing.T) {
	prev := stdout
	t.Cleanup(func() { stdout = prev })
	var out bytes.Buffer
	stdout = &out
	st := plugin.Status{Installed: plugin.Installed{ID: "demo", Version: "1.0.0", Trust: plugin.TrustVerified, Manifest: manifest.Manifest{
		ID: "demo", Name: "Demo", Permissions: []manifest.Permission{manifest.PermLogsFiles, manifest.PermResourcesRaise},
		LogFiles: []string{"/var/log/nginx/*.log"}, Resources: &manifest.Resources{Memory: "1G"}}}}
	var req plugin.PushRequest
	in := pushPrompter{r: bufio.NewReader(strings.NewReader("y\n"))}
	if err := confirmPush(in, st, "web1", "", false, &req); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"logs.files: can read these log files", "      /var/log/nginx/*.log", "      memory 1G (default 256M)", "Each node applies its own limits and log roots"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestCLIConsentPrintsAreSanitised(t *testing.T) {
	prev := stdout
	t.Cleanup(func() { stdout = prev })
	var out bytes.Buffer
	stdout = &out
	mf := manifest.Manifest{Permissions: []manifest.Permission{manifest.PermLogsFiles}, LogFiles: []string{"/var/log/a\x1b[2Jb\n‮.log"}}
	printConsentLines(mf, mf.Permissions)
	printConsentDetails(plugin.ConsentLine{Name: "logs.files", Details: []string{"x\x1by"}})
	if strings.ContainsAny(out.String(), "\x1b‮") || strings.Count(out.String(), "\n") != 4 {
		t.Fatalf("unsanitised output %q", out.String())
	}
}

func scopedCLIStatus() plugin.Status {
	st := statusWith(plugin.TrustVerified, manifest.PermLogsFiles)
	st.Manifest.LogFiles = []string{"/var/log/nginx/*.log"}
	return st
}

func TestCLIAcceptNeedsConsentDigestWhenScoped(t *testing.T) {
	f := &fakePluginMgr{status: scopedCLIStatus()}
	digest := plugin.ConsentDigest(f.status.Manifest, f.status.Manifest.Permissions, f.status.PackageSHA256)
	code, out, errOut := runPluginCmd(t, f, "", "enable", "demo", "--accept=logs.files")
	if code != 1 || !strings.Contains(errOut, "--consent") || !strings.Contains(out+errOut, digest) || len(f.enabled) != 0 {
		t.Fatalf("accept by name only: %d out=%q err=%q", code, out, errOut)
	}
	if code, _, errOut := runPluginCmd(t, f, "", "enable", "demo", "--accept=logs.files", "--consent="+digest); code != 0 || len(f.enabled) != 1 || f.enabled[0].ConsentDigest != digest {
		t.Fatalf("with digest: %d %q %+v", code, errOut, f.enabled)
	}
	f.enabled = nil
	if code, _, _ := runPluginCmd(t, f, "y\n", "enable", "demo"); code != 0 || len(f.enabled) != 1 || f.enabled[0].ConsentDigest != digest {
		t.Fatalf("interactive: %+v", f.enabled)
	}
}

func TestCLIInstallPrintsConsentDigestWhenScoped(t *testing.T) {
	f := &fakePluginMgr{status: scopedCLIStatus()}
	code, out, _ := runPluginCmd(t, f, "", "install", "demo")
	want := plugin.ConsentDigest(f.status.Manifest, f.status.Manifest.Permissions, f.status.PackageSHA256)
	if code != 0 || !strings.Contains(out, "consent digest: "+want) {
		t.Fatalf("%d %q", code, out)
	}
}

func TestCLIConsentTakesSpacedValueAnywhere(t *testing.T) {
	f := &fakePluginMgr{status: scopedCLIStatus()}
	digest := plugin.ConsentDigest(f.status.Manifest, f.status.Manifest.Permissions, f.status.PackageSHA256)
	for _, args := range [][]string{
		{"demo", "--accept=logs.files", "--consent", digest},
		{"--accept=logs.files", "--consent", digest, "demo"},
	} {
		f.enabled = nil
		if code, _, errOut := runPluginCmd(t, f, "", "enable", args...); code != 0 || len(f.enabled) != 1 || f.enabled[0].ConsentDigest != digest {
			t.Fatalf("%q: %d %q %+v", args, code, errOut, f.enabled)
		}
	}
	code, out, errOut := runPluginCmd(t, f, "", "enable", "demo", "extra")
	errOut += out
	if code == 0 || !strings.Contains(errOut, "--consent") {
		t.Fatalf("usage omits --consent: %q", errOut)
	}
}
