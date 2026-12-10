package trinetra

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/version"
)

var processStart = time.Now()

func configHash(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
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
	if _, err := errlog.WriteCrash(dir, errlog.CrashReport{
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
	recordCrash(j, "fatal", component, err.Error(), debug.Stack())
	fmt.Fprintln(stderr, err)
	return 1
}

func recoverMain(j *errlog.Journal) {
	v := recover()
	if v == nil {
		return
	}
	stack := debug.Stack()
	msg := fmt.Sprintf("panic: %v", v)
	recordCrash(j, "panic", "daemon", msg, stack)
	fmt.Fprintf(stderr, "%s\n\n%s", msg, stack)
	j.Close()
	os.Exit(2)
}
