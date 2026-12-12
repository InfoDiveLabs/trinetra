package trinetra

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const pluginPushUsage = "usage: trinetra plugin push <id> (--nodes a,b | --tag T) [--remove] [--accept=perm,perm --i-understand-the-risk] [--containers a,b ...] [--confirm-id <id>] [--yes]"

var pushStdin io.Reader = os.Stdin

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

type pushPrompter struct{ r *bufio.Reader }

func (p pushPrompter) yes(q string) bool {
	fmt.Fprintf(stdout, "%s [y/N] ", q)
	line, _ := p.r.ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes"
}

func cmdPluginPush(args []string) int {
	useDaemonBindGap()
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, pluginPushUsage)
		return 2
	}
	id := args[0]
	fs := flag.NewFlagSet("plugin push", flag.ContinueOnError)
	fs.SetOutput(stderr)
	nodes := fs.String("nodes", "", "comma-separated node names or ids")
	tag := fs.String("tag", "", "push to every node carrying this tag")
	remove := fs.Bool("remove", false, "remove the plugin from the targets instead")
	accept := fs.String("accept", "", "comma-separated permissions to accept (unverified plugins)")
	risk := fs.Bool("i-understand-the-risk", false, "acknowledge the unverified-plugin risk without prompting")
	yes := fs.Bool("yes", false, "install required providers on each node without asking")
	confirmID := fs.String("confirm-id", "", "the plugin id, to confirm an unverified plugin with a high or critical permission")
	kinds := map[string]*string{}
	for _, k := range targetKinds {
		kinds[k] = fs.String(k, "", "comma-separated "+k+" the pushed permissions may act on")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() > 0 || (*nodes == "" && *tag == "") {
		fmt.Fprintln(stderr, pluginPushUsage)
		return 2
	}
	req := plugin.PushRequest{ID: id, Nodes: splitList(*nodes), Tag: *tag, Actor: cliActor(), Via: "cli", Remove: *remove, TypedID: *confirmID}
	flags := map[string]string{}
	fs.Visit(func(f *flag.Flag) {
		if _, ok := kinds[f.Name]; ok {
			flags[f.Name] = f.Value.String()
		}
	})
	targets := describePushTargets(req)
	in := pushPrompter{bufio.NewReader(pushStdin)}

	var result plugin.PushResult
	err := pluginWithClient(func(m plugin.Manager) error {
		if req.Remove {
			if !in.yes(fmt.Sprintf("Remove plugin %s from %s?", id, targets)) {
				return errPushDeclined
			}
		} else {
			st, err := m.Get(id)
			if err != nil {
				return err
			}
			ts, err := targetsFromFlags(flags, st.Manifest.Permissions)
			if err != nil {
				return err
			}
			req.Targets = ts
			if err := confirmPush(in, st, targets, *accept, *risk, &req); err != nil {
				return err
			}
			if err := confirmDeps(in, m, req, *yes, &req.DepsDigest); err != nil {
				return err
			}
		}
		var perr error
		result, perr = m.Push(req)
		return perr
	})
	switch {
	case err == errPushDeclined:
		fmt.Fprintln(stderr, "Cancelled; nothing was pushed.")
		return 1
	case err != nil:
		fmt.Fprintln(stderr, "plugin push:", err)
		return 1
	}
	printPushResult(result)
	return 0
}

var errPushDeclined = fmt.Errorf("declined")

func describePushTargets(req plugin.PushRequest) string {
	var parts []string
	if len(req.Nodes) > 0 {
		parts = append(parts, strings.Join(req.Nodes, ", "))
	}
	if req.Tag != "" {
		parts = append(parts, "every node tagged "+req.Tag)
	}
	return strings.Join(parts, " and ")
}

func confirmPush(in pushPrompter, st plugin.Status, targets, accept string, risk bool, req *plugin.PushRequest) error {
	perms := st.Manifest.Permissions
	if st.Trust != plugin.TrustUnverified {
		fmt.Fprintf(stdout, "Push %s %s to %s.\nIt will run with these permissions on each node:\n", st.Manifest.Name, st.Version, targets)
		printConsentLines(st.Manifest, perms)
		printPlacements(st.Manifest)
		fmt.Fprintln(stdout, "Each node applies its own limits and log roots; a node that refuses shows failed with the reason.")
		if !in.yes("Push this plugin?") {
			return errPushDeclined
		}
		return nil
	}
	fmt.Fprintln(stdout, manifest.RiskWarningOn(st.Manifest.Name, st.Version, st.Manifest.Publisher, "the selected nodes"))
	fmt.Fprintf(stdout, "\nIt will be installed and started on: %s\n\n", targets)
	printPlacements(st.Manifest)
	acceptSet := map[manifest.Permission]bool{}
	for _, p := range splitList(accept) {
		acceptSet[manifest.Permission(p)] = true
	}
	if !risk && !in.yes("I understand this plugin is unverified and want to push it") {
		return errPushDeclined
	}
	req.AcknowledgedRisk = true
	fmt.Fprintln(stdout, "Each node applies its own limits and log roots; a node that refuses shows failed with the reason.")
	for _, l := range plugin.ConsentLines(st.Manifest, perms) {
		p := manifest.Permission(l.Name)
		if acceptSet[p] {
			req.Accepted = append(req.Accepted, p)
			continue
		}
		printConsentDetails(l)
		if !in.yes(fmt.Sprintf("Allow %s (%s) on every target node?", manifest.SanitizePrintable(l.Name), manifest.SanitizePrintable(l.Desc))) {
			return errPushDeclined
		}
		req.Accepted = append(req.Accepted, p)
	}
	if manifest.MaxTier(perms) >= manifest.TierHigh && req.TypedID == "" {
		fmt.Fprint(stdout, "Type the plugin id to confirm: ")
		line, _ := in.r.ReadString('\n')
		req.TypedID = strings.TrimSpace(line)
	}
	return nil
}

// confirmDeps shows the providers a push also installs on each node and records the digest of what the admin confirmed.
func confirmDeps(in pushPrompter, m plugin.Manager, req plugin.PushRequest, yes bool, digest *string) error {
	pv, err := m.Push(plugin.PushRequest{ID: req.ID, Preview: true, Actor: req.Actor, Via: req.Via})
	if err != nil {
		return err
	}
	if len(pv.Deps) == 0 {
		return nil
	}
	for _, d := range pv.Deps {
		perms := "no permissions"
		if len(d.Permissions) > 0 {
			perms = permNames(d.Permissions)
		}
		fmt.Fprintf(stdout, "also installs on each node: %s %s (%s)\n", manifest.SanitizePrintable(d.Name), manifest.SanitizePrintable(d.Version), perms)
		for _, l := range d.Details {
			fmt.Fprintf(stdout, "      %s\n", manifest.SanitizePrintable(l))
		}
	}
	if !yes && !in.yes("Install these providers on each node too?") {
		return errPushDeclined
	}
	*digest = pv.DepsDigest
	return nil
}

func printPushResult(res plugin.PushResult) {
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NODE\tPHASE\tVERSION\tERROR")
	for _, t := range res.Targets {
		name := t.NodeName
		if name == "" {
			name = t.Node
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", name, t.Phase, t.Version, t.Error)
	}
	tw.Flush()
}
