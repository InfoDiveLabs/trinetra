package pluginsdk_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
)

type collector struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *collector) add(b []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf.Write(b)
	return nil
}

func (c *collector) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *collector) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c.String() == want {
			return
		}
		if len(c.String()) > len(want) || !strings.HasPrefix(want, c.String()) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("got %q, want %q", c.String(), want)
}

func startFollow(t *testing.T, p *pluginsdk.Plugin, path string, opts pluginsdk.LogFollowOptions, c *collector) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.FollowLogFileWith(ctx, path, opts, c.add) }()
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("FollowLogFile did not stop")
			return nil
		}
	}
}

func logPlugin(t *testing.T) (*pluginsdktest.FakeHost, *pluginsdk.Plugin) {
	t.Helper()
	h := pluginsdktest.New(t, "probe", []plugin.Permission{plugin.PermLogsFiles}, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	return h, p
}

const logPath = "/var/log/app/access.log"

var fast = pluginsdk.LogFollowOptions{FromStart: true, Poll: 5 * time.Millisecond}

func TestSDKLogFilesAndRead(t *testing.T) {
	h, p := logPlugin(t)
	h.SetLogFile(logPath, "hello\nworld\n")
	files, err := p.LogFiles()
	if err != nil || len(files.Files) != 1 || files.Files[0].Path != logPath || files.Files[0].Size != 12 || files.Files[0].ID == "" {
		t.Fatalf("%+v %v", files, err)
	}
	got, err := p.ReadLogFile(plugin.ReadLogFileRequest{Path: logPath, Offset: -6})
	if err != nil || string(got.Data) != "world\n" || got.Offset != 6 || !got.EOF || got.ID != files.Files[0].ID {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestSDKLogFilesDeniedWithoutGrant(t *testing.T) {
	h := pluginsdktest.New(t, "probe", nil, nil)
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("probe")})
	h.Start(p)
	if _, err := p.LogFiles(); err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("%v", err)
	}
	if err := p.FollowLogFile(context.Background(), logPath, func([]byte) error { return nil }); err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("%v", err)
	}
}

func TestFollowLogFileRenameRotation(t *testing.T) {
	h, p := logPlugin(t)
	h.SetLogFile(logPath, "a\nb\n")
	c := &collector{}
	stop := startFollow(t, p, logPath, fast, c)
	c.waitFor(t, "a\nb\n")
	h.RotateLogFile(logPath)
	h.SetLogFile(logPath, "c\n")
	c.waitFor(t, "a\nb\nc\n")
	h.SetLogFile(logPath, "c\nd\n")
	c.waitFor(t, "a\nb\nc\nd\n")
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

func TestFollowLogFileRotationBeforeItIsRead(t *testing.T) {
	h, p := logPlugin(t)
	h.SetLogFile(logPath, "a\nb\n")
	h.RotateLogFile(logPath)
	h.SetLogFile(logPath, "c\n")
	c := &collector{}
	stop := startFollow(t, p, logPath, pluginsdk.LogFollowOptions{FromStart: true, Poll: 5 * time.Millisecond}, c)
	c.waitFor(t, "c\n")
	stop()
}

func TestFollowLogFileDrainsOldFileAfterRotation(t *testing.T) {
	h, p := logPlugin(t)
	h.SetLogFile(logPath, "a\n")
	c := &collector{}
	stop := startFollow(t, p, logPath, fast, c)
	c.waitFor(t, "a\n")
	h.SetLogFile(logPath, "a\nb\n")
	h.RotateLogFile(logPath)
	h.SetLogFile(logPath, "c\n")
	c.waitFor(t, "a\nb\nc\n")
	stop()
}

func TestFollowLogFileCopyTruncate(t *testing.T) {
	h, p := logPlugin(t)
	h.SetLogFile(logPath, "first line\n")
	c := &collector{}
	stop := startFollow(t, p, logPath, fast, c)
	c.waitFor(t, "first line\n")
	h.SetLogFile(logPath, "")
	h.SetLogFile(logPath, "two\n")
	c.waitFor(t, "first line\ntwo\n")
	stop()
}

func TestFollowLogFileStartsAtEndByDefault(t *testing.T) {
	h, p := logPlugin(t)
	h.SetLogFile(logPath, "old\n")
	c := &collector{}
	stop := startFollow(t, p, logPath, pluginsdk.LogFollowOptions{Poll: 5 * time.Millisecond}, c)
	time.Sleep(60 * time.Millisecond)
	h.SetLogFile(logPath, "old\nnew\n")
	c.waitFor(t, "new\n")
	stop()
}

func TestFollowLogFileWaitsForMissingFile(t *testing.T) {
	h, p := logPlugin(t)
	c := &collector{}
	stop := startFollow(t, p, logPath, pluginsdk.LogFollowOptions{Poll: 5 * time.Millisecond}, c)
	time.Sleep(40 * time.Millisecond)
	h.SetLogFile(logPath, "born\n")
	c.waitFor(t, "born\n")
	stop()
}

func TestFollowLogFileReadsLargeFilesInChunks(t *testing.T) {
	h, p := logPlugin(t)
	big := strings.Repeat("x", plugin.MaxLogRead*2+17)
	h.SetLogFile(logPath, big)
	c := &collector{}
	stop := startFollow(t, p, logPath, fast, c)
	c.waitFor(t, big)
	stop()
}

func TestFollowLogFileCallbackErrorStops(t *testing.T) {
	h, p := logPlugin(t)
	h.SetLogFile(logPath, "a\n")
	boom := errors.New("boom")
	if err := p.FollowLogFileWith(context.Background(), logPath, fast, func([]byte) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
}

func TestFollowLogFileStopsOnContext(t *testing.T) {
	h, p := logPlugin(t)
	h.SetLogFile(logPath, "a\n")
	c := &collector{}
	stop := startFollow(t, p, logPath, fast, c)
	c.waitFor(t, "a\n")
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

func TestFollowLogFilePermissionErrorEnds(t *testing.T) {
	h, p := logPlugin(t)
	h.SetLogFileError("denied by the host")
	err := p.FollowLogFileWith(context.Background(), logPath, fast, func([]byte) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "denied by the host") {
		t.Fatalf("%v", err)
	}
}
