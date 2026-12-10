package pluginhost

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const maxDockerErr = 512

var containerInlineDeadline = 8 * time.Second

var containerNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// ContainerAction runs one docker.control verb on a listed container, by the id Docker reports for its canonical name.
func (h *Host) ContainerAction(id string, r protocol.ContainerActionRequest) (protocol.ContainerActionResponse, error) {
	var none protocol.ContainerActionResponse
	if err := h.need(id, protocol.MethodContainerAction, manifest.PermDockerControl); err != nil {
		return none, err
	}
	job := false
	switch r.Verb {
	case "start", "pause", "unpause", "kill":
	case "stop", "restart":
		job = true
	default:
		return none, denied("unknown container verb %s", show(r.Verb))
	}
	timeout := r.TimeoutS
	switch {
	case timeout < 0 || timeout > protocol.MaxStopTimeoutS:
		return none, denied("timeout_s must be 0 to %d", protocol.MaxStopTimeoutS)
	case timeout != 0 && !job:
		return none, denied("timeout_s applies only to stop and restart")
	case timeout == 0:
		timeout = protocol.DefaultStopTimeoutS
	}
	if h.d.Actions == nil || h.d.Jobs == nil || h.d.ContainerResolve == nil || h.d.ContainerExec == nil {
		return none, protocol.ErrUnavailable
	}
	if !containerNameRE.MatchString(r.Name) {
		return none, denied("no container named %s", show(r.Name))
	}
	if err := h.d.Actions.Precheck(Call{Plugin: id, Perm: manifest.PermDockerControl, Verb: r.Verb, Target: r.Name, Ticket: r.Ticket, Kind: KindContainer}); err != nil {
		return none, err
	}
	if !h.listed(r.Name) {
		return none, denied("no container named %s", show(r.Name))
	}
	ctx, cancel := context.WithTimeout(context.Background(), containerInlineDeadline)
	f, canonical, labelled, err := h.d.ContainerResolve(ctx, r.Name)
	err = deadlineErr(ctx, err)
	cancel()
	if err != nil {
		return none, err
	}
	if canonical != r.Name {
		return none, denied("no container named %s", show(r.Name))
	}
	if h.listed(f.ID) {
		return none, denied("%s: another container is named like its id", show(r.Name))
	}
	run, err := h.d.Actions.Begin(Call{Plugin: id, Perm: manifest.PermDockerControl, Verb: r.Verb, Target: canonical, ID: f.ID, Ticket: r.Ticket,
		Kind: KindContainer, Labelled: labelled, Event: protocol.EventContainerAction,
		HostnamePath: f.HostnamePath, HostsPath: f.HostsPath, ResolvConfPath: f.ResolvConfPath, NetworkMode: f.NetworkMode})
	if err != nil {
		return none, err
	}
	if !job {
		return none, run.Do(func() error {
			ctx, cancel := context.WithTimeout(context.Background(), containerInlineDeadline)
			defer cancel()
			_, err := h.d.ContainerExec(ctx, r.Verb, 0, f.ID)
			return deadlineErr(ctx, err)
		})
	}
	jid, err := h.d.Jobs.Start(id, KindContainer, canonical, JobOpts{Timeout: time.Duration(timeout+30) * time.Second, Done: run.End},
		func(ctx context.Context, out io.Writer) (any, error) {
			b, err := h.d.ContainerExec(ctx, r.Verb, timeout, f.ID)
			_, _ = out.Write(b)
			return nil, dockerErr(err)
		})
	if err != nil {
		run.End(err)
		return none, err
	}
	return protocol.ContainerActionResponse{Job: jid}, nil
}

func (h *Host) listed(name string) bool {
	m, err := h.d.Core.Monitoring()
	if err != nil {
		return false
	}
	for _, c := range m.Containers {
		if c.Name == name {
			return true
		}
	}
	return false
}

var errInlineTimeout = errors.New("timed out after 8 s")

func deadlineErr(ctx context.Context, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errInlineTimeout
	}
	return dockerErr(err)
}

func dockerErr(err error) error {
	if err == nil {
		return nil
	}
	msg, _, _ := strings.Cut(err.Error(), "\n")
	if len(msg) > maxDockerErr {
		cut := maxDockerErr
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut]
	}
	return errors.New(msg)
}
