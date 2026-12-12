package trinetra

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// pluginStdin is the seam for interactive prompts.
var pluginStdin io.Reader = os.Stdin

var pluginStdinIsTTY = func() bool {
	f, ok := pluginStdin.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

const maxStatusLogs = 10

type pluginPrompt struct {
	in *bufio.Reader
}

func (p *pluginPrompt) line(prompt string) (string, error) {
	fmt.Fprint(stdout, prompt)
	s, err := p.in.ReadString('\n')
	if err != nil && (err != io.EOF || s == "") {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

func (p *pluginPrompt) yes(prompt string) bool {
	s, err := p.line(prompt)
	if err != nil {
		return false
	}
	s = strings.ToLower(s)
	return s == "y" || s == "yes"
}

func pluginActor() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "cli"
}

func permNames(ps []manifest.Permission) string {
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = string(p)
	}
	return strings.Join(s, ", ")
}

// cmdPluginRuntime handles install|enable|disable|remove|update|set|list|status|dev.
func cmdPluginRuntime(sub string, args []string) int {
	useDaemonBindGap()
	var err error
	switch sub {
	case "install":
		err = pluginInstall(args)
	case "enable":
		err = pluginEnable(args)
	case "disable", "remove":
		err = pluginDisableRemove(sub, args)
	case "update":
		err = pluginUpdate(args)
	case "set":
		err = pluginSet(args)
	case "bind":
		err = pluginBind(args)
	case "list":
		err = pluginList()
	case "status":
		err = pluginStatus(args)
	case "info":
		err = pluginInfo(args)
	case "scope":
		err = pluginScope(args)
	case "dev":
		err = pluginDev(args)
	case "lint":
		fmt.Fprintln(stderr, pluginLintMoved)
		return 2
	default:
		fmt.Fprintln(stderr, pluginUsage)
		return 2
	}
	var ue usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ue):
		fmt.Fprintf(stderr, "trinetra plugin %s: %s\nusage: %s\n", sub, ue.msg, ue.usage)
		return 2
	default:
		fmt.Fprintf(stderr, "trinetra plugin %s: %v\n", sub, err)
		return 1
	}
}

const pluginLintMoved = "plugin lint moved to the developer CLI: go install github.com/InfoDiveLabs/trinetra/sdk/cmd/trinetra-plugin@latest, then run trinetra-plugin check"

type usageError struct{ msg, usage string }

func (e usageError) Error() string { return e.msg }

func splitFlags(args []string) (pos []string, flags map[string]string) {
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			pos = append(pos, a)
			continue
		}
		k, v, hasV := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		if !hasV && (k == "sha256" || k == "bin" || k == "catalog" || k == "plugins" || k == "confirm-id" || k == "consent" || slices.Contains(targetKinds, k)) && i+1 < len(args) {
			i++
			v = args[i]
		}
		flags[k] = v
	}
	return pos, flags
}

func pluginInstall(args []string) error {
	pos, flags := splitFlags(args)
	if len(pos) != 1 {
		return usageError{"want exactly one reference", "trinetra plugin install <id[@version] | file | url> [--sha256 HEX]"}
	}
	ref := pos[0]
	isURL := strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "http://")
	if !isURL && (strings.ContainsAny(ref, "/\\") || strings.HasSuffix(ref, ".tar.gz") || strings.HasSuffix(ref, ".tgz")) {
		if abs, err := filepath.Abs(ref); err == nil {
			ref = abs
		}
	}
	var res plugin.InstallResult
	var shown manifest.Manifest
	var shownSHA string
	var notes []string
	err := pluginWithClient(func(m plugin.Manager) error {
		if _, err := targetsFromFlags(flags, nil); err != nil {
			return err
		}
		pin, n, err := installProviders(m, ref, flags)
		if err != nil {
			return err
		}
		notes = n
		res, err = m.Install(plugin.InstallRequest{Ref: ref, Actor: pluginActor(), Via: "cli", ExpectSHA256: pin, TypedID: flags["confirm-id"]})
		if err == nil {
			shown, shownSHA = installedManifest(m, res)
		}
		return err
	})
	if err != nil {
		return err
	}
	verb := "installed"
	if res.Updated {
		verb = "updated"
	} else if res.Pending || len(res.NewPermissions) > 0 {
		verb = "downloaded (update pending consent)"
	}
	fmt.Fprintf(stdout, "%s %s %s (%s)\n", verb, res.ID, res.Version, res.Trust)
	if len(res.Permissions) == 0 {
		fmt.Fprintln(stdout, "permissions: none")
	} else {
		fmt.Fprintln(stdout, "permissions:")
		printConsentLines(shown, res.Permissions)
	}
	printPlacements(shown)
	if plugin.HasConsentDetails(shown) {
		fmt.Fprintf(stdout, "consent digest: %s\n", plugin.ConsentDigest(shown, shown.Permissions, shownSHA))
	}
	if res.Trust != plugin.TrustVerified {
		fmt.Fprintln(stdout, "note: this plugin is UNVERIFIED; enabling it asks for explicit risk acknowledgement.")
	}
	fmt.Fprintf(stdout, "next: trinetra plugin enable %s\n", res.ID)
	for _, n := range notes {
		fmt.Fprintln(stdout, "note: "+manifest.SanitizePrintable(n))
	}
	return nil
}

