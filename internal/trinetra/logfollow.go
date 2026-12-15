package trinetra

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
)

const (
	logFollowMaxStreams = 4
	logFollowBuffer     = 256
	logFollowMaxLine    = 64 << 10
	logFollowIdle       = 15 * time.Minute
)

var errTooManyLogStreams = errors.New("too many concurrent log streams")

// followSource starts a long-running process and returns its merged stdout+stderr; closing the
// reader terminates the whole process group and reaps it.
type followSource interface {
	Start(ctx context.Context, name string, args ...string) (io.ReadCloser, error)
}

type osFollow struct{}

type procReader struct {
	io.Reader
	cancel context.CancelFunc
	pr     *io.PipeReader
	done   chan struct{}
	once   sync.Once
}

func (p *procReader) Close() error {
	p.once.Do(func() {
		p.cancel()
		_ = p.pr.Close()
		<-p.done
	})
	return nil
}

func (osFollow) Start(ctx context.Context, name string, args ...string) (io.ReadCloser, error) {
	cctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(cctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	done := make(chan struct{})
	safego.Once("logfollow:wait", func(context.Context) {
		defer close(done)
		_ = cmd.Wait()
		_ = pw.Close()
	})
	return &procReader{Reader: pr, cancel: cancel, pr: pr, done: done}, nil
}

// logFollower runs bounded `docker logs --follow` streams.
type logFollower struct {
	src   followSource
	slots chan struct{}
	buf   int
	idle  time.Duration
}

func newLogFollower(src followSource, maxStreams, buf int, idle time.Duration) *logFollower {
	return &logFollower{src: src, slots: make(chan struct{}, maxStreams), buf: buf, idle: idle}
}

var defaultLogFollower = newLogFollower(osFollow{}, logFollowMaxStreams, logFollowBuffer, logFollowIdle)

// follow validates name, claims a stream slot and starts the docker child; the child lives
// until ctx is cancelled, the stream idles out, or docker exits.
func (f *logFollower) follow(ctx context.Context, x Exec, fs FileSource, name string, tail int) (<-chan core.LogLine, error) {
	da, err := resolveContainer(x, fs, name)
	if err != nil {
		return nil, err
	}
	select {
	case f.slots <- struct{}{}:
	default:
		return nil, errTooManyLogStreams
	}
	if tail < 0 {
		tail = 0
	}
	args := []string{"docker", "logs", "--follow", "--timestamps", "--tail", strconv.Itoa(tail), name}
	if da.sudo {
		args = append([]string{"sudo"}, args...)
	}
	rc, err := f.src.Start(ctx, args[0], args[1:]...)
	if err != nil {
		<-f.slots
		return nil, err
	}
	out := make(chan core.LogLine, f.buf)
	safego.Once("logfollow:stream", func(context.Context) {
		defer func() { <-f.slots }()
		defer close(out)
		defer rc.Close()
		stop := context.AfterFunc(ctx, func() {
			defer safego.Catch("logfollow:stream", nil)
			_ = rc.Close()
		})
		defer stop()
		idle := time.AfterFunc(f.idle, func() {
			defer safego.Catch("logfollow:stream", nil)
			_ = rc.Close()
		})
		defer idle.Stop()

		br := bufio.NewReaderSize(rc, 4096)
		dropped := 0
		for {
			line, err := readLogLine(br)
			if line != "" || err == nil {
				idle.Reset(f.idle)
				select {
				case out <- core.LogLine{Text: line, Dropped: dropped}:
					dropped = 0
				default:
					dropped++
				}
			}
			if err != nil {
				return
			}
		}
	})
	return out, nil
}

// readLogLine reads one line, truncating anything past logFollowMaxLine.
func readLogLine(br *bufio.Reader) (string, error) {
	var line []byte
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(line) < logFollowMaxLine {
			line = append(line, chunk...)
		}
		if err != nil || !isPrefix {
			if len(line) > logFollowMaxLine {
				line = line[:logFollowMaxLine]
			}
			return string(line), err
		}
	}
}
