// Package trinetra: update_cmd.go implements `trinetra update
// status|check|apply|rollback|guard`.
package trinetra

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/internal/version"
)

// updater bundles everything a self-update operation needs, all of it injectable for tests.
type updater struct {
	paths       updatePaths
	keys        update.KeySet
	x           Exec
	now         func() time.Time
	arch        string
	running     update.Version
	launchGuard func() error
	// sys runs systemctl for ensureWatchdog before a swap; nil (tests that
	// do not exercise it) skips that step.
	sys Exec
	// actor names who asked for this apply/rollback in the audit log
	// (cliActor() for the CLI, socketActor over the control socket).
	actor string
	// src overrides the source an operation fetches from; nil means "build it
	// from config" (updateSource(c)).
	src update.Source
	// fleetSrc is the master-backed source a fleet child's update.source=fleet reads from; nil
	// anywhere else.
	fleetSrc update.Source
	// rolloutHint says the "update available" alert should point at the fleet rollout command.
	rolloutHint func() bool
}

// applyOptions are `trinetra update apply`'s flags, or the equivalent when
// called from an updater method directly (e.g. tests).
type applyOptions struct {
	Version string
	Bundle  string
	Channel string
	Force   bool
	// Origin tags the install in state.json, e.g. "fleet:<rollout id>".
	Origin string
}

// updateStatus is `trinetra update status`'s JSON/table shape.
type updateStatus struct {
	Running   string          `json:"running"`
	Channel   string          `json:"channel"`
	Source    string          `json:"source"`
	Floor     string          `json:"floor"`
	Available string          `json:"available"`
	Previous  string          `json:"previous"`
	Pending   *update.Pending `json:"pending"`
	Last      *update.Result  `json:"last"`
	LastCheck int64           `json:"last_check"`
	// LastCheckError is the reason the most recent channel check failed to verify a pointer
	// ("" once one has verified).
	LastCheckError string   `json:"last_check_error,omitempty"`
	KeysLoaded     bool     `json:"keys_loaded"`
	Fingerprints   []string `json:"fingerprints"`
}

// clock returns u.now, or time.Now if it was left nil.
func (u updater) clock() time.Time {
	if u.now != nil {
		return u.now()
	}
	return time.Now()
}

// childReleaseSource is the fleet child daemon's master-backed source, set while it runs.
var childReleaseSource atomic.Pointer[update.Source]

func setChildReleaseSource(s update.Source) {
	if s == nil {
		childReleaseSource.Store(nil)
		return
	}
	childReleaseSource.Store(&s)
}

func currentChildReleaseSource() update.Source {
	if p := childReleaseSource.Load(); p != nil {
		return *p
	}
	return nil
}

// errNoSource explains why resolveSource found nothing for c.
func errNoSource(c *config.Config) error {
	if c.UpdateSource() == "fleet" {
		return fmt.Errorf("update.source=fleet needs fleet.role=child")
	}
	return errNoSource(c)
}

// updateSource builds the Source `trinetra update` operations use when the updater's own
// src field is nil: github when update.source=github (the default), nil otherwise (the
// fleet source is the running child daemon's, see updater.fleetSrc).
func updateSource(c *config.Config) update.Source {
	switch c.UpdateSource() {
	case "github":
		// BaseURL is "" (the real GitHub API) in every build except trinetra_testkeys with
		// TRINETRA_E2E_GITHUB_BASE_URL set.
		return update.GitHubSource{Repo: "InfoDiveLabs/trinetra", Token: c.Update.GitHubToken, BaseURL: e2eGitHubBaseURL()}
	default:
		return nil
	}
}

// resolveSource picks the source for one operation: an explicit --bundle directory first,
// then the updater's own src (set by tests), then one built fresh from config.
func (u updater) resolveSource(c *config.Config, bundle string) update.Source {
	if bundle != "" {
		return update.DirSource{Dir: bundle}
	}
	if u.src != nil {
		return u.src
	}
	if c.UpdateSource() == "fleet" {
		return u.fleetSrc
	}
	return updateSource(c)
}