// installProviders installs the providers a plugin needs ahead of it, after showing the plan and asking once; it returns the sha256 the plugin itself must match and the plan's notes.
func installProviders(m plugin.Manager, ref string, flags map[string]string) (pin string, notes []string, err error) {
	plan, err := m.Plan(ref)
	if err != nil {
		return "", nil, err
	}
	if len(plan.Steps) == 0 {
		return flags["sha256"], plan.Notes, nil
	}
	pin = plan.Steps[len(plan.Steps)-1].SHA256
	if want := flags["sha256"]; want != "" && pin != "" && !strings.EqualFold(want, pin) {
		return "", nil, fmt.Errorf("package sha256 %s does not match the expected %s", pin, want)
	}
	if pin == "" {
		pin = flags["sha256"]
	}
	providers := plan.Steps[:len(plan.Steps)-1]
	for _, s := range providers {
		perms := "nothing"
		if len(s.Permissions) > 0 {
			perms = permNames(s.Permissions)
		}
		verb := "installs"
		if s.Installed {
			verb = "updates"
		}
		fmt.Fprintf(stdout, "also %s: %s %s (provides %s) — asks for: %s\n", verb, manifest.SanitizePrintable(s.Name), manifest.SanitizePrintable(s.Version),
			manifest.SanitizePrintable(strings.Join(s.Provides, ", ")), perms)
		for _, d := range s.Details {
			fmt.Fprintf(stdout, "      %s\n", manifest.SanitizePrintable(d))
		}
		for _, l := range s.Placements {
			fmt.Fprintf(stdout, "      appears in: %s\n", manifest.SanitizePrintable(l))
		}
	}
	if len(providers) > 0 {
		if _, ok := flags["yes"]; !ok {
			in := &pluginPrompt{in: bufio.NewReader(pluginStdin)}
			if !in.yes("Install these first? [y/N] ") {
				return "", nil, errors.New("aborted; nothing installed")
			}
		}
	}
	for _, s := range providers {
		res, err := m.Install(plugin.InstallRequest{Ref: s.ID + "@" + s.Version, Actor: pluginActor(), Via: "cli", RequireVerified: true, ExpectSHA256: s.SHA256})
		if err != nil {
			return "", nil, fmt.Errorf("installing %s: %w", s.ID, err)
		}
		fmt.Fprintf(stdout, "installed %s %s (%s)\nenable it first: trinetra plugin enable %s\n", res.ID, res.Version, res.Trust, res.ID)
	}
	return pin, plan.Notes, nil
}

