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
		return none, denied("no Compose project named %s", show(r.Project))
	}
	c := Call{Plugin: id, Perm: manifest.PermDockerUpdate, Verb: "update", Target: r.Project, Ticket: r.Ticket, Kind: KindProject,
		Event: protocol.EventContainerAction, HostWide: true}
	if err := h.d.Actions.Precheck(c); err != nil {
		return none, err
	}
	p, err := h.composeProject(r.Project)
	if err != nil {
		h.d.Actions.Refused(c, auditErr(err))
		return none, err
	}
	run, err := h.d.Actions.Begin(c)
	if err != nil {
		return none, err
	}
	jid, err := h.d.Jobs.Start(id, KindProject, p.Name, JobOpts{Timeout: composeJobTimeout, Done: func(err error) { run.End(auditErr(err)) }},
		func(ctx context.Context, out io.Writer) (any, error) {
			for _, step := range []string{"pull", "up"} {
				if err := h.d.ComposeCheck(p); err != nil {
					return nil, checkRefusal(p.Name, err)
				}
				if err := h.composeStep(ctx, p, step, out); err != nil {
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

func (h *Host) composeProject(name string) (ComposeProject, error) {
	if !h.composeListed(name) {
		return ComposeProject{}, denied("no Compose project named %s", name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), containerInlineDeadline)
	p, err := h.d.ComposeProject(ctx, name)
	var marked interface{ ComposeCheckFailed() }
	if !errors.As(err, &marked) {
		err = deadlineErr(ctx, err)
	}
	cancel()
	switch {
	case marked != nil:
		return p, denied("%w", checkRefusal(name, err))
	case err != nil:
		return p, denied("%v", err)
	case p.Name != name:
		return p, denied("no Compose project named %s", name)
	case len(p.Containers) == 0:
		return p, denied("Compose project %s has no containers", name)
	}
	for _, ct := range p.Containers {
		if reason, ok := h.d.Actions.protect(KindContainer, ct.Name, ct.ContainerFacts); !ok {
			return p, denied("%s is protected: container %s: %s", name, show(ct.Name), reason)
		}
	}
	if err := h.d.ComposeCheck(p); err != nil {
		return p, denied("%w", checkRefusal(name, err))
	}
	return p, nil
}

// composeRefusal is all the plugin sees of a failed Compose file check or step, as those name host paths; the audit line and the error report get the error itself.
type composeRefusal struct {
	msg string
	err error
}

func (e *composeRefusal) Error() string { return e.msg }

func checkRefusal(name string, err error) error {
	return &composeRefusal{fmt.Sprintf("project %s does not pass the Compose file check; see the audit log", name), err}
}

func (e *composeRefusal) Unwrap() error { return e.err }

func auditErr(err error) error {
	var r *composeRefusal
	if errors.As(err, &r) {
		return dockerErr(r.err)
	}
	return err
}

func (h *Host) composeListed(name string) bool {
	for _, d := range h.containerDetails() {
		if d.Labels["com.docker.compose.project"] == name {
			return true
		}
	}
	return false
}

func (h *Host) composeStep(ctx context.Context, p ComposeProject, step string, out io.Writer) error {
	d := composeStepTimeout[step]
	sctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	err := h.d.ComposeRun(sctx, p, step, out)
	if err != nil && errors.Is(sctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return fmt.Errorf("docker compose %s timed out after %s", step, d)
	}
	var exit interface{ ComposeExit() int }
	if errors.As(err, &exit) {
		return &composeRefusal{fmt.Sprintf("compose %s failed for project %s (exit %d); see the audit log", step, p.Name, exit.ComposeExit()), err}
	}
	return dockerErr(err)
}