// check fetches and verifies the channel pointer and the release it names, checks it
// against host policy (floor/running), and records the outcome.
func (u updater) check(ctx context.Context, c *config.Config) (update.Manifest, error) {
	channel := c.UpdateChannel()
	if channel == "off" {
		return update.Manifest{}, fmt.Errorf("updates are off (update.channel=off)")
	}
	src := u.resolveSource(c, "")
	if src == nil {
		return update.Manifest{}, errNoSource(c)
	}

	now := u.clock()
	ptr, err := update.FetchLatest(ctx, src, u.keys, channel, now)
	if err != nil {
		return update.Manifest{}, err
	}
	m, _, err := update.FetchRelease(ctx, src, u.keys, ptr.Version)
	if err != nil {
		return update.Manifest{}, err
	}

	var policyErr error
	err = update.WithState(u.paths.dir(), func(st *update.State) error {
		floor, hasFloor, ferr := st.FloorVersion(u.running)
		if ferr != nil {
			return ferr
		}
		policyErr = update.CheckPolicy(m, update.Policy{Channel: channel, Floor: floor, HasFloor: hasFloor, Running: u.running})
		if policyErr == nil && st.IsBad(m.Version) {
			policyErr = fmt.Errorf("%w: %s", errKnownBad, m.Version)
		}
		st.LastCheck = now.Unix()
		st.LastPointerIssued = ptr.Issued
		// Available drives the "update available" alert, the web Apply button and Telegram
		// /version, so it names only a release this host would actually accept.
		st.Available = ""
		if policyErr == nil {
			st.Available = m.Version
		}
		return nil
	})
	if err != nil {
		return update.Manifest{}, err
	}
	return m, policyErr
}

// errKnownBad is check's verdict for a release that verifies and passes policy but already
// failed its health check on this host: it is not offered as available.
var errKnownBad = errors.New("update: release failed its health check here before")

// preflightApply runs apply's fast, synchronous-only checks: the channel/source settings,
// and persisted state being readable and free of an already-pending update.
func (u updater) preflightApply(c *config.Config, opts applyOptions) error {
	channel := opts.Channel
	if channel == "" {
		channel = c.UpdateChannel()
	}
	if channel == "off" && opts.Bundle == "" {
		return fmt.Errorf("updates are off (update.channel=off)")
	}
	if u.resolveSource(c, opts.Bundle) == nil {
		return errNoSource(c)
	}
	if err := probeApplyLock(u.paths); err != nil {
		return err
	}
	st, err := update.LoadState(u.paths.dir())
	if err != nil {
		return err
	}
	if st.Pending != nil {
		return errUpdateInProgress
	}
	return nil
}

// preflightRollback runs rollback's fast, synchronous-only checks: the same "is there a
// previous build" and "is an update already pending" checks rollback runs first.
func (u updater) preflightRollback() error {
	if err := probeApplyLock(u.paths); err != nil {
		return err
	}
	prevCore := filepath.Join(u.paths.previous(), "trinetra")
	fi, err := os.Stat(prevCore)
	if err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("update: no previous build to roll back to")
	}
	st, err := update.LoadState(u.paths.dir())
	if err != nil {
		return err
	}
	if st.Pending != nil {
		return errUpdateInProgress
	}
	return nil
}

