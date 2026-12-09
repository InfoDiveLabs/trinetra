package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

// sweepQueue collects registry workflow dispatches so each repo is started once per invocation.
type sweepQueue struct {
	mu       sync.Mutex
	order    []string
	tags     map[string]string
	required map[string]bool
}

// add queues a release.yml dispatch for repo; a non-empty tag becomes the tag input.
func (q *sweepQueue) add(repo, tag string, required bool) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.tags == nil {
		q.tags, q.required = map[string]string{}, map[string]bool{}
	}
	if _, ok := q.tags[repo]; !ok {
		q.order = append(q.order, repo)
	}
	if tag != "" {
		q.tags[repo] = tag
	} else if _, ok := q.tags[repo]; !ok {
		q.tags[repo] = ""
	}
	q.required[repo] = q.required[repo] || required
}

// flush dispatches release.yml once per queued repo; a failure for a required repo is an error naming the manual command.
func (q *sweepQueue) flush(out io.Writer) error {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	var errs []error
	var kept []string
	for _, repo := range q.order {
		args := []string{"workflow", "run", "release.yml", "-R", repo}
		manual := "gh workflow run release.yml -R " + shellQuote(repo)
		if tag := q.tags[repo]; tag != "" {
			args = append(args, "-f", "tag="+tag)
			manual += " -f " + shellQuote("tag="+tag)
		}
		if err := ghRun(args...); err != nil {
			kept = append(kept, repo)
			if q.required[repo] {
				errs = append(errs, fmt.Errorf("cosign: signatures uploaded, but starting release.yml in %s failed: %w\nrun it by hand: %s", repo, err, manual))
			} else {
				fmt.Fprintf(out, "warning: could not start release.yml in %s: %v\nrun it by hand: %s\n", repo, err, manual)
			}
			continue
		}
		fmt.Fprintf(out, "started release.yml in %s\nfollow it: https://github.com/%s/actions/workflows/release.yml\n", repo, repo)
		delete(q.tags, repo)
		delete(q.required, repo)
	}
	q.order = kept
	return errors.Join(errs...)
}

// queueRegistryAfterRelease asks for a registry run after a production release is co-signed.
func queueRegistryAfterRelease(o cosignOpts) {
	if !o.testkeys && o.repo == defaultReleaseRepo {
		o.sweeps.add(defaultPluginRepo, "", false)
	}
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9._/=:@+-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var errInterrupted = errors.New("interrupted")

// interruptWatch records SIGINT/SIGTERM during a batch; it never flushes or exits.
type interruptWatch struct {
	flag atomic.Bool
	ch   chan struct{}
	done chan struct{}
	wg   sync.WaitGroup
}

var activeWatch atomic.Pointer[interruptWatch]

func (w *interruptWatch) interrupted() bool { return w != nil && w.flag.Load() }

// watchInterrupt starts recording signals delivered to sigs; stop ends it.
func watchInterrupt(out io.Writer, sigs chan os.Signal) (w *interruptWatch, stop func()) {
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	w = &interruptWatch{ch: make(chan struct{}), done: make(chan struct{})}
	activeWatch.Store(w)
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		for {
			select {
			case <-sigs:
				if w.flag.CompareAndSwap(false, true) {
					fmt.Fprintln(out, "interrupt received; abandoning the current item, then starting the registry workflow for signatures already uploaded")
					close(w.ch)
				}
			case <-w.done:
				return
			}
		}
	}()
	return w, func() {
		signal.Stop(sigs)
		close(w.done)
		w.wg.Wait()
		activeWatch.CompareAndSwap(w, nil)
	}
}

// readLine reads one line from r; while a batch watcher is active an interrupt abandons the read.
func readLine(r io.Reader) (string, error) {
	w := activeWatch.Load()
	if w == nil {
		return bufio.NewReader(r).ReadString('\n')
	}
	type result struct {
		line string
		err  error
	}
	res := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(r).ReadString('\n')
		res <- result{line, err}
	}()
	select {
	case x := <-res:
		return x.line, x.err
	case <-w.ch:
		return "", errInterrupted
	}
}

func interruptedNow() bool { return activeWatch.Load().interrupted() }
