package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const maxDockerErr = 512

var (
	containerInlineDeadline = 8 * time.Second
	controlJobSlack         = 30 * time.Second
)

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
	if h.d.Actions == nil || h.d.Jobs == nil || h.d.ContainerResolve == nil || h.d.ContainerExec == nil || h.d.ContainerVerify == nil {
		return none, protocol.ErrUnavailable
	}
	if !containerNameRE.MatchString(r.Name) {
		return none, notControllable(r.Name)
	}
	c := Call{Plugin: id, Perm: manifest.PermDockerControl, Verb: r.Verb, Target: r.Name, Ticket: r.Ticket, Kind: KindContainer}
	if err := h.d.Actions.Precheck(c); err != nil {
		return none, err
	}
	if !h.listed(r.Name) {
		err := notControllable(r.Name)
		h.d.Actions.Refused(c, err)
		return none, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), containerInlineDeadline)
	ctx, tr := WithExecTrace(ctx)
	f, canonical, labelled, raw := h.d.ContainerResolve(ctx, r.Name)
	err := deadlineErr(ctx, raw)
	err = h.brokerFail(ctx, c, containerInlineDeadline, raw, err, tr)
	cancel()
	if err != nil {
		h.d.Actions.Refused(c, err)
		return none, err
	}
	if canonical != r.Name {
		err := notControllable(r.Name)
		h.d.Actions.Refused(c, err)
		return none, err
	}
	c.ID, c.Labelled, c.Event = f.ID, labelled, protocol.EventContainerAction
	c.HostnamePath, c.HostsPath, c.ResolvConfPath, c.NetworkMode, c.PidMode = f.HostnamePath, f.HostsPath, f.ResolvConfPath, f.NetworkMode, f.PidMode
	run, err := h.d.Actions.Begin(c)
	if err != nil {
		return none, err
	}
	act := func(ctx context.Context, t int) ([]byte, error) {
		if err := h.d.ContainerVerify(ctx, f.ID, canonical); err != nil {
			return nil, err
		}
		return h.d.ContainerExec(ctx, r.Verb, t, f.ID)
	}
	if !job {
		return none, run.Do(func() error {
			ctx, cancel := context.WithTimeout(context.Background(), containerInlineDeadline)
			defer cancel()
			ctx, tr := WithExecTrace(ctx)
			_, raw := act(ctx, 0)
			err := deadlineErr(ctx, raw)
			err = h.brokerFail(ctx, c, containerInlineDeadline, raw, err, tr)
			return err
		})
	}
	jt := time.Duration(timeout)*time.Second + controlJobSlack
	jid, err := h.d.Jobs.Start(id, KindContainer, canonical, JobOpts{Timeout: jt, Done: run.End},
		func(ctx context.Context, out io.Writer) (any, error) {
			ctx, tr := WithExecTrace(ctx)
			b, raw := act(ctx, timeout)
			_, _ = out.Write(b)
			err := jobErr(ctx, raw, jt)
			err = h.brokerFail(ctx, c, jt, raw, err, tr)
			return nil, err
		})
	if err != nil {
		run.End(err)
		return none, err
	}
	return protocol.ContainerActionResponse{Job: jid}, nil
}

func notControllable(name string) error {
	return targetRefusal(Call{Kind: KindContainer}, name, "")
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

func deadlineErr(ctx context.Context, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("timed out after %s", containerInlineDeadline)
	}
	return dockerErr(err)
}

func jobErr(ctx context.Context, err error, d time.Duration) error {
	if err != nil && errors.Is(context.Cause(ctx), errJobTimeout) {
		return fmt.Errorf("timed out after %s", d)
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
