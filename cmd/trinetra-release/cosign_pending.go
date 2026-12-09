package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

var errNoMenuTTY = errors.New("cosign: no target given and no terminal available for the menu; name the target (cosign vX.Y.Z --key FILE, or cosign <id>-vX.Y.Z --key FILE) or list drafts with cosign --pending")

type pendingItem struct {
	kind    string
	target  string
	repo    string
	created time.Time
}

type apiRelease struct {
	Tag     string    `json:"tag_name"`
	Draft   bool      `json:"draft"`
	Created time.Time `json:"created_at"`
	Assets  []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

// listRepoPending returns the drafts in repo that still await a maintainer signature.
func listRepoPending(repo string) ([]pendingItem, error) {
	raw, err := ghOutput("api", "repos/"+repo+"/releases?per_page=100")
	if err != nil {
		return nil, fmt.Errorf("list releases of %s: %w", repo, err)
	}
	var rels []apiRelease
	if err := json.Unmarshal(raw, &rels); err != nil {
		return nil, fmt.Errorf("list releases of %s: %w", repo, err)
	}
	var out []pendingItem
	for _, r := range rels {
		if !r.Draft {
			continue
		}
		has := map[string]bool{}
		for _, a := range r.Assets {
			has[a.Name] = true
		}
		tg, err := classifyTarget(r.Tag)
		if err != nil {
			continue
		}
		switch {
		case tg.kind == kindRelease && has["manifest.ci.sig"] && !has["manifest.maint.sig"],
			tg.kind == kindPlugin && !has[plugin.ManifestMaintSigName]:
			out = append(out, pendingItem{kind: tg.kind, target: r.Tag, repo: repo, created: r.Created})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].created.After(out[j].created) })
	return out, nil
}

// listPending collects pending drafts from both repositories (once when they are the same).
func listPending(releaseRepo, pluginRepo string) ([]pendingItem, error) {
	repos := []string{releaseRepo}
	if pluginRepo != releaseRepo {
		repos = append(repos, pluginRepo)
	}
	var all []pendingItem
	for _, r := range repos {
		items, err := listRepoPending(r)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
	}
	return all, nil
}

func pendingRepos(o cosignOpts) (string, string) {
	if o.repo != "" {
		return o.repo, o.repo
	}
	return defaultReleaseRepo, defaultPluginRepo
}

