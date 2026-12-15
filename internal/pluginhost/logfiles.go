package pluginhost

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/hostlog"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const logWindow = time.Minute

type logBurst struct {
	at time.Time
	n  int64
}

type logLimiter struct {
	mu       sync.Mutex
	inflight map[string]int
	calls    map[string][]logBurst
	bytes    map[string][]logBurst

	maxInflight, maxCalls int
}

func prune(bs []logBurst, now time.Time) ([]logBurst, int64) {
	kept, total := bs[:0], int64(0)
	for _, b := range bs {
		if now.Sub(b.at) < logWindow {
			kept = append(kept, b)
			total += b.n
		}
	}
	return kept, total
}

func (l *logLimiter) acquire(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inflight == nil {
		l.inflight = map[string]int{}
	}
	if l.inflight[id] >= cmp.Or(l.maxInflight, protocol.MaxLogInflight) {
		return false
	}
	l.inflight[id]++
	return true
}

func (l *logLimiter) release(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inflight[id]--; l.inflight[id] <= 0 {
		delete(l.inflight, id)
	}
}

func (l *logLimiter) call(id string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.calls == nil {
		l.calls = map[string][]logBurst{}
	}
	kept, total := prune(l.calls[id], now)
	if total >= int64(cmp.Or(l.maxCalls, protocol.LogCallsPerMinute)) {
		l.calls[id] = kept
		return false
	}
	l.calls[id] = append(kept, logBurst{now, 1})
	return true
}

func (l *logLimiter) used(id string, now time.Time) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	kept, total := prune(l.bytes[id], now)
	if l.bytes != nil {
		l.bytes[id] = kept
	}
	return total
}

func (l *logLimiter) charge(id string, n int64, now time.Time) {
	if n <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bytes == nil {
		l.bytes = map[string][]logBurst{}
	}
	l.bytes[id] = append(l.bytes[id], logBurst{now, n})
}

func (h *Host) logPolicy(id string) hostlog.Policy {
	var pol hostlog.Policy
	if inv := h.inventory(); inv != nil {
		if p, ok := inv.Get(id); ok {
			pol.Patterns = append(pol.Patterns, p.GrantedScope.LogFiles...)
		}
	}
	if h.d.LogRoots != nil {
		pol.Roots = h.d.LogRoots()
	} else {
		pol.Roots = []string{manifest.DefaultLogRoot}
	}
	return pol
}

func (h *Host) logOpen(p hostlog.Policy, path string) (*os.File, os.FileInfo, error) {
	if h.d.LogOpen != nil {
		return h.d.LogOpen(p, path)
	}
	return hostlog.Open(p, path)
}

func (h *Host) logList(p hostlog.Policy, max int) ([]protocol.LogFileInfo, bool, error) {
	if h.d.LogList != nil {
		return h.d.LogList(p, max)
	}
	return hostlog.List(p, max)
}

func runAsUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "uid " + strconv.Itoa(os.Getuid())
}

// logOpenError words an open failure for a path the grant covers; it never names another path.
func logOpenError(path string, err error) error {
	var errno syscall.Errno
	switch {
	case errors.Is(err, hostlog.ErrNotGranted):
		return fmt.Errorf("%w: %v", protocol.ErrPermissionDenied, hostlog.ErrNotGranted)
	case errors.Is(err, hostlog.ErrUnsupported):
		return err
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ENOTDIR):
		return fmt.Errorf("%w: %s", protocol.ErrNoLogFile, path)
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return fmt.Errorf("Trinetra runs as %s and cannot read %s; add that user to the file's group", runAsUser(), path)
	case errors.Is(err, syscall.ELOOP):
		return fmt.Errorf("log file %s is, or lies behind, a symlink; Trinetra does not follow symlinks", path)
	case errors.Is(err, hostlog.ErrNotRegular), errors.Is(err, hostlog.ErrHardLinked):
		return fmt.Errorf("log file %s: %v", path, err)
	case errors.As(err, &errno):
		return fmt.Errorf("cannot open log file %s: %v", path, errno)
	}
	return fmt.Errorf("cannot open log file %s", path)
}