// apply installs a signed release: resolve channel/source/version, fetch and verify the
// release, check policy and the known-bad list, plan which binaries to install.
func (u updater) apply(ctx context.Context, c *config.Config, opts applyOptions) (update.Manifest, error) {
	channel := opts.Channel
	if channel == "" {
		channel = c.UpdateChannel()
	}
	if channel == "off" && opts.Bundle == "" {
		return update.Manifest{}, fmt.Errorf("updates are off (update.channel=off)")
	}

	src := u.resolveSource(c, opts.Bundle)
	if src == nil {
		return update.Manifest{}, errNoSource(c)
	}

	// one apply/rollback/install at a time per host, held until the
	// swap is recorded and the guard launched (or this apply failed).
	unlock, err := takeApplyLock(u.paths)
	if err != nil {
		return update.Manifest{}, err
	}
	defer unlock()
	if st, err := update.LoadState(u.paths.dir()); err != nil {
		return update.Manifest{}, err
	} else if st.Pending != nil {
		return update.Manifest{}, errUpdateInProgress
	}

	// version resolution: an explicit --version wins; otherwise a network source needs
	// FetchLatest to learn which release to fetch.
	reqVersion := opts.Version
	if reqVersion == "" && opts.Bundle == "" {
		ptr, err := update.FetchLatest(ctx, src, u.keys, channel, u.clock())
		if err != nil {
			return update.Manifest{}, err
		}
		reqVersion = ptr.Version
	}

	m, raw, err := update.FetchRelease(ctx, src, u.keys, reqVersion)
	if err != nil {
		return update.Manifest{}, err
	}

	// update.channel=off only refuses the network source (checked above, before src is
	// resolved); an explicit --bundle install must still go through.
	policyChannel := channel
	if channel == "off" && opts.Bundle != "" {
		policyChannel = m.Channel
	}

	st, err := update.LoadState(u.paths.dir())
	if err != nil {
		return update.Manifest{}, err
	}
	floor, hasFloor, err := st.FloorVersion(u.running)
	if err != nil {
		return update.Manifest{}, err
	}
	if err := update.CheckPolicy(m, update.Policy{Channel: policyChannel, Floor: floor, HasFloor: hasFloor, Running: u.running}); err != nil {
		return update.Manifest{}, err
	}
	if st.IsBad(m.Version) && !opts.Force {
		return update.Manifest{}, fmt.Errorf("update: %s failed its health check here before; use --force to try again", m.Version)
	}

	installed := func(name string) bool {
		fi, err := os.Stat(filepath.Join(u.paths.BinDir, name))
		return err == nil && fi.Mode().IsRegular()
	}
	plan, err := planApply(m, raw, u.arch, installed)
	if err != nil {
		return update.Manifest{}, err
	}
	plan.Origin = opts.Origin

	if err := stage(ctx, u.paths, src, plan); err != nil {
		return update.Manifest{}, err
	}

	stagedCore := filepath.Join(u.paths.staging(m.Version), "trinetra-linux-"+u.arch)
	if err := smokeTest(probeExec{u.paths, u.x}, stagedCore, m.Version); err != nil {
		return update.Manifest{}, err
	}

	// the watchdog timer is the safety net for everything after the first rename (killed
	// guard, crash mid-swap, reboot); never swap without it.
	if u.sys != nil {
		if err := ensureWatchdog(u.paths, u.sys); err != nil {
			return update.Manifest{}, fmt.Errorf("update: refusing to swap without the update watchdog: %w", err)
		}
	}

	auditUpdate(u.paths, u.actor, "update.apply", m.Version, "from "+strings.TrimPrefix(u.running.String(), "v"), u.clock())
	if err := swapIn(u.paths, plan, u.clock()); err != nil {
		return update.Manifest{}, err
	}

	if err := u.launchGuard(); err != nil {
		return update.Manifest{}, undoUnguardedSwap(u.paths, err)
	}

	return m, nil
}

// undoUnguardedSwap is apply's path when the health guard could not be launched after a
// successful swap.
func undoUnguardedSwap(p updatePaths, launchErr error) error {
	unlock, ok, err := update.TryLock(p.guardLock())
	if err != nil {
		return errors.Join(fmt.Errorf("update: health guard failed to start: %w", launchErr), err)
	}
	if !ok {
		return fmt.Errorf("update: could not launch the health guard (%v), but a guard from the update watchdog is already confirming or rolling back this update (see trinetra update status)", launchErr)
	}
	defer unlock()
	if rerr := restorePrevious(p); rerr != nil {
		return errors.Join(fmt.Errorf("update: health guard failed to start: %w", launchErr),
			fmt.Errorf("update: restoring the previous build also failed; the update watchdog will confirm or roll back within a minute: %w", rerr))
	}
	if err := setPending(p, nil); err != nil {
		return errors.Join(fmt.Errorf("update: health guard failed to start: %w", launchErr), err)
	}
	return fmt.Errorf("update: health guard failed to start, restored the previous build: %w", launchErr)
}

