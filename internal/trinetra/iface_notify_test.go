package trinetra

import (
	"strings"
	"testing"
)

func TestCaptureNotifySocketHidesItFromChildren(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "/run/systemd/notify")
	captureNotifySocket()
	t.Cleanup(func() { notifySocket = "" })
	if notifySocket != "/run/systemd/notify" {
		t.Fatalf("notifySocket = %q", notifySocket)
	}
	out, err := osExec{}.Run("sh", "-c", `echo "[${NOTIFY_SOCKET-unset}]"`)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "[unset]" {
		t.Fatalf("child saw NOTIFY_SOCKET: %s", got)
	}
}
