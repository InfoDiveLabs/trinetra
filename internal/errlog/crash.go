package errlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	MaxCrashReports = 10
	MaxCrashStacks  = 1 << 20
)

const (
	crashLayout     = "20060102T150405.000Z"
	maxCrashFile    = 8 << 20
	maxNameAttempts = 1000
	runtimeHeader   = "runtime crash output; its first line went only to the daemon's stderr (journald)\n"
	futureSlack     = time.Hour
)

// CrashReport is one crash of the daemon or trinetra-web.
type CrashReport struct {
	Time       string `json:"time"`
	Process    string `json:"process"`
	Source     string `json:"source"`
	Record     Record `json:"record"`
	Stacks     string `json:"stacks"`
	Version    string `json:"version"`
	UptimeSec  int64  `json:"uptime_sec"`
	ConfigHash string `json:"config_hash"`
}

// CrashInfo is the summary of one crash report.
type CrashInfo struct {
	Name, Time, Process, Source, Msg string
}

// ErrCrashName is returned for a name that is not a crash report.
var ErrCrashName = errors.New("not a crash report name")

var (
	crashNameRE       = regexp.MustCompile(`^crash-[0-9TZ.]+\.json$`)
	crashMu           sync.Mutex
	crashBeforeRename func(tmp string)
	crashComponents   = map[string]string{"trinetra": "daemon", "trinetra-web": "web"}
)

func crashName(t time.Time) string {
	return "crash-" + t.UTC().Format(crashLayout) + ".json"
}

// WriteCrash atomically writes c as a new crash report under dir and keeps the newest MaxCrashReports.
func WriteCrash(dir string, c CrashReport) (string, error) {
	crashMu.Lock()
	defer crashMu.Unlock()
	if err := privateDir(dir); err != nil {
		return "", err
	}
	removeStaleTmp(dir)
	now := time.Now().UTC()
	if c.Time == "" {
		c.Time = now.Format(time.RFC3339Nano)
	}
	c.Time = head(sanitize(c.Time), maxShort)
	c.Process = head(sanitize(c.Process), maxShort)
	c.Source = head(sanitize(c.Source), maxShort)
	c.Version = head(sanitize(c.Version), maxShort)
	c.ConfigHash = head(sanitize(c.ConfigHash), maxShort)
	c.Record = redactCrashRecord(c.Record)
	c.Stacks = head(RedactSecrets(cutEnd(sanitize(head(c.Stacks, MaxCrashStacks)), MaxCrashStacks)), MaxCrashStacks)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(c); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".crash-*.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", err
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if crashBeforeRename != nil {
		crashBeforeRename(tmpName)
	}
	name, err := freeName(dir, now)
	if err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return "", err
	}
	done = true
	syncDir(dir)
	pruneCrashes(dir)
	return name, nil
}

func redactCrashRecord(r Record) Record {
	return Clean(ForPlugin(Clean(r)))
}

func freeName(dir string, t time.Time) (string, error) {
	for i := 0; i < maxNameAttempts; i++ {
		name := crashName(t.Add(time.Duration(i) * time.Millisecond))
		if _, err := os.Lstat(filepath.Join(dir, name)); errors.Is(err, os.ErrNotExist) {
			return name, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", errors.New("no free crash report name")
}

func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s: not a directory", dir)
	}
	if fi.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

func removeStaleTmp(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if n := e.Name(); strings.HasPrefix(n, ".crash-") && strings.HasSuffix(n, ".tmp") {
			_ = os.Remove(filepath.Join(dir, n))
		}
	}
}

func crashNames(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if crashNameRE.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	return names, nil
}

func pruneCrashes(dir string) {
	names, err := crashNames(dir)
	if err != nil {
		return
	}
	limit := time.Now().Add(futureSlack)
	var ours []string
	for _, n := range names {
		if t, err := time.Parse(crashLayout, strings.TrimSuffix(strings.TrimPrefix(n, "crash-"), ".json")); err == nil && !t.After(limit) {
			ours = append(ours, n)
		}
	}
	for _, n := range ours[min(len(ours), MaxCrashReports):] {
		_ = os.Remove(filepath.Join(dir, n))
	}
}

// Crashes lists the crash reports under dir, newest first.
func Crashes(dir string) ([]CrashInfo, error) {
	names, err := crashNames(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []CrashInfo
	for _, n := range names {
		c, err := ReadCrash(dir, n)
		if errors.Is(err, errNotCrashFile) {
			continue
		}
		info := CrashInfo{Name: n}
		if err == nil {
			info.Time, info.Process, info.Source, info.Msg = c.Time, c.Process, c.Source, c.Record.Msg
		}
		out = append(out, info)
	}
	return out, nil
}

var errNotCrashFile = errors.New("crash report is not a regular file")

// ReadCrash reads one crash report by name; any other name returns ErrCrashName.
func ReadCrash(dir, name string) (CrashReport, error) {
	var c CrashReport
	if !crashNameRE.MatchString(name) {
		return c, ErrCrashName
	}
	f, err := openPlain(filepath.Join(dir, name), os.O_RDONLY)
	if err != nil {
		return c, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxCrashFile+1))
	if err != nil {
		return c, err
	}
	if len(b) > maxCrashFile {
		return c, errors.New("crash report too large")
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

func openPlain(path string, flag int) (*os.File, error) {
	f, err := os.OpenFile(path, flag|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, errNotCrashFile
		}
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, errNotCrashFile
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Nlink != 1 {
		f.Close()
		return nil, errors.New("crash file has more than one link")
	}
	return f, nil
}

func crashOutputPath(dir, process string) (string, error) {
	if _, ok := crashComponents[process]; !ok {
		return "", fmt.Errorf("unknown process %q", process)
	}
	return filepath.Join(dir, "crash-output-"+process+".txt"), nil
}

// ArmCrashOutput sends the runtime's fatal output for the rest of this process to <dir>/crash-output-<process>.txt.
func ArmCrashOutput(dir, process string) error {
	path, err := crashOutputPath(dir, process)
	if err != nil {
		return err
	}
	if err := privateDir(dir); err != nil {
		return err
	}
	f, err := openPlain(path, os.O_WRONLY|os.O_CREATE)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	return debug.SetCrashOutput(f, debug.CrashOptions{})
}

// AdoptCrashOutput turns a leftover crash-output file into a crash report and a journal record, then empties it.
func AdoptCrashOutput(dir, process string, j *Journal, version string) (bool, error) {
	path, err := crashOutputPath(dir, process)
	if err != nil {
		return false, err
	}
	f, err := openPlain(path, os.O_RDWR)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxCrashStacks))
	if err != nil {
		return false, err
	}
	if len(b) == 0 {
		return false, nil
	}
	content := string(b)
	if strings.HasPrefix(content, "\n") {
		content = runtimeHeader + content
	}
	r := Record{
		Time:      time.Now().UTC().Format(time.RFC3339Nano),
		Level:     LevelError,
		Component: crashComponents[process],
		Msg:       "previous run crashed",
		Stack:     content,
		Version:   version,
	}
	r = redactCrashRecord(r)
	_, werr := WriteCrash(dir, CrashReport{Time: r.Time, Process: process, Source: "runtime", Record: r, Stacks: content, Version: version})
	jerr := j.WriteSync(r)
	if werr != nil && (j == nil || jerr != nil) {
		return true, errors.Join(werr, jerr)
	}
	return true, errors.Join(werr, jerr, f.Truncate(0))
}
