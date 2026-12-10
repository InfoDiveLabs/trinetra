package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// ComposeProject is what the daemon's own inspect reports about a Compose project: its labels' working directory and files, and its containers.
type ComposeProject struct {
	Name, WorkingDir string
	Files            []string
	Containers       []ProjectContainer
}

// ProjectContainer is one container of a Compose project, with the facts the protected set needs.
type ProjectContainer struct {
	Name string
	ContainerFacts
}

// ComposeProjectRE is the shape of a Compose project name.
var ComposeProjectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

var (
	composeStepTimeout = map[string]time.Duration{"pull": 15 * time.Minute, "up": 5 * time.Minute}
	composeJobTimeout  = 21 * time.Minute
)

// ComposeUpdate starts a job that pulls a granted Compose project's images and recreates it, with the compose files its own labels name.
func (h *Host) ComposeUpdate(id string, r protocol.ComposeUpdateRequest) (protocol.ComposeUpdateResponse, error) {
	var none protocol.ComposeUpdateResponse
	if err := h.need(id, protocol.MethodComposeUpdate, manifest.PermDockerUpdate); err != nil {
		return none, err
	}
	if h.d.Actions == nil || h.d.Jobs == nil || h.d.ComposeProject == nil || h.d.ComposeCheck == nil || h.d.ComposeRun == nil {
		return none, protocol.ErrUnavailable
	}
	if !ComposeProjectRE.MatchString(r.Project) {
		return none, notUpdatable(r.Project)
	}
	c := Call{Plugin: id, Perm: manifest.PermDockerUpdate, Verb: "update", Target: r.Project, Ticket: r.Ticket, Kind: KindProject,
		Event: protocol.EventContainerAction, HostWide: true}
	if err := h.d.Actions.Precheck(c); err != nil {
		return none, err
	}
	p, err := h.composeProject(c)
	if err != nil {
		h.d.Actions.Refused(c, err)
		return none, err
	}
	run, err := h.d.Actions.Begin(c)
	if err != nil {
		return none, err
	}
	jid, err := h.d.Jobs.Start(id, KindProject, p.Name, JobOpts{Timeout: composeJobTimeout, Done: run.End},
		func(ctx context.Context, out io.Writer) (any, error) {
			for _, step := range []string{"pull", "up"} {
				if raw := h.d.ComposeCheck(p); raw != nil {
					err := dockerErr(raw)
					err = h.brokerFail(context.Background(), c, 0, checkFailed{raw}, err, nil)
					return nil, err
				}
				if err := h.composeStep(ctx, c, p, step, out); err != nil {
					return nil, err
				}
			}
			return nil, nil
		})
	if err != nil {
		run.End(err)
		return none, err
	}
	return protocol.ComposeUpdateResponse{Job: jid}, nil
}

func notUpdatable(name string) error {
	return targetRefusal(Call{Kind: KindProject}, name, "")
}

func (h *Host) composeProject(c Call) (ComposeProject, error) {
	name := c.Target
	if !h.composeListed(name) {
		return ComposeProject{}, notUpdatable(name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), containerInlineDeadline)
	ctx, tr := WithExecTrace(ctx)
	p, raw := h.d.ComposeProject(ctx, name)
	err := deadlineErr(ctx, raw)
	err = h.brokerFail(ctx, c, containerInlineDeadline, raw, err, tr)
	cancel()
	switch {
	case err != nil:
		return p, denied("%v", err)
	case p.Name != name:
		return p, notUpdatable(name)
	case len(p.Containers) == 0:
		return p, denied("Compose project %s has no containers", name)
	}
	for _, ct := range p.Containers {
		if reason, ok := h.d.Actions.protect(KindContainer, ct.Name, ct.ContainerFacts); !ok {
			return p, denied("%s is protected: container %s: %s", name, show(ct.Name), reason)
		}
	}
	if raw := h.d.ComposeCheck(p); raw != nil {
		err := dockerErr(raw)
		err = h.brokerFail(context.Background(), c, 0, checkFailed{raw}, err, nil)
		return p, denied("%v", err)
	}
	return p, nil
}

func (h *Host) composeListed(name string) bool {
	for _, d := range h.containerDetails() {
		if d.Labels["com.docker.compose.project"] == name {
			return true
		}
	}
	return false
}

func (h *Host) composeStep(ctx context.Context, c Call, p ComposeProject, step string, out io.Writer) error {
	d := composeStepTimeout[step]
	sctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	sctx, tr := WithExecTrace(sctx)
	raw := h.d.ComposeRun(sctx, p, step, out)
	var err error
	if raw != nil && errors.Is(sctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		err = fmt.Errorf("docker compose %s timed out after %s", step, d)
	} else {
		err = jobErr(ctx, raw, composeJobTimeout)
	}
	err = h.brokerFail(sctx, c, d, raw, err, tr)
	return err
}