func pluginEnable(args []string) error {
	pos, flags := splitFlags(args)
	if len(pos) != 1 {
		return usageError{"want a plugin id", "trinetra plugin enable <id> [--accept=perm1,perm2] [--consent <digest>] [--i-understand-the-risk] [--containers a,b ...] [--confirm-id <id>]"}
	}
	id := pos[0]
	in := &pluginPrompt{in: bufio.NewReader(pluginStdin)}
	return pluginWithClient(func(m plugin.Manager) error {
		st, err := m.Get(id)
		if err != nil {
			return err
		}
		mf, sha := st.Manifest, st.PackageSHA256
		perms, ver, trust, pending := st.Manifest.Permissions, st.Version, st.Trust, false
		name, publisher := st.Manifest.Name, st.Manifest.Publisher
		if st.Pending != nil {
			mf, sha = st.Pending.Manifest, st.Pending.PackageSHA256
			perms, ver, trust, pending = st.Pending.Manifest.Permissions, st.Pending.Version, st.Pending.Trust, true
			name, publisher = st.Pending.Manifest.Name, st.Pending.Manifest.Publisher
			printCapabilityChanges(st)
		}
		unverified := trust != plugin.TrustVerified && trust != plugin.TrustFirstParty
		req := plugin.EnableRequest{ID: id, Actor: pluginActor(), Via: "cli", Pending: pending, TypedID: flags["confirm-id"]}
		if req.Targets, err = targetsFromFlags(flags, perms); err != nil {
			return err
		}
		if acc, ok := flags["accept"]; ok {
			if err := checkAccept(acc, perms); err != nil {
				return err
			}
			if unverified {
				if _, ok := flags["i-understand-the-risk"]; !ok {
					return errors.New("unverified plugin: pass --i-understand-the-risk together with --accept")
				}
				req.AcknowledgedRisk = true
			}
			req.Accepted = perms
			req.ConsentDigest = flags["consent"]
			if plugin.HasConsentDetails(mf) && req.ConsentDigest == "" {
				fmt.Fprintf(stdout, "%s %s requests:\n", name, ver)
				printConsentLines(mf, perms)
				printPlacements(mf)
				return fmt.Errorf("this plugin's permissions have a scope or it appears on core screens; review it above and pass --consent %s with --accept", plugin.ConsentDigest(mf, mf.Permissions, sha))
			}
		} else if unverified {
			fmt.Fprintln(stdout, manifest.RiskWarning(name, ver, publisher))
			if s, err := in.line(`Type "yes" to continue: `); err != nil || s != "yes" {
				return errors.New("aborted; nothing granted")
			}
			req.AcknowledgedRisk = true
			for _, l := range plugin.ConsentLines(mf, perms) {
				printConsentDetails(l)
				if !in.yes(fmt.Sprintf("Allow %s (%s)? [y/N] ", manifest.SanitizePrintable(l.Name), manifest.SanitizePrintable(l.Desc))) {
					return errors.New("aborted; nothing granted")
				}
				req.Accepted = append(req.Accepted, manifest.Permission(l.Name))
			}
			if len(plugin.PlacementLabels(mf)) > 0 {
				printPlacements(mf)
				if !in.yes("Allow it to appear there? [y/N] ") {
					return errors.New("aborted; nothing granted")
				}
			}
			if manifest.MaxTier(perms) >= manifest.TierHigh && req.TypedID == "" {
				if req.TypedID, err = in.line("Type the plugin id to confirm: "); err != nil {
					return errors.New("aborted; nothing granted")
				}
			}
		} else {
			fmt.Fprintf(stdout, "%s %s requests:\n", name, ver)
			printConsentLines(mf, perms)
			printPlacements(mf)
			if !in.yes("Grant these permissions? [y/N] ") {
				return errors.New("aborted; nothing granted")
			}
			req.Accepted = perms
		}
		if _, ok := flags["accept"]; !ok {
			req.ConsentDigest = plugin.ConsentDigest(mf, mf.Permissions, sha)
		}
		if err := m.Enable(req); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "enabled %s %s\n", id, ver)
		return nil
	})
}

var targetKinds = []string{"containers", "projects", "units", "processes", "guests", "folders"}