func (h *Host) logAdmit(id string) (release func(), err error) {
	if !h.logRead.acquire(id) {
		return nil, fmt.Errorf("%w: too many log reads in flight", protocol.ErrBusy)
	}
	if !h.logRead.call(id, h.d.Now()) {
		h.logRead.release(id)
		return nil, fmt.Errorf("%w: log reads rate limited to %d calls a minute", protocol.ErrRateLimited, protocol.LogCallsPerMinute)
	}
	return func() { h.logRead.release(id) }, nil
}

// LogFiles lists the host log files matching the patterns id was granted.
func (h *Host) LogFiles(id string) (protocol.LogFilesResponse, error) {
	if err := h.need(id, protocol.MethodLogFiles, manifest.PermLogsFiles); err != nil {
		return protocol.LogFilesResponse{}, err
	}
	release, err := h.logAdmit(id)
	if err != nil {
		return protocol.LogFilesResponse{}, err
	}
	defer release()
	pol := h.logPolicy(id)
	if len(pol.Patterns) == 0 {
		return protocol.LogFilesResponse{Files: []protocol.LogFileInfo{}}, nil
	}
	files, trunc, err := h.logList(pol, protocol.MaxLogFilesListed)
	if err != nil {
		if errors.Is(err, hostlog.ErrUnsupported) {
			return protocol.LogFilesResponse{}, err
		}
		return protocol.LogFilesResponse{}, fmt.Errorf("listing log files failed: Trinetra runs as %s and cannot read a granted directory (%v)", runAsUser(), errorText(err))
	}
	if files == nil {
		files = []protocol.LogFileInfo{}
	}
	return protocol.LogFilesResponse{Files: files, Truncated: trunc}, nil
}

func errorText(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno.Error()
	}
	return "error"
}

// ReadLogFile reads a window of a granted host log file, reopening it by path so rotation is seen.
func (h *Host) ReadLogFile(id string, r protocol.ReadLogFileRequest) (protocol.ReadLogFileResponse, error) {
	if err := h.need(id, protocol.MethodReadLogFile, manifest.PermLogsFiles); err != nil {
		return protocol.ReadLogFileResponse{}, err
	}
	if r.Max < 0 {
		return protocol.ReadLogFileResponse{}, errors.New("max must not be negative")
	}
	if r.Max == 0 {
		r.Max = protocol.DefaultLogRead
	}
	r.Max = min(r.Max, protocol.MaxLogRead)
	release, err := h.logAdmit(id)
	if err != nil {
		return protocol.ReadLogFileResponse{}, err
	}
	defer release()
	room := protocol.LogBytesPerMinute - h.logRead.used(id, h.d.Now())
	if room <= 0 {
		return protocol.ReadLogFileResponse{}, fmt.Errorf("%w: log reads rate limited to %d MiB a minute", protocol.ErrRateLimited, protocol.LogBytesPerMinute>>20)
	}
	f, fi, err := h.logOpen(h.logPolicy(id), r.Path)
	if err != nil {
		return protocol.ReadLogFileResponse{}, logOpenError(r.Path, err)
	}
	defer f.Close()
	size := fi.Size()
	off := r.Offset
	if off < 0 {
		off = max(size+off, 0)
	}
	out := protocol.ReadLogFileResponse{Offset: off, Size: size, ID: hostlog.FileID(fi)}
	want := min(int64(r.Max), room, max(size-off, 0))
	if want <= 0 {
		out.EOF = off >= size
		out.Data = []byte{}
		return out, nil
	}
	buf := make([]byte, want)
	n, err := f.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return protocol.ReadLogFileResponse{}, fmt.Errorf("reading log file %s failed", r.Path)
	}
	h.logRead.charge(id, int64(n), h.d.Now())
	out.Data = buf[:n]
	out.EOF = off+int64(n) >= size
	return out, nil
}
