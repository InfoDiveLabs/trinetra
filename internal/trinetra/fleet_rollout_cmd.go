package trinetra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/core"
)

const fleetRolloutUsage = `usage:
  trinetra fleet rollout status [--json]
  trinetra fleet rollout check                              fetch channel pointers and cache the releases
  trinetra fleet rollout start [--version V] [--channel stable|beta]
  trinetra fleet rollout pause [--reason R] | resume | abort
  trinetra fleet rollout retry <node>                       put a failed node back in line
  trinetra fleet rollout pin <version> | unpin
  trinetra fleet rollout hold <node|tag:x> [--reason R] | release <node|tag:x>
  trinetra fleet rollout settings show [--json]
  trinetra fleet rollout settings set key=value [key=value ...]
      keys: mode (off|manual|auto), batch_size (N or P%), soak, canary_soak, node_timeout (durations),
            max_failures, include_master (true|false), canary_tag, canary_count,
            window ("[mon,tue ]HH:MM-HH:MM[ TZ]" or "off")
  trinetra fleet rollout import <bundle-dir>                cache a signed release bundle`

type rolloutAPIFn func() (core.RolloutAPI, func(), error)

func fleetRolloutCmd(args []string) int {
	return fleetRolloutRun(func() (core.RolloutAPI, func(), error) {
		tok, _ := os.ReadFile(controlTokenPath())
		c, err := control.Dial(controlSocketPath(), strings.TrimSpace(string(tok)))
		if err != nil {
			fmt.Fprintln(stderr, errDaemonDown)
			return nil, nil, errRolloutReported
		}
		ro, ok := c.Fleet().(core.RolloutAPI)
		if !ok {
			c.Close()
			return nil, nil, core.ErrRolloutUnsupported
		}
		return ro, func() { c.Close() }, nil
	}, args)
}

var errRolloutReported = errors.New("already reported")