// rollback restores the previously installed build (kept by the last swapIn under
// paths.previous()), records a Pending{Rollback.
func (u updater) rollback() error {
	unlock, err := takeApplyLock(u.paths)
	if err != nil {
		return err
	}
	defer unlock()
	prevCore := filepath.Join(u.paths.previous(), "trinetra")
	fi, err := os.Stat(prevCore)
	if err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("update: no previous build to roll back to")
	}

	st, err := update.LoadState(u.paths.dir())
	if err != nil {
		return err
	}
	if st.Pending != nil {
		return errUpdateInProgress
	}

	prevVersion := "unknown"
	if out, rerr := runProbe(u.paths, u.x, prevCore, "version", "--json"); rerr == nil {
		var v struct {
			Version string `json:"version"`
		}
		// Normalise a leading "v" here, same as smokeTest and checkGuardHealth (update_guard.go).
		if jerr := json.Unmarshal(out, &v); jerr == nil && v.Version != "" {
			prevVersion = strings.TrimPrefix(v.Version, "v")
		}
	}

	entries, err := os.ReadDir(u.paths.previous())
	if err != nil {
		return err
	}
	var files []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			files = append(files, e.Name())
		}
	}

	// The pinned guard normally exists from the last apply or install; if
	// it does not, pin this binary so the guard has something to run.
	if _, err := os.Stat(u.paths.guardBin()); err != nil {
		if err := writePinnedGuard(u.paths); err != nil {
			return err
		}
	}

	pending := update.Pending{
		Version:  prevVersion,
		From:     strings.TrimPrefix(u.running.String(), "v"),
		Deadline: u.clock().Add(healthDeadline()).Unix(),
		Files:    files,
		Rollback: true,
		Phase:    pendingSwapping,
	}
	if err := setPending(u.paths, &pending); err != nil {
		return err
	}
	auditUpdate(u.paths, u.actor, "update.rollback", prevVersion, "from "+pending.From, u.clock())

	// A failed restore may leave the binaries half-restored, so Pending stays.
	if err := restorePrevious(u.paths); err != nil {
		return fmt.Errorf("update: restoring the previous build failed (%w); the update watchdog will retry within a minute (see trinetra update status)", err)
	}
	pending.Phase = pendingSwapped
	pending.Deadline = u.clock().Add(healthDeadline()).Unix()
	if err := setPending(u.paths, &pending); err != nil {
		return err
	}

	if err := u.launchGuard(); err != nil {
		// The previous build is fully restored on disk; without a guard nothing will restart onto
		// it, so clear Pending (unless the watchdog's guard already took it) and say what to do.
		unlockGuard, ok, lerr := update.TryLock(u.paths.guardLock())
		if lerr == nil && ok {
			defer unlockGuard()
			if cerr := setPending(u.paths, nil); cerr != nil {
				return errors.Join(err, cerr)
			}
		}
		return fmt.Errorf("update: the previous build is restored but the health guard failed to start (%v); restart trinetra to run it: systemctl restart trinetra", err)
	}
	return nil
}

// status reports the host's current self-update posture from persisted state plus the
// compiled-in trust anchors.
func (u updater) status() (updateStatus, error) {
	st, err := update.LoadState(u.paths.dir())
	if err != nil {
		return updateStatus{}, err
	}

	previous := ""
	prevCore := filepath.Join(u.paths.previous(), "trinetra")
	if fi, err := os.Stat(prevCore); err == nil && fi.Mode().IsRegular() && u.x != nil {
		if out, rerr := runProbe(u.paths, u.x, prevCore, "version", "--json"); rerr == nil {
			var v struct {
				Version string `json:"version"`
			}
			if jerr := json.Unmarshal(out, &v); jerr == nil {
				previous = v.Version
			}
		}
	}

	// floorStr is "" when no floor applies (fresh host, nothing persisted, running unknown) --
	// showing "0.0.0" there would misreport the zero Version placeholder as a real.
	floorStr := ""
	if floor, hasFloor, ferr := st.FloorVersion(u.running); ferr != nil {
		floorStr = ferr.Error()
	} else if hasFloor {
		floorStr = floor.String()
	}

	return updateStatus{
		Running:        u.running.String(),
		Floor:          floorStr,
		Available:      st.AvailableOver(u.running),
		Previous:       previous,
		Pending:        st.Pending,
		Last:           st.Last,
		LastCheck:      st.LastCheck,
		LastCheckError: st.LastCheckError,
		KeysLoaded:     keySetLoaded(u.keys),
		Fingerprints:   update.Fingerprints(u.keys),
	}, nil
}

