package main

import (
	"errors"
	"fmt"
	"io"
)

// sweepQueue collects registry workflow dispatches so each repo is started once per invocation.
type sweepQueue struct {
	order    []string
	tags     map[string]string
	required map[string]bool
}

// add queues a release.yml dispatch for repo; a non-empty tag becomes the tag input.
func (q *sweepQueue) add(repo, tag string, required bool) {
	if q == nil {
		return
	}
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
	var errs []error
	for _, repo := range q.order {
		args := []string{"workflow", "run", "release.yml", "-R", repo}
		manual := "gh workflow run release.yml -R " + repo
		if tag := q.tags[repo]; tag != "" {
			args = append(args, "-f", "tag="+tag)
			manual += " -f tag=" + tag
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