// targetsFromFlags maps each target flag onto every permission in perms that takes that kind; a flag no permission can use is an error.
func targetsFromFlags(flags map[string]string, perms []manifest.Permission) (map[manifest.Permission][]string, error) {
	var out map[manifest.Permission][]string
	if v, ok := flags["confirm-id"]; ok && v == "" {
		return nil, usageError{"--confirm-id needs a value", pluginUsage}
	}
	for _, kind := range targetKinds {
		v, ok := flags[kind]
		if !ok {
			continue
		}
		if v == "" {
			return nil, usageError{"--" + kind + " needs a value", pluginUsage}
		}
		used := false
		for _, p := range perms {
			if manifest.InfoOf(p).Targets != kind {
				continue
			}
			used = true
			if out == nil {
				out = map[manifest.Permission][]string{}
			}
			out[p] = splitList(v)
			if v == "none" {
				out[p] = nil
			}
		}
		if !used {
			return nil, fmt.Errorf("--%s: no requested permission takes %s", kind, kind)
		}
	}
	return out, nil
}

func pluginInfo(args []string) error {
	pos, _ := splitFlags(args)
	if len(pos) != 1 {
		return usageError{"want a plugin id", "trinetra plugin info <id>"}
	}
	return pluginWithClient(func(m plugin.Manager) error {
		st, err := m.Get(pos[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s %s (%s)\n", manifest.SanitizePrintable(st.Manifest.Name), manifest.SanitizePrintable(st.Version), st.Trust)
		for _, l := range plugin.ConsentLines(st.Manifest, st.Manifest.Permissions) {
			fmt.Fprintf(stdout, "  %-9s %s: %s\n", l.Tier, manifest.SanitizePrintable(l.Name), manifest.SanitizePrintable(l.Desc))
		}
		printPlacements(st.Manifest)
		printGrantedScope(st.GrantedScope)
		return nil
	})
}

// printGrantedScope prints the verbs and targets the admin granted for each permission that takes either.
func printGrantedScope(sc manifest.Scope) {
	perms := make([]manifest.Permission, 0, len(sc.Perms))
	for p := range sc.Perms {
		perms = append(perms, p)
	}
	sort.Slice(perms, func(i, j int) bool { return perms[i] < perms[j] })
	for _, p := range perms {
		in, g := manifest.InfoOf(p), sc.Perms[p]
		if len(in.Verbs) == 0 && in.Targets == "" {
			continue
		}
		var parts []string
		if len(in.Verbs) > 0 {
			parts = append(parts, "verbs "+orNone(g.Verbs))
		}
		if in.Targets != "" {
			parts = append(parts, "targets "+orNone(g.Targets))
		}
		fmt.Fprintf(stdout, "  granted %s: %s\n", manifest.SanitizePrintable(string(p)), manifest.SanitizePrintable(strings.Join(parts, "; ")))
	}
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}

func pluginScope(args []string) error {
	pos, flags := splitFlags(args)
	if len(pos) != 1 {
		return usageError{"want a plugin id", "trinetra plugin scope <id> [--containers a,b ...]"}
	}
	return pluginWithClient(func(m plugin.Manager) error {
		st, err := m.Get(pos[0])
		if err != nil {
			return err
		}
		ts, err := targetsFromFlags(flags, st.Granted)
		if err != nil {
			return err
		}
		if ts != nil {
			if err := m.SetTargets(plugin.SetTargetsRequest{ID: pos[0], Targets: ts, Actor: pluginActor(), Via: "cli"}); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "targets updated for %s\n", pos[0])
			return nil
		}
		for _, p := range st.Granted {
			ps := st.GrantedScope.Perms[p]
			fmt.Fprintf(stdout, "%s (%s)\n", p, manifest.InfoOf(p).Tier)
			if vs := slices.DeleteFunc(slices.Clone(ps.Verbs), func(v string) bool { return !slices.Contains(manifest.InfoOf(p).Verbs, v) }); len(vs) > 0 {
				fmt.Fprintf(stdout, "  verbs:   %s\n", manifest.SanitizePrintable(strings.Join(vs, ", ")))
			}
			if manifest.InfoOf(p).Targets != "" {
				t := "nothing"
				if len(ps.Targets) > 0 {
					t = strings.Join(ps.Targets, ", ")
				}
				fmt.Fprintf(stdout, "  targets: %s\n", manifest.SanitizePrintable(t))
			}
		}
		return nil
	})
}

// printCapabilityChanges lists what a pending update changes in the plugin's capabilities, and the consent notes.
func printCapabilityChanges(st plugin.Status) {
	p := st.Pending
	for _, l := range plugin.PlacementLabelsFor(p.Manifest, p.NewPlacements) {
		fmt.Fprintf(stdout, "  adds placement: %s\n", l)
	}
	for _, k := range p.NewRequires {
		fmt.Fprintf(stdout, "  adds requirement: %s\n", manifest.SanitizePrintable(k))
	}
	for _, k := range p.NewProvides {
		fmt.Fprintf(stdout, "  adds provided capability: %s\n", manifest.SanitizePrintable(k))
	}
	for _, k := range p.RemovedProvides {
		line := "  removes provided capability: " + manifest.SanitizePrintable(k)
		if len(p.Affected) > 0 {
			line += " (used by: " + manifest.SanitizePrintable(strings.Join(p.Affected, ", ")) + ")"
		}
		fmt.Fprintln(stdout, line)
	}
	if len(p.Rebind) > 0 {
		fmt.Fprintf(stdout, "  needs a new bind after this update: %s\n", manifest.SanitizePrintable(strings.Join(p.Rebind, ", ")))
	}
	for _, n := range st.ConsentNotes {
		fmt.Fprintf(stdout, "  %s\n", manifest.SanitizePrintable(n))
	}
}

func checkAccept(acc string, perms []manifest.Permission) error {
	var got []manifest.Permission
	for _, p := range strings.Split(acc, ",") {
		if p = strings.TrimSpace(p); p != "" {
			got = append(got, manifest.Permission(p))
		}
	}
	if len(manifest.Missing(got, perms)) > 0 || len(manifest.Missing(perms, got)) > 0 {
		sorted := append([]manifest.Permission(nil), perms...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		return fmt.Errorf("--accept must list exactly the requested permissions: %s", permNames(sorted))
	}
	return nil
}

func pluginDisableRemove(sub string, args []string) error {
	pos, flags := splitFlags(args)
	_, force := flags["force"]
	if len(pos) != 1 || (force && sub != "remove") {
		return usageError{"want a plugin id", "trinetra plugin " + sub + " <id>" + map[string]string{"remove": " [--force]"}[sub]}
	}
	return pluginWithClient(func(m plugin.Manager) error {
		var err error
		switch {
		case sub == "disable":
			if st, gerr := m.Get(pos[0]); gerr == nil {
				for _, ps := range st.Provides {
					if len(ps.Consumers) > 0 {
						fmt.Fprintf(stdout, "warning: %s provides %s to %s; they will wait for it\n", pos[0], ps.Capability, strings.Join(ps.Consumers, ", "))
					}
				}
			}
			err = m.Disable(pos[0], pluginActor(), "cli")
		case force:
			var disabled []string
			disabled, err = m.RemoveForce(pos[0], pluginActor(), "cli")
			if len(disabled) > 0 {
				fmt.Fprintf(stdout, "disabled %s (they depended on %s)\n", strings.Join(disabled, ", "), pos[0])
			}
		default:
			err = m.Remove(pos[0], pluginActor(), "cli")
		}
		if err == nil {
			fmt.Fprintf(stdout, "%s %s\n", map[string]string{"disable": "disabled", "remove": "removed"}[sub], pos[0])
		}
		return err
	})
}

func pluginBind(args []string) error {
	pos, _ := splitFlags(args)
	if len(pos) != 3 {
		return usageError{"want a consumer, a capability and a provider", "trinetra plugin bind <consumer> <capability> <provider>"}
	}
	return pluginWithClient(func(m plugin.Manager) error {
		err := m.Bind(plugin.BindRequest{Consumer: pos[0], Capability: pos[1], Provider: pos[2], Actor: pluginActor(), Via: "cli"})
		if err == nil {
			fmt.Fprintf(stdout, "%s now uses %s for %s\n", pos[0], pos[2], pos[1])
		}
		return err
	})
}

func pluginUpdate(args []string) error {
	pos, flags := splitFlags(args)
	_, all := flags["all"]
	if len(pos) > 1 || (len(pos) == 1 && all) {
		return usageError{"want a plugin id or --all", "trinetra plugin update [<id> | --all]"}
	}
	id := ""
	if len(pos) == 1 {
		id = pos[0]
	}
	var res []plugin.UpdateResult
	err := pluginWithClient(func(m plugin.Manager) error {
		var err error
		res, err = m.Update(plugin.UpdateRequest{ID: id, Actor: pluginActor(), Via: "cli"})
		return err
	})
	if err != nil {
		return err
	}
	if len(res) == 0 {
		fmt.Fprintln(stdout, "everything is up to date")
	}
	failed := false
	for _, r := range res {
		switch {
		case r.Error != "":
			failed = true
			fmt.Fprintf(stdout, "%s: %s\n", r.ID, r.Error)
		case len(r.NeedsConsent) > 0 || len(r.NeedsPlacements) > 0:
			var why []string
			if len(r.NeedsConsent) > 0 {
				why = append(why, "new permissions: "+permNames(r.NeedsConsent))
			}
			if len(r.NeedsPlacements) > 0 {
				why = append(why, "new placements: "+manifest.SanitizePrintable(strings.Join(r.NeedsPlacements, ", ")))
			}
			fmt.Fprintf(stdout, "%s %s -> %s: run: trinetra plugin enable %s (%s)\n", r.ID, r.From, r.To, r.ID, strings.Join(why, "; "))
		case r.Pending:
			fmt.Fprintf(stdout, "%s %s -> %s: pending review; run: trinetra plugin enable %s\n", r.ID, r.From, r.To, r.ID)
		case r.NeedsEnable:
			fmt.Fprintf(stdout, "%s %s -> %s: updated; enable to start: trinetra plugin enable %s\n", r.ID, r.From, r.To, r.ID)
		case r.From == r.To:
			fmt.Fprintf(stdout, "%s %s is up to date\n", r.ID, r.From)
		default:
			fmt.Fprintf(stdout, "%s %s -> %s\n", r.ID, r.From, r.To)
		}
	}
	if failed {
		return errors.New("some updates failed")
	}
	return nil
}

func pluginSet(args []string) error {
	pos, _ := splitFlags(args)
	if len(pos) < 2 {
		return usageError{"want an id and key=value pairs", "trinetra plugin set <id> key=value [key=value ...]  (key=- reads a secret from stdin)"}
	}
	id := pos[0]
	vals := map[string]string{}
	in := bufio.NewReader(pluginStdin)
	for _, kv := range pos[1:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return usageError{fmt.Sprintf("%q is not key=value", kv), "trinetra plugin set <id> key=value [key=value ...]"}
		}
		if v == "-" {
			s, err := readSecretLine(in)
			if err != nil {
				return err
			}
			v = s
		}
		vals[k] = v
	}
	if err := pluginWithClient(func(m plugin.Manager) error {
		return m.SetConfig(plugin.SetConfigRequest{ID: id, Values: vals, Actor: pluginActor(), Via: "cli"})
	}); err != nil {
		return err
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Fprintf(stdout, "updated %s: %s\n", id, strings.Join(keys, ", "))
	return nil
}

func readSecretLine(in *bufio.Reader) (string, error) {
	if f, ok := pluginStdin.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			off := exec.Command("stty", "-echo")
			off.Stdin = f
			if off.Run() == nil {
				defer func() {
					on := exec.Command("stty", "echo")
					on.Stdin = f
					_ = on.Run()
					fmt.Fprintln(stdout)
				}()
			}
		}
	}
	s, err := in.ReadString('\n')
	if err != nil && (err != io.EOF || s == "") {
		return "", fmt.Errorf("reading secret from stdin: %w", err)
	}
	return strings.TrimRight(s, "\r\n"), nil
}

