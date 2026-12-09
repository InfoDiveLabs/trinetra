package trinetra

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var builtinChannelTypes = []string{"telegram", "email", "webhook", "slack", "discord", "ntfy", "gotify"}

// daemonTestChannel asks the running daemon to send a test notification; plugin channels are delivered only by the daemon.
var daemonTestChannel = func(name string) error {
	tok, _ := os.ReadFile(controlTokenPath())
	c, err := control.Dial(controlSocketPath(), strings.TrimSpace(string(tok)))
	if err != nil {
		return errors.New("the daemon is not reachable; plugin channels are delivered by the running daemon")
	}
	defer c.Close()
	return c.TestChannel(name)
}

func cmdChannelTypes() int {
	fmt.Fprintln(stdout, "built-in:")
	for _, t := range builtinChannelTypes {
		fmt.Fprintf(stdout, "  %s\n", t)
	}
	var list []plugin.Status
	if err := pluginWithClient(func(m plugin.Manager) (err error) {
		list, err = m.List()
		return err
	}); err != nil {
		fmt.Fprintln(stderr, "plugin channel types are unavailable:", err)
		return 0
	}
	first := true
	for _, st := range list {
		if st.State != plugin.StateEnabled || len(manifest.Missing(st.Granted, []manifest.Permission{manifest.PermAlertsDeliver})) > 0 {
			continue
		}
		for _, ch := range st.Manifest.Contributes.Channels {
			if first {
				fmt.Fprintln(stdout, "plugins:")
				first = false
			}
			fmt.Fprintf(stdout, "  plugin:%s/%s  %s\n", st.ID, ch.Kind, ch.Title)
			for _, f := range ch.Fields {
				var flags []string
				if f.Required {
					flags = append(flags, "required")
				}
				if f.Secret {
					flags = append(flags, "secret")
				}
				fmt.Fprintf(stdout, "      --set %s=...  %s", f.Key, f.Title)
				if len(flags) > 0 {
					fmt.Fprintf(stdout, " (%s)", strings.Join(flags, ", "))
				}
				fmt.Fprintln(stdout)
			}
		}
	}
	return 0
}

const pluginChannelPrefix = "plugin:"

type pluginDeliverer interface {
	Deliver(ctx context.Context, id string, req protocol.DeliverRequest) error
}

// pluginDelivery is the live plugin caller; nil until the plugin host is wired.
var pluginDelivery atomic.Pointer[pluginDeliverer]

// parsePluginChannelType splits "plugin:<id>/<kind>".
func parsePluginChannelType(typ string) (id, kind string, err error) {
	rest, ok := strings.CutPrefix(typ, pluginChannelPrefix)
	if ok {
		id, kind, ok = strings.Cut(rest, "/")
	}
	if !ok || !manifest.IDPattern.MatchString(id) || !manifest.IDPattern.MatchString(kind) {
		return "", "", fmt.Errorf("channel type %q: want plugin:<plugin-id>/<kind>", typ)
	}
	return id, kind, nil
}

// pluginNotifier delivers alerts through a channel kind served by a plugin.
type pluginNotifier struct {
	name     string
	id, kind string
	node     string
	settings map[string]string
}

func newPluginNotifier(cc config.ChannelConfig, c *config.Config) (Notifier, error) {
	id, kind, err := parsePluginChannelType(cc.Type)
	if err != nil {
		return nil, fmt.Errorf("channel %q: %w", cc.Name, err)
	}
	settings := make(map[string]string, len(cc.Settings))
	for k, v := range cc.Settings {
		settings[k] = v
	}
	return &pluginNotifier{name: cc.Name, id: id, kind: kind, node: c.ServerName(), settings: settings}, nil
}

func (n *pluginNotifier) Name() string { return n.name }

func (n *pluginNotifier) Send(ctx context.Context, a Alert) error {
	d := pluginDelivery.Load()
	if d == nil {
		return n.notRunning()
	}
	kind := a.Kind
	if a.Key == "test" {
		kind = "test"
	}
	err := (*d).Deliver(ctx, n.id, protocol.DeliverRequest{Kind: n.kind, Settings: n.settings, Alert: protocol.DeliverAlert{
		Key: a.Key, Title: a.Title, Body: truncateUTF8(a.Body, protocol.MaxDeliverBody), Severity: a.Severity.String(),
		Kind: kind, Source: a.Source, Node: n.node, Time: a.Time,
	}})
	if errors.Is(err, protocol.ErrNotRunning) {
		return n.notRunning()
	}
	return err
}

func (n *pluginNotifier) notRunning() error { return fmt.Errorf("plugin %s is not running", n.id) }

func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