// toUpdateStatusView projects this package's updateStatus (the CLI/socket-agnostic
// `trinetra update status` shape) into core.UpdateStatusView.
func toUpdateStatusView(st updateStatus) core.UpdateStatusView {
	v := core.UpdateStatusView{
		Running:        st.Running,
		Channel:        st.Channel,
		Floor:          st.Floor,
		Available:      st.Available,
		Previous:       st.Previous,
		Source:         st.Source,
		KeysLoaded:     st.KeysLoaded,
		LastCheck:      st.LastCheck,
		LastCheckError: st.LastCheckError,
	}
	if st.Pending != nil {
		v.Pending = &core.UpdatePendingView{
			Version:       st.Pending.Version,
			From:          st.Pending.From,
			Deadline:      st.Pending.Deadline,
			Rollback:      st.Pending.Rollback,
			RestoreFailed: st.Pending.RestoreFailed,
		}
	}
	if st.Last != nil {
		v.Last = &core.UpdateResultView{
			Version: st.Last.Version,
			From:    st.Last.From,
			Outcome: st.Last.Outcome,
			Detail:  st.Last.Detail,
			At:      st.Last.At,
		}
	}
	return v
}

// coreUpdateStatus builds a core.UpdateStatusView for cfg's daemon/CLI process:
// updater.status() plus the Channel/Source cmdUpdateStatus itself always fills in from cfg.
func coreUpdateStatus(c *config.Config) (core.UpdateStatusView, error) {
	st, err := newUpdater(c).status()
	if err != nil {
		return core.UpdateStatusView{}, err
	}
	st.Channel = c.UpdateChannel()
	st.Source = c.UpdateSource()
	return toUpdateStatusView(st), nil
}

// coreUpdateCheck runs `trinetra update check`'s underlying updater.check for cfg, then
// rebuilds the status view via coreUpdateStatus regardless of whether check itself errored.
func coreUpdateCheck(ctx context.Context, c *config.Config) (core.UpdateStatusView, error) {
	_, checkErr := newUpdater(c).check(ctx, c)
	view, statusErr := coreUpdateStatus(c)
	if statusErr != nil {
		return core.UpdateStatusView{}, statusErr
	}
	return view, checkErr
}

// keySetLoaded mirrors update.KeySet.empty() (unexported in that package) using its
// exported fields.
func keySetLoaded(k update.KeySet) bool {
	return len(k.CI) > 0 && len(k.Maint) > 0 && len(k.Pointer) > 0
}

// guardUnitName is the transient unit the guard runs as after an apply/rollback. systemd
// refuses a second unit of the same name while one is active.
const guardUnitName = "trinetra-update-guard"

// guardLaunchCommand is how launchGuard starts the guard: a detached transient unit
// executing the PINNED guard binary.
func guardLaunchCommand(p updatePaths) (name string, args []string) {
	return "systemd-run", []string{"--unit", guardUnitName, "--collect", "--quiet", p.guardBin(), "update", "guard"}
}

// launchGuardUnit is production launchGuard.
func launchGuardUnit(p updatePaths) error {
	if cmd, args, ok := e2eGuardCmd(); ok {
		_, err := osExec{}.Run(cmd, append(args, "e2e-guard", guardUnitName, p.guardBin())...)
		return err
	}
	name, args := guardLaunchCommand(p)
	_, err := osExec{}.Run(name, args...)
	return err
}

// newUpdater builds the production updater: real paths, the compiled-in production keys,
// the real (timeout-bounded) Exec, the running version parsed from the build stamp.
func newUpdater(c *config.Config) updater {
	running := runningVersion()
	return updater{
		paths:       defaultUpdatePaths(),
		keys:        update.ProductionKeys(),
		x:           timeoutExec{smokeTestTimeout},
		now:         time.Now,
		arch:        runtime.GOARCH,
		running:     running,
		launchGuard: func() error { return launchGuardUnit(defaultUpdatePaths()) },
		sys:         osExec{},
		actor:       cliActor(),
		fleetSrc:    currentChildReleaseSource(),
	}
}

// isRoot reports whether the process is running as root (euid 0): apply,
// rollback and guard all write BinDir/StateDir and must refuse otherwise.
func isRoot() bool { return os.Geteuid() == 0 }

// cmdUpdate dispatches `trinetra update status|check|apply|rollback|guard`.
func cmdUpdate(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: update status [--json] | check | apply [--version V] [--bundle DIR] [--channel C] [--force] | rollback | guard")
		return 2
	}
	switch args[0] {
	case "status":
		return cmdUpdateStatus(args[1:])
	case "check":
		return cmdUpdateCheck(args[1:])
	case "apply":
		return cmdUpdateApply(args[1:])
	case "rollback":
		return cmdUpdateRollback(args[1:])
	case "guard":
		return cmdUpdateGuard(args[1:])
	default:
		fmt.Fprintf(stderr, "unknown update subcommand %q\n", args[0])
		return 2
	}
}

