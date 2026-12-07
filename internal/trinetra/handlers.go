package trinetra

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/telegram"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/internal/version"
)

type tgCommand struct {
	name    string
	aliases []string
	usage   string
	desc    string
	maxArgs int
	run     func(v viewCtx, args []string) string
}

const maxHistoryDays = 365

func tgCommands() []tgCommand {
	noArgs := func(f func(v viewCtx) string) func(viewCtx, []string) string {
		return func(v viewCtx, _ []string) string { return f(v) }
	}
	return []tgCommand{
		{name: "report", desc: "full dashboard: system, alerts, disks, availability, network", run: noArgs(viewCtx.report)},
		{name: "status", aliases: []string{"stats"}, desc: "health summary and current readings", run: noArgs(viewCtx.status)},
		{name: "alerts", desc: "active alerts", run: noArgs(viewCtx.alerts)},
		{name: "top", desc: "top processes and containers", run: noArgs(viewCtx.top)},
		{name: "uptime", desc: "host uptime, load and availability", run: noArgs(viewCtx.uptime)},
		{name: "disk", desc: "filesystem usage", run: noArgs(viewCtx.disks)},
		{name: "net", desc: "connectivity and throughput", run: noArgs(viewCtx.network)},
		{name: "docker", desc: "container states", run: noArgs(viewCtx.docker)},
		{name: "services", desc: "failed systemd units", run: noArgs(viewCtx.services)},
		{name: "history", aliases: []string{"down"}, usage: "[days]", desc: "downtime history (default 7)", maxArgs: 1, run: runHistory},
		{name: "mute", usage: "<duration>", desc: "silence alerts, e.g. 30m, 2h, 1d (max 7d)", maxArgs: 1, run: runMute},
		{name: "unmute", aliases: []string{"resume"}, desc: "end the mute early", run: noArgs(runUnmute)},
		{name: "version", desc: "running version and available update", run: func(viewCtx, []string) string { return renderVersionReply(defaultUpdatePaths()) }},
		{name: "help", aliases: []string{"start"}, desc: "this message", run: noArgs(func(viewCtx) string { return helpText() })},
	}
}

func runHistory(v viewCtx, args []string) string {
	days := 7
	if len(args) == 1 {
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 || n > maxHistoryDays {
			return fmt.Sprintf("⚠️ days must be a whole number from 1 to %d\nusage: <code>/history [days]</code>", maxHistoryDays)
		}
		days = n
	}
	return v.history(days)
}

func runMute(v viewCtx, args []string) string {
	const usage = "usage: <code>/mute &lt;duration&gt;</code> e.g. <code>/mute 30m</code>, <code>/mute 2h</code>, <code>/mute 1d</code>"
	if len(args) == 0 {
		return "⚠️ how long?\n" + usage
	}
	d, err := parseMuteDuration(args[0])
	if err != nil {
		return "⚠️ " + esc(err.Error()) + "\n" + usage
	}
	if v.Mute == nil {
		return "⚠️ mute is unavailable"
	}
	until := v.now().Add(d)
	if err := v.Mute.Set(until); err != nil {
		return "⚠️ could not save mute: " + esc(err.Error())
	}
	return fmt.Sprintf("🔕 <b>alerts muted</b> until %s (%s)\nroutes that let critical alerts through quiet hours still deliver them · /unmute to end early", until.Format("15:04 MST"), humanSpan(int64(d.Seconds())))
}

func runUnmute(v viewCtx) string {
	if _, on := v.Mute.Until(v.now()); !on {
		return "🔔 alerts were not muted"
	}
	if err := v.Mute.Clear(); err != nil {
		return "⚠️ could not save: " + esc(err.Error())
	}
	return "🔔 <b>alerts unmuted</b>"
}

// tgCommandMenu is the list registered with Telegram's setMyCommands.
func tgCommandMenu() []telegram.BotCommand {
	var out []telegram.BotCommand
	for _, c := range tgCommands() {
		out = append(out, telegram.BotCommand{Command: c.name, Description: c.desc})
	}
	return out
}

func helpText() string {
	lines := []string{cardHeader("🧭", "trinetra commands")}
	for _, c := range tgCommands() {
		use := "/" + c.name
		if c.usage != "" {
			use += " " + c.usage
		}
		line := "<code>" + esc(use) + "</code> " + esc(c.desc)
		if len(c.aliases) > 0 {
			als := make([]string, len(c.aliases))
			for i, a := range c.aliases {
				als[i] = "/" + a
			}
			line += " <i>(" + strings.Join(als, ", ") + ")</i>"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// handleCommand dispatches an inbound Telegram command to its view.
func handleCommand(text string, v viewCtx) string {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return helpText()
	}
	name := strings.ToLower(strings.TrimPrefix(fields[0], "/"))
	if at := strings.IndexByte(name, '@'); at >= 0 {
		name = name[:at]
	}
	args := fields[1:]
	for _, c := range tgCommands() {
		if c.name != name && !containsStr(c.aliases, name) {
			continue
		}
		if len(args) > c.maxArgs {
			use := "/" + c.name
			if c.usage != "" {
				use += " " + c.usage
			}
			return "⚠️ too many arguments\nusage: <code>" + esc(use) + "</code>"
		}
		return c.run(v, args)
	}
	return "⚠️ unknown command <code>" + esc(truncName(fields[0], 40)) + "</code>\n\n" + helpText()
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// inQuietHours parses "HH-HH" (start-end, may wrap midnight). Empty disables.
func inQuietHours(spec string, now time.Time) bool {
	if spec == "" {
		return false
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return false
	}
	start, err1 := strconv.Atoi(parts[0])
	end, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	h := now.Hour()
	if start <= end {
		return h >= start && h < end
	}
	return h >= start || h < end // wraps midnight
}

// renderVersionReply is Telegram /version: the running version and, when the last check
// found a newer release this host accepts (update.State.Available), "update available: X".
func renderVersionReply(p updatePaths) string {
	out := "🏷 trinetra " + esc(version.String())
	if st, err := update.LoadState(p.dir()); err == nil {
		if avail := st.AvailableOver(runningVersion()); avail != "" {
			out += "\nupdate available: " + esc(avail) + " (sudo trinetra update apply)"
		}
	}
	return out
}
