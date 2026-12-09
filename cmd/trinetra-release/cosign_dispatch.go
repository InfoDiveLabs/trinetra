package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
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
	for _, repo := range q.order {
		args := []string{"workflow", "run", "release.yml", "-R", repo}
		manual := "gh workflow run release.yml -R " + shellQuote(repo)
		if tag := q.tags[repo]; tag != "" {
			args = append(args, "-f", "tag="+tag)
			manual += " -f " + shellQuote("tag="+tag)
		}
		if err := ghRun(args...); err != nil {
			if q.required[repo] {
				errs = append(errs, fmt.Errorf("cosign: signatures uploaded, but starting release.yml in %s failed: %w\nrun it by hand: %s", repo, err, manual))
			} else {
				fmt.Fprintf(out, "warning: could not start release.yml in %s: %v\nrun it by hand: %s\n", repo, err, manual)
			}
			continue
		}
		fmt.Fprintf(out, "started release.yml in %s\nfollow it: https://github.com/%s/actions/workflows/release.yml\n", repo, repo)
	}
	q.order, q.tags, q.required = nil, nil, nil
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

var exitProcess = os.Exit

// handleInterrupt dispatches whatever is queued, then exits 130.
func handleInterrupt(q *sweepQueue, out io.Writer) {
	fmt.Fprintln(out, "\ninterrupted; starting the registry workflow for signatures already uploaded")
	if err := q.flush(out); err != nil {
		fmt.Fprintln(out, err)
	}
	exitProcess(130)
}

// watchInterrupt flushes q on SIGINT/SIGTERM (or a value on sigs) and routes the passphrase prompt's interrupt the same way; stop undoes both.
func watchInterrupt(q *sweepQueue, out io.Writer, sigs chan os.Signal) (stop func()) {
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	prev := interruptExit
	interruptExit = func() { handleInterrupt(q, out) }
	done := make(chan struct{})
	go func() {
		select {
		case <-sigs:
			handleInterrupt(q, out)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(sigs)
		close(done)
		interruptExit = prev
	}
}