func fleetRolloutRun(get rolloutAPIFn, args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(stderr, fleetRolloutUsage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	usage := func(msg string) int {
		fmt.Fprintf(stderr, "fleet rollout %s: %s\n%s\n", cmd, msg, fleetRolloutUsage)
		return 2
	}
	var run func(core.RolloutAPI) error
	switch cmd {
	case "status":
		fs := newFlags("fleet rollout status")
		asJSON := fs.Bool("json", false, "print JSON")
		pos, err := parseInterspersed(fs, rest)
		if err != nil || len(pos) > 0 {
			return usage("takes no arguments")
		}
		run = func(api core.RolloutAPI) error {
			v, err := api.Rollouts()
			if err != nil {
				return err
			}
			if *asJSON {
				return printJSON(v)
			}
			printUpdatesView(stdout, v)
			return nil
		}
	case "check":
		if len(rest) > 0 {
			return usage("takes no arguments")
		}
		run = func(api core.RolloutAPI) error {
			v, err := api.CheckReleases(context.Background(), cliActor())
			if err != nil {
				return err
			}
			printChannels(stdout, v)
			return nil
		}
	case "start":
		fs := newFlags("fleet rollout start")
		ver := fs.String("version", "", "version to roll out (default: the newest released)")
		ch := fs.String("channel", "", "stable or beta (default: the channel whose pointer names the version)")
		pos, err := parseInterspersed(fs, rest)
		if err != nil || len(pos) > 0 {
			return usage("takes flags only")
		}
		run = func(api core.RolloutAPI) error {
			r, err := api.StartRollout(core.RolloutSpec{Version: *ver, Channel: *ch}, cliActor())
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Rollout %s created: %s (%s). It starts inside the maintenance window.\n", r.ID, r.Version, r.Channel)
			return nil
		}
	case "pause":
		fs := newFlags("fleet rollout pause")
		reason := fs.String("reason", "", "why")
		pos, err := parseInterspersed(fs, rest)
		if err != nil || len(pos) > 0 {
			return usage("takes --reason only")
		}
		run = func(api core.RolloutAPI) error {
			if err := api.PauseRollout(*reason, cliActor()); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "Rollout paused.")
			return nil
		}
	case "resume", "abort":
		if len(rest) > 0 {
			return usage("takes no arguments")
		}
		run = func(api core.RolloutAPI) error {
			if cmd == "resume" {
				if err := api.ResumeRollout(cliActor()); err != nil {
					return err
				}
				fmt.Fprintln(stdout, "Rollout resumed.")
				return nil
			}
			if err := api.AbortRollout(cliActor()); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "Rollout aborted.")
			return nil
		}
	case "retry":
		if len(rest) != 1 {
			return usage("needs one node")
		}
		run = func(api core.RolloutAPI) error {
			if err := api.RetryRolloutNode(rest[0], cliActor()); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Node %s will be retried.\n", rest[0])
			return nil
		}
	case "pin":
		if len(rest) != 1 {
			return usage("needs one version")
		}
		run = func(api core.RolloutAPI) error {
			if err := api.PinRelease(rest[0], cliActor()); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Rollouts are capped at %s.\n", strings.TrimPrefix(rest[0], "v"))
			return nil
		}
	case "unpin":
		if len(rest) > 0 {
			return usage("takes no arguments")
		}
		run = func(api core.RolloutAPI) error {
			if err := api.PinRelease("", cliActor()); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "Pin removed.")
			return nil
		}
	case "hold":
		fs := newFlags("fleet rollout hold")
		reason := fs.String("reason", "", "why")
		pos, err := parseInterspersed(fs, rest)
		if err != nil || len(pos) != 1 {
			return usage("needs one node or tag:<name>")
		}
		run = func(api core.RolloutAPI) error {
			if err := api.HoldNode(pos[0], *reason, cliActor(), true); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "%s is held from rollouts.\n", pos[0])
			return nil
		}
	case "release":
		if len(rest) != 1 {
			return usage("needs one node or tag:<name>")
		}
		run = func(api core.RolloutAPI) error {
			if err := api.HoldNode(rest[0], "", cliActor(), false); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "%s is released.\n", rest[0])
			return nil
		}
	case "import":
		if len(rest) != 1 {
			return usage("needs one bundle directory")
		}
		run = func(api core.RolloutAPI) error {
			v, err := api.ImportRelease(rest[0], cliActor())
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Imported release %s.\n", v)
			return nil
		}
	case "settings":
		var code int
		if run, code = rolloutSettingsCmd(rest, usage); run == nil {
			return code
		}
	default:
		fmt.Fprintf(stderr, "unknown rollout command %q\n\n%s\n", cmd, fleetRolloutUsage)
		return 2
	}
	api, closeAPI, err := get()
	if err != nil {
		if !errors.Is(err, errRolloutReported) {
			fmt.Fprintln(stderr, "fleet rollout:", rolloutErr(err))
		}
		return 1
	}
	defer closeAPI()
	if err := run(api); err != nil {
		fmt.Fprintln(stderr, "fleet rollout:", rolloutErr(err))
		return 1
	}
	return 0
}

func rolloutErr(err error) string {
	switch {
	case errors.Is(err, core.ErrNotMaster):
		return "this host is not a fleet master; run rollout commands on the master"
	case errors.Is(err, core.ErrRolloutUnsupported):
		return "this daemon does not support fleet rollouts (upgrade trinetra)"
	}
	return err.Error()
}

func printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, string(b))
	return nil
}

func rolloutSettingsCmd(args []string, usage func(string) int) (func(core.RolloutAPI) error, int) {
	if len(args) == 0 {
		return nil, usage("settings needs show or set")
	}
	switch args[0] {
	case "show":
		fs := newFlags("fleet rollout settings show")
		asJSON := fs.Bool("json", false, "print JSON")
		pos, err := parseInterspersed(fs, args[1:])
		if err != nil || len(pos) > 0 {
			return nil, usage("show takes --json only")
		}
		return func(api core.RolloutAPI) error {
			v, err := api.Rollouts()
			if err != nil {
				return err
			}
			if *asJSON {
				return printJSON(v.Settings)
			}
			printSettings(stdout, v.Settings)
			return nil
		}, 0
	case "set":
		kvs := args[1:]
		if len(kvs) == 0 {
			return nil, usage("set needs key=value")
		}
		type edit func(*core.RolloutSettings)
		var edits []edit
		for _, kv := range kvs {
			e, err := parseSettingEdit(kv)
			if err != nil {
				return nil, usage(err.Error())
			}
			edits = append(edits, e)
		}
		return func(api core.RolloutAPI) error {
			v, err := api.Rollouts()
			if err != nil {
				return err
			}
			s := v.Settings
			for _, e := range edits {
				e(&s)
			}
			if err := api.SetRolloutSettings(s, cliActor()); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "Rollout settings saved.")
			return nil
		}, 0
	}
	return nil, usage("settings needs show or set")
}