func cmdUpdateStatus(args []string) int {
	jsonOut := false
	for _, a := range args {
		if a == "--json" {
			jsonOut = true
		}
	}
	c, err := loadCfg()
	if err != nil {
		c = config.Default()
	}
	st, err := newUpdater(c).status()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	st.Channel = c.UpdateChannel()
	st.Source = c.UpdateSource()

	if jsonOut {
		b, _ := jsonIndent(st)
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	renderUpdateStatus(stdout, st)
	return 0
}

// renderUpdateStatus is `trinetra update status`'s text form.
func renderUpdateStatus(w io.Writer, st updateStatus) {
	fmt.Fprintf(w, "running:    %s\n", st.Running)
	fmt.Fprintf(w, "channel:    %s\n", st.Channel)
	fmt.Fprintf(w, "source:     %s\n", st.Source)
	fmt.Fprintf(w, "floor:      %s\n", st.Floor)
	fmt.Fprintf(w, "available:  %s\n", st.Available)
	if st.LastCheck > 0 {
		fmt.Fprintf(w, "last check: %s\n", time.Unix(st.LastCheck, 0).UTC().Format(time.RFC3339))
	} else {
		fmt.Fprintln(w, "last check: never")
	}
	if st.LastCheckError != "" {
		fmt.Fprintf(w, "check error: %s\n", st.LastCheckError)
	}
	if st.Previous != "" {
		fmt.Fprintf(w, "previous:   %s\n", st.Previous)
	}
	if st.Pending != nil {
		fmt.Fprintf(w, "pending:    %s (from %s, rollback=%v)\n", st.Pending.Version, st.Pending.From, st.Pending.Rollback)
		if st.Pending.RestoreFailed != "" {
			fmt.Fprintf(w, "            restoring the previous build failed, the watchdog is retrying: %s\n", st.Pending.RestoreFailed)
		}
	}
	if st.Last != nil {
		fmt.Fprintf(w, "last:       %s (%s)\n", st.Last.Version, st.Last.Outcome)
	}
	fmt.Fprintf(w, "keys loaded: %v\n", st.KeysLoaded)
}

func cmdUpdateCheck(args []string) int {
	c, err := loadCfg()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	m, err := newUpdater(c).check(context.Background(), c)
	if err != nil {
		if errors.Is(err, update.ErrAlreadyInstalled) {
			fmt.Fprintf(stdout, "up to date: %s\n", m.Version)
			return 0
		}
		if errors.Is(err, errKnownBad) {
			fmt.Fprintf(stdout, "%s is on the channel but failed its health check here before; not offered (apply --version %s --force to retry)\n", m.Version, m.Version)
			return 0
		}
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "update available: %s (channel %s)\n", m.Version, c.UpdateChannel())
	return 0
}

func cmdUpdateApply(args []string) int {
	if !isRoot() {
		fmt.Fprintln(stderr, "must run as root")
		return 1
	}
	fs := flag.NewFlagSet("update apply", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ver := fs.String("version", "", "install this exact version instead of the channel's latest")
	bundle := fs.String("bundle", "", "install from a local release bundle directory instead of the network source")
	channel := fs.String("channel", "", "override update.channel for this apply")
	force := fs.Bool("force", false, "retry a version this host previously marked bad")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	c, err := loadCfg()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	m, err := newUpdater(c).apply(context.Background(), c, applyOptions{Version: *ver, Bundle: *bundle, Channel: *channel, Force: *force})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "staged and installed %s; health guard launched (confirms within %s)\n", m.Version, healthDeadline())
	return 0
}

func cmdUpdateRollback(args []string) int {
	if !isRoot() {
		fmt.Fprintln(stderr, "must run as root")
		return 1
	}
	c, err := loadCfg()
	if err != nil {
		c = config.Default()
	}
	if err := newUpdater(c).rollback(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, "rolled back to the previous build; health guard launched")
	return 0
}

// cmdUpdateGuard ("trinetra update guard") is implemented in update_guard.go: the
// health-gate state machine.

// runningVersion is this build's version; a dev build that does not parse is
// the zero Version.
func runningVersion() update.Version {
	v, _ := update.ParseVersion(version.String())
	return v
}
