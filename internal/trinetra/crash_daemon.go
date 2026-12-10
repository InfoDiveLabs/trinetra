package trinetra

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/version"
)

const maxConfigHash = 1 << 20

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