func age(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// formatPending renders the numbered list; with a non-empty keyHint each entry also shows
// the exact command that signs it.
func formatPending(items []pendingItem, now time.Time, keyHint string) string {
	var b strings.Builder
	for i, it := range items {
		fmt.Fprintf(&b, "%3d) %-8s %-28s %-32s draft %s\n", i+1, it.kind, it.target, it.repo, age(now.Sub(it.created)))
		if keyHint != "" {
			fmt.Fprintf(&b, "      trinetra-release cosign %s --key %s --repo %s\n", it.target, keyHint, it.repo)
		}
	}
	return b.String()
}

func cmdCosignPending(o cosignOpts) error {
	rel, plug := pendingRepos(o)
	items, err := listPending(rel, plug)
	if err != nil {
		return fmt.Errorf("cosign: %w", err)
	}
	if len(items) == 0 {
		fmt.Println("nothing awaiting a maintainer signature")
		return nil
	}
	hint := o.keyFile
	if hint == "" {
		hint = "KEYFILE"
	}
	fmt.Print(formatPending(items, time.Now(), hint))
	return nil
}

// parseSelection reads a menu answer: "q" or empty quits, "a" selects all, otherwise a
// comma-separated list of 1-based numbers. It returns zero-based indexes in the order given.
func parseSelection(line string, n int) (idx []int, quit bool, err error) {
	line = strings.TrimSpace(line)
	switch strings.ToLower(line) {
	case "", "q":
		return nil, true, nil
	case "a":
		for i := 0; i < n; i++ {
			idx = append(idx, i)
		}
		return idx, false, nil
	}
	seen := map[int]bool{}
	for _, f := range strings.Split(line, ",") {
		v, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || v < 1 || v > n {
			return nil, false, fmt.Errorf("%q is not a number from 1 to %d", strings.TrimSpace(f), n)
		}
		if !seen[v-1] {
			seen[v-1] = true
			idx = append(idx, v-1)
		}
	}
	return idx, false, nil
}

type cosignSummary struct {
	signed, skipped, failed []string
}

// runItems runs each item in order; a failure or declined confirmation never stops the rest.
func runItems(items []pendingItem, stopped func() bool, run func(pendingItem) error, out io.Writer) cosignSummary {
	var s cosignSummary
	for _, it := range items {
		if stopped != nil && stopped() {
			fmt.Fprintf(out, "\nnot started %s: interrupted\n", it.target)
			s.skipped = append(s.skipped, it.target)
			continue
		}
		fmt.Fprintf(out, "\n== %s (%s) ==\n", it.target, it.repo)
		err := run(it)
		switch {
		case err == nil:
			s.signed = append(s.signed, it.target)
		case errors.Is(err, errDeclined):
			fmt.Fprintf(out, "skipped %s: %v\n", it.target, err)
			s.skipped = append(s.skipped, it.target)
		default:
			fmt.Fprintf(out, "failed %s: %v\n", it.target, err)
			s.failed = append(s.failed, it.target)
		}
	}
	fmt.Fprintf(out, "\nsummary\n  signed: %s\n  skipped: %s\n  failed: %s\n", joinOrNone(s.signed), joinOrNone(s.skipped), joinOrNone(s.failed))
	return s
}

func joinOrNone(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}

// askLine prompts on the controlling terminal and returns the trimmed answer.
func askLine(prompt string) (string, error) {
	tty, err := openConfirmTTY()
	if err != nil {
		return "", errNoMenuTTY
	}
	defer tty.Close()
	fmt.Fprint(tty, prompt)
	line, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// cosignInteractive lists pending drafts, lets the maintainer pick, and signs each pick with
// the full per-item review and confirmation; the key is decrypted once.
func cosignInteractive(o cosignOpts, prod update.KeySet, sess *keySession, out io.Writer) error {
	rel, plug := pendingRepos(o)
	tty, err := openConfirmTTY()
	if err != nil {
		return errNoMenuTTY
	}
	tty.Close()
	items, err := listPending(rel, plug)
	if err != nil {
		return fmt.Errorf("cosign: %w", err)
	}
	if len(items) == 0 {
		fmt.Fprintln(out, "nothing awaiting a maintainer signature")
		return nil
	}
	fmt.Fprint(out, formatPending(items, time.Now(), ""))
	var picked []int
	for {
		line, err := askLine("Sign which? (e.g. 1,3 / a = all / q = quit): ")
		if err != nil {
			return err
		}
		sel, quit, err := parseSelection(line, len(items))
		if err != nil {
			fmt.Fprintln(out, err)
			continue
		}
		if quit {
			fmt.Fprintln(out, "nothing signed")
			return nil
		}
		picked = sel
		break
	}
	chosen := make([]pendingItem, len(picked))
	for i, p := range picked {
		chosen[i] = items[p]
	}
	o.sweeps = &sweepQueue{}
	w, stop := watchInterrupt(out, make(chan os.Signal, 1))
	defer stop()
	s := runItems(chosen, w.interrupted, func(it pendingItem) error {
		oi := o
		oi.target, oi.repo = it.target, it.repo
		tg, err := classifyTarget(it.target)
		if err != nil {
			return err
		}
		if tg.kind == kindRelease {
			ans, err := askLine("rebuild check? [Y/n] ")
			if err != nil {
				return err
			}
			oi.rebuild = !strings.HasPrefix(strings.ToLower(ans), "n")
		}
		return cosignOne(oi, tg, prod, sess, out)
	}, out)
	err = o.sweeps.flush(out)
	if len(s.failed) > 0 {
		err = errors.Join(fmt.Errorf("cosign: %d item(s) failed", len(s.failed)), err)
	}
	if w.interrupted() {
		err = errors.Join(err, errInterrupted)
	}
	return err
}