func parseSettingEdit(kv string) (func(*core.RolloutSettings), error) {
	key, val, ok := strings.Cut(kv, "=")
	if !ok || key == "" {
		return nil, fmt.Errorf("%q is not key=value", kv)
	}
	dur := func(set func(*core.RolloutSettings, int64)) (func(*core.RolloutSettings), error) {
		d, err := time.ParseDuration(val)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a duration (e.g. 10m)", key, val)
		}
		return func(s *core.RolloutSettings) { set(s, int64(d/time.Second)) }, nil
	}
	switch key {
	case "mode":
		return func(s *core.RolloutSettings) { s.Mode = val }, nil
	case "batch_size":
		return func(s *core.RolloutSettings) { s.BatchSize = val }, nil
	case "canary_tag":
		return func(s *core.RolloutSettings) { s.CanaryTag = val }, nil
	case "soak":
		return dur(func(s *core.RolloutSettings, n int64) { s.SoakSec = n })
	case "canary_soak":
		return dur(func(s *core.RolloutSettings, n int64) { s.CanarySoakSec = n })
	case "node_timeout":
		return dur(func(s *core.RolloutSettings, n int64) { s.NodeTimeoutSec = n })
	case "max_failures", "canary_count":
		n, err := strconv.Atoi(val)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a number", key, val)
		}
		if key == "canary_count" {
			return func(s *core.RolloutSettings) { s.CanaryCount = n }, nil
		}
		return func(s *core.RolloutSettings) { s.MaxFailures = n }, nil
	case "include_master":
		b, err := strconv.ParseBool(val)
		if err != nil {
			return nil, fmt.Errorf("include_master: %q is not true or false", val)
		}
		return func(s *core.RolloutSettings) { s.IncludeMaster = b }, nil
	case "window":
		w, err := parseRolloutWindow(val)
		if err != nil {
			return nil, err
		}
		return func(s *core.RolloutSettings) { s.Window = w }, nil
	}
	return nil, fmt.Errorf("unknown setting %q", key)
}

func parseRolloutWindow(v string) (core.RolloutWindow, error) {
	if v == "off" || v == "" {
		return core.RolloutWindow{}, nil
	}
	var w core.RolloutWindow
	haveRange := false
	for _, f := range strings.Fields(v) {
		switch {
		case strings.Contains(f, ":") && strings.Contains(f, "-"):
			from, to, _ := strings.Cut(f, "-")
			w.From, w.To, haveRange = from, to, true
		case strings.Contains(f, "/") || f == "UTC":
			w.TZ = f
		default:
			days, err := parseWeekdays(f)
			if err != nil {
				return w, fmt.Errorf("window %q: want [mon,tue ]HH:MM-HH:MM[ TZ] or off", v)
			}
			w.Weekdays = days
		}
	}
	if !haveRange {
		return w, fmt.Errorf("window %q: want [mon,tue ]HH:MM-HH:MM[ TZ] or off", v)
	}
	return w, nil
}

func fmtWindow(w core.RolloutWindow) string {
	if w.From == "" && w.To == "" && len(w.Weekdays) == 0 {
		return "always open"
	}
	out := w.From + "-" + w.To
	if len(w.Weekdays) > 0 {
		out = formatWeekdays(w.Weekdays) + " " + out
	}
	if w.TZ != "" {
		out += " " + w.TZ
	}
	return out
}

