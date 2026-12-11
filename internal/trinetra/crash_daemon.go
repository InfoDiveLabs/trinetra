package trinetra

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/internal/version"
)

const (
	maxConfigHash     = 1 << 20
	maxImportAge      = 30 * 24 * time.Hour
	oldBrokerErrsName = "broker-errors.jsonl"
)

var maxOldBrokerFile int64 = 4 << 20

var (
	processStart     = time.Now()
	crashDeadline    = 5 * time.Second
	exitProcess      = os.Exit
	writeCrashReport = errlog.WriteCrash
)

func configHash(path string) string {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() > maxConfigHash {
		return ""
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxConfigHash+1))
	if err != nil || n > maxConfigHash {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func allStacks() string {
	buf := make([]byte, 64<<10)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) || len(buf) >= errlog.MaxCrashStacks {
			return string(buf[:n])
		}
		buf = make([]byte, 2*len(buf))
	}
}

func armExitWatchdog(code int) {
	exit := exitProcess
	time.AfterFunc(crashDeadline, func() { exit(code) })
}

func recordCrash(j *errlog.Journal, source, component, msg string, stack []byte) {
	dir := j.Dir()
	if dir == "" {
		dir = errlog.Dir(stateDir)
	}
	r := errlog.Record{
		Time:      time.Now().UTC().Format(time.RFC3339Nano),
		Level:     errlog.LevelError,
		Component: component,
		Msg:       errlog.RedactSecrets(msg),
		Stack:     errlog.RedactSecrets(string(stack)),
		Version:   version.String(),
	}
	if _, err := writeCrashReport(dir, errlog.CrashReport{
		Time:       r.Time,
		Process:    "trinetra",
		Source:     source,
		Record:     r,
		Stacks:     allStacks(),
		Version:    r.Version,
		UptimeSec:  int64(time.Since(processStart) / time.Second),
		ConfigHash: configHash(cfgPath),
	}); err != nil {
		fmt.Fprintln(stderr, "crash report not written:", err)
	}
	_ = j.WriteSync(r)
}

func fatalExit(j *errlog.Journal, component string, err error) int {
	if err == nil {
		err = errors.New("fatal error without a cause")
	}
	fmt.Fprintln(stderr, err)
	armExitWatchdog(1)
	recordCrash(j, "fatal", component, err.Error(), debug.Stack())
	return 1
}

func recoverMain(j *errlog.Journal) {
	v := recover()
	if v == nil {
		return
	}
	stack := debug.Stack()
	msg := fmt.Sprintf("panic: %v", v)
	fmt.Fprintf(stderr, "%s\n\n%s", msg, stack)
	armExitWatchdog(2)
	recordCrash(j, "panic", "daemon", msg, stack)
	j.Close()
	exitProcess(2)
}

// importBrokerErrors moves the old broker-errors.jsonl files into j, oldest first, removing each once its lines are written.
func importBrokerErrors(stateDir string, j *errlog.Journal) {
	base := filepath.Join(stateDir, "plugins", oldBrokerErrsName)
	for _, p := range []string{base + ".2", base + ".1", base} {
		if !importBrokerFile(p, j) {
			return
		}
	}
}

var importWrite = (*errlog.Journal).WriteSync

func importBrokerFile(path string, j *errlog.Journal) bool {
	l := errlog.For("daemon")
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	if !fi.Mode().IsRegular() {
		l.Warnf("broker error import: removed %s, which is not a regular file (%s)", path, fi.Mode().Type())
		_ = os.RemoveAll(path)
		return true
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err = f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	truncated := fi.Size() > maxOldBrokerFile
	if truncated {
		if _, err := f.Seek(fi.Size()-maxOldBrokerFile, io.SeekStart); err != nil {
			return false
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxOldBrokerFile))
	if err != nil {
		return false
	}
	lines := bytes.Split(raw, []byte("\n"))
	if truncated && len(lines) > 0 {
		lines = lines[1:]
		_ = importWrite(j, errlog.Record{Level: errlog.LevelWarn, Component: "daemon",
			Msg: fmt.Sprintf("broker error import: %s was over %d bytes and was truncated; only its tail was imported", path, maxOldBrokerFile)})
	}
	now := time.Now()
	n := 0
	for i, line := range lines {
		var e pluginhost.BrokerError
		if json.Unmarshal(line, &e) != nil || e.Kind == "dropped" || e.Permission == "" {
			continue
		}
		r := e.Record()
		if t, err := time.Parse(time.RFC3339Nano, e.Time); err != nil || t.After(now) || now.Sub(t) > maxImportAge {
			r.Fields["orig_time"] = e.Time
			r.Time = now.UTC().Format(time.RFC3339Nano)
		}
		if importWrite(j, r) != nil {
			keepRest(path, lines[i:])
			return false
		}
		n++
	}
	syncJournal(j)
	if err := os.Remove(path); err != nil {
		return false
	}
	l.Infof("broker error import: %d records from %s", n, path)
	return true
}

func keepRest(path string, lines [][]byte) {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, bytes.Join(lines, []byte("\n")), 0o600); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

func syncJournal(j *errlog.Journal) {
	f, err := os.OpenFile(filepath.Join(j.Dir(), errlog.FileName), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	_ = f.Sync()
	_ = f.Close()
}