func pluginList() error {
	var l []plugin.Status
	if err := pluginWithClient(func(m plugin.Manager) error {
		var err error
		l, err = m.List()
		return err
	}); err != nil {
		return err
	}
	if len(l) == 0 {
		fmt.Fprintln(stdout, "no plugins installed")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 8, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tVERSION\tTRUST\tSTATE\tUPDATE\tISOLATION")
	for _, s := range l {
		up := s.UpdateAvailable
		if up == "" {
			up = "-"
		}
		iso := s.Isolation
		if iso == "" {
			iso = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Version, s.Trust, s.State, up, iso)
	}
	return tw.Flush()
}

func pluginStatus(args []string) error {
	pos, _ := splitFlags(args)
	if len(pos) != 1 {
		return usageError{"want a plugin id", "trinetra plugin status <id>"}
	}
	var s plugin.Status
	if err := pluginWithClient(func(m plugin.Manager) error {
		var err error
		s, err = m.Get(pos[0])
		return err
	}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s %s (%s)\n", s.Manifest.Name, s.Version, s.Trust)
	fmt.Fprintf(stdout, "state:    %s", s.State)
	if s.Reason != "" {
		fmt.Fprintf(stdout, " (%s)", s.Reason)
	}
	fmt.Fprintln(stdout)
	fmt.Fprintf(stdout, "running:  %v (restarts %d)\n", s.Running, s.Restarts)
	if s.Isolation != "" {
		fmt.Fprintf(stdout, "isolation: %s\n", s.Isolation)
	}
	h := s.Health
	status := h.Status.State
	if status == "" {
		status = "unknown"
	}
	fmt.Fprintf(stdout, "health:   %s", status)
	if h.Status.Message != "" {
		fmt.Fprintf(stdout, " - %s", h.Status.Message)
	}
	fmt.Fprintf(stdout, " (connected %v, %d series, %d rejected)\n", h.Connected, h.SeriesCount, h.SeriesRejected)
	if s.UpdateAvailable != "" {
		fmt.Fprintf(stdout, "update:   %s available\n", s.UpdateAvailable)
	}
	if s.RevokedReason != "" {
		fmt.Fprintf(stdout, "revoked:  %s\n", s.RevokedReason)
	}
	if len(s.Granted) > 0 {
		fmt.Fprintf(stdout, "granted:  %s\n", permNames(s.Granted))
	}
	for _, r := range s.Requires {
		line := fmt.Sprintf("requires: %s: %s", r.Capability, r.State)
		if r.Provider != "" {
			line += " (" + r.Provider
			if r.Unverified {
				line += ", unverified"
			}
			line += ")"
		}
		if r.Optional {
			line += " [optional]"
		}
		fmt.Fprintln(stdout, line)
	}
	for _, p := range s.Provides {
		line := fmt.Sprintf("provides: %s.%d", p.Capability, p.Minor)
		if len(p.Consumers) > 0 {
			line += ", used by " + strings.Join(p.Consumers, ", ")
		}
		fmt.Fprintln(stdout, line)
	}
	if len(s.Consents) > 0 {
		fmt.Fprintln(stdout, "consents:")
		for _, c := range s.Consents {
			fmt.Fprintf(stdout, "  - %s via %s, version %s: %s\n", c.Actor, c.Via, c.Version, permNames(c.Permissions))
		}
	}
	logs := h.RecentLogs
	if len(logs) > maxStatusLogs {
		logs = logs[len(logs)-maxStatusLogs:]
	}
	if len(logs) > 0 {
		fmt.Fprintln(stdout, "recent logs:")
		for _, l := range logs {
			fmt.Fprintf(stdout, "  [%s] %s\n", l.Level, l.Message)
		}
	}
	return nil
}

func pluginDev(args []string) error {
	pos, flags := splitFlags(args)
	if len(pos) != 1 {
		return usageError{"want a plugin directory", "trinetra plugin dev <dir> [--bin PATH]"}
	}
	dir, err := filepath.Abs(pos[0])
	if err != nil {
		return err
	}
	if !pluginStdinIsTTY() {
		return errors.New("dev mode asks for each permission and needs an interactive terminal")
	}
	mb, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return err
	}
	mf, err := manifest.Decode(mb)
	if err != nil {
		return err
	}
	in := &pluginPrompt{in: bufio.NewReader(pluginStdin)}
	printPlacements(mf)
	var accepted []manifest.Permission
	for _, l := range plugin.ConsentLines(mf, mf.Permissions) {
		printConsentDetails(l)
		if !in.yes(fmt.Sprintf("Allow %s (%s)? [y/N] ", manifest.SanitizePrintable(l.Name), manifest.SanitizePrintable(l.Desc))) {
			return errors.New("aborted; nothing granted")
		}
		accepted = append(accepted, manifest.Permission(l.Name))
	}
	return pluginWithClient(func(m plugin.Manager) error {
		sess, err := m.DevAttach(plugin.DevRequest{Dir: dir, Actor: pluginActor(), Accepted: accepted})
		if err != nil {
			return err
		}
		defer func() { _ = m.DevDetach(sess.ID) }()
		fmt.Fprintf(stdout, "DEV MODE: %s is unsigned and NOT sandboxed. Do not use on production hosts.\n", sess.ID)
		bin := flags["bin"]
		if bin == "" {
			bin = filepath.Join(dir, filepath.FromSlash(manifest.BinaryPath(runtime.GOOS, runtime.GOARCH, sess.ID)))
		}
		tmp, err := os.MkdirTemp("", "trinetra-plugin-dev-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		tokenFile := filepath.Join(tmp, "token")
		if err := os.WriteFile(tokenFile, []byte(sess.Token), 0o600); err != nil {
			return err
		}
		dataDir := filepath.Join(tmp, "data")
		if err := os.Mkdir(dataDir, 0o700); err != nil {
			return err
		}
		cmd := exec.Command(bin)
		cmd.Env = append(os.Environ(),
			protocol.EnvPluginID+"="+sess.ID,
			protocol.EnvHostSocket+"="+sess.HostSocket,
			protocol.EnvPluginSocket+"="+sess.PluginSocket,
			protocol.EnvTokenFile+"="+tokenFile,
			protocol.EnvDataDir+"="+dataDir,
			protocol.EnvDev+"=1",
		)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(sigs)
		if err := cmd.Start(); err != nil {
			return err
		}
		exited := make(chan struct{})
		go func() {
			for {
				select {
				case s := <-sigs:
					_ = cmd.Process.Signal(s)
				case <-exited:
					return
				}
			}
		}()
		err = cmd.Wait()
		close(exited)
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			fmt.Fprintf(stdout, "plugin exited: %v\n", ee)
			return nil
		}
		return err
	})
}

// installedManifest is the manifest an install result describes: the pending one for an update awaiting consent.
func installedManifest(m plugin.Manager, res plugin.InstallResult) (manifest.Manifest, string) {
	st, err := m.Get(res.ID)
	if err != nil {
		return manifest.Manifest{}, ""
	}
	if st.Pending != nil && st.Pending.Version == res.Version {
		return st.Pending.Manifest, st.Pending.PackageSHA256
	}
	return st.Manifest, st.PackageSHA256
}

func printConsentLines(mf manifest.Manifest, perms []manifest.Permission) {
	tier, started := "", false
	for _, l := range plugin.ConsentLines(mf, perms) {
		if !started || l.Tier != tier {
			tier, started = l.Tier, true
			if tier != "" {
				fmt.Fprintf(stdout, "  %s:\n", strings.ToUpper(tier[:1])+tier[1:])
			}
		}
		fmt.Fprintf(stdout, "    - %s: %s\n", manifest.SanitizePrintable(l.Name), manifest.SanitizePrintable(l.Desc))
		for _, d := range l.Details {
			fmt.Fprintf(stdout, "        %s\n", manifest.SanitizePrintable(d))
		}
	}
}

// printPlacements lists the core screens mf appears on.
func printPlacements(mf manifest.Manifest) {
	ls := plugin.PlacementLabels(mf)
	if len(ls) == 0 {
		return
	}
	fmt.Fprintln(stdout, "  Appears in:")
	for _, l := range ls {
		fmt.Fprintf(stdout, "    - %s\n", l)
	}
}

func printConsentDetails(l plugin.ConsentLine) {
	for _, d := range l.Details {
		fmt.Fprintf(stdout, "      %s: %s\n", manifest.SanitizePrintable(l.Name), manifest.SanitizePrintable(d))
	}
}

// useDaemonBindGap makes consent text take the bind gap from the isolation line the daemon reports; it never probes this host.
func useDaemonBindGap() {
	plugin.HostBindGap = plugin.BindGapFrom(func() (sts []plugin.Status, err error) {
		err = pluginWithClient(func(m plugin.Manager) (e error) {
			sts, e = m.List()
			return e
		})
		return sts, err
	})
}
