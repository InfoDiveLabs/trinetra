package trinetra

import (
	"bufio"
	"bytes"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestConfirmPushPrintsScopeDetails(t *testing.T) {
	prev := stdout
	t.Cleanup(func() { stdout = prev })
	var out bytes.Buffer
	stdout = &out
	st := plugin.Status{Installed: plugin.Installed{ID: "demo", Version: "1.0.0", Trust: plugin.TrustVerified, Manifest: plugin.Manifest{
		ID: "demo", Name: "Demo", Permissions: []plugin.Permission{plugin.PermLogsFiles, plugin.PermResourcesRaise},
		LogFiles: []string{"/var/log/nginx/*.log"}, Resources: &plugin.Resources{Memory: "1G"}}}}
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