func printSettings(w io.Writer, s core.RolloutSettings) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	row := func(k string, v any) { fmt.Fprintf(tw, "%s\t%v\n", k, v) }
	row("mode", s.Mode)
	row("window", fmtWindow(s.Window))
	row("canary_tag", s.CanaryTag)
	row("canary_count", s.CanaryCount)
	row("batch_size", s.BatchSize)
	row("soak", time.Duration(s.SoakSec)*time.Second)
	row("canary_soak", time.Duration(s.CanarySoakSec)*time.Second)
	row("node_timeout", time.Duration(s.NodeTimeoutSec)*time.Second)
	row("max_failures", s.MaxFailures)
	row("include_master", s.IncludeMaster)
	tw.Flush()
}

func printChannels(w io.Writer, v core.FleetUpdatesView) {
	if len(v.Channels) == 0 {
		fmt.Fprintln(w, "No channel has been checked yet.")
		return
	}
	for _, c := range v.Channels {
		switch {
		case c.Error != "":
			fmt.Fprintf(w, "%-7s check failed: %s\n", c.Channel, c.Error)
		default:
			cached := "not cached"
			if c.Cached {
				cached = "cached"
			}
			fmt.Fprintf(w, "%-7s %s (%s, checked %s)\n", c.Channel, c.Version, cached, ago(c.CheckedAt))
		}
	}
}

func printUpdatesView(w io.Writer, v core.FleetUpdatesView) {
	win := "open"
	if !v.WindowOpen {
		win = "closed"
		if v.NextOpen != 0 {
			win += ", next opens " + time.Unix(v.NextOpen, 0).Format(time.RFC3339)
		}
	}
	fmt.Fprintf(w, "Mode: %s   Window: %s (%s)\n", v.Settings.Mode, win, fmtWindow(v.Settings.Window))
	if v.Pin != "" {
		fmt.Fprintf(w, "Pin: %s\n", v.Pin)
	}
	if v.Error != "" {
		fmt.Fprintf(w, "Engine inert: %s\n", v.Error)
	}
	printChannels(w, v)
	if len(v.Holds) > 0 {
		fmt.Fprintln(w, "Holds:")
		for _, h := range v.Holds {
			fmt.Fprintf(w, "  %s  %s (by %s)\n", h.Target, h.Reason, h.By)
		}
	}
	if a := v.Active; a != nil {
		state := a.Phase
		if a.Paused {
			state += ", paused (" + a.PauseReason + ")"
		}
		fmt.Fprintf(w, "\nActive rollout %s: %s (%s) %s, %d/%d healthy, %d failure(s)\n", a.ID, a.Version, a.Channel, state, a.Healthy, a.Total, a.Failures)
		if a.ResumeBlocked != "" {
			fmt.Fprintf(w, "Resume blocked: %s\n", a.ResumeBlocked)
		}
	} else if v.Available != "" {
		fmt.Fprintf(w, "\nNo active rollout. Available: %s (%s).\n", v.Available, v.AvailableCh)
	} else {
		fmt.Fprintln(w, "\nNo active rollout.")
	}
	if len(v.Nodes) > 0 {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NODE\tRUNNING\tCHANNEL\tARCH\tLINK\tGROUP\tSTATE\tNOTE")
		for _, n := range v.Nodes {
			state, note := n.State, n.Reason
			if state == "" && n.Skip != "" {
				state = "skip"
			}
			if n.Skip != "" {
				if !strings.HasPrefix(note, n.Skip) {
					note = strings.TrimSpace(n.Skip + " " + note)
				}
			}
			if !n.Accept && n.Reported && !n.Self {
				note = strings.TrimSpace("refuses " + note)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", n.Name, dash(n.Running), dash(n.Channel), dash(n.Arch), dash(n.Link), dash(n.Group), dash(state), note)
		}
		tw.Flush()
	}
	if len(v.History) > 0 {
		fmt.Fprintln(w, "\nHistory:")
		for _, h := range v.History {
			fmt.Fprintf(w, "  %s  %s  %s  (%d healthy, %d failed, %d skipped)\n", h.ID, h.Version, h.Outcome, h.Healthy, h.Failed, h.Skipped)
		}
	}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
