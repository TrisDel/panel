package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/podman"
)

/* The Containers module (1.107.0; design/appliances.md, decisions 59-62):
 * Podman, and the containers the panel's modules run in it.
 *
 * Reading goes through Podman's API socket (package podman), which systemd
 * starts: the confined broker never runs podman itself. Starting, stopping
 * and restarting go through each container's own systemd unit -- the
 * panel's containers run as systemd services (decision 60), so systemd is
 * what knows whether one should be running. A container is the panel's
 * when it carries both labels: the module it belongs to, and its unit.
 * Anything else on the machine is listed and left alone.
 *
 * Switching the module on has systemd listen on Podman's socket. Switching
 * it off stops nothing: a module that runs a container requires this one,
 * so it is off first, and its own switch stops its own containers. The
 * packages are not removed while Podman holds any container: removing
 * Podman stops some (review, 1.107.0) and strands the rest. */

// ContainersConfig configures the Containers verbs.
type ContainersConfig struct {
	Socket string // Podman's API socket; "" is podman.DefaultSocket
	/* OnCmds is what switching the module on runs, through systemd-run
	 * once the broker is confined. Default: Podman's socket listening. */
	OnCmds [][]string
	/* Systemctl is the command, with any arguments of its own, that
	 * starts, stops or restarts a unit; replaced in tests. */
	Systemctl []string
	Gate      *ModuleGate
	Logger    *log.Logger
}

// LabelUnit names the systemd unit a panel container runs as.
const LabelUnit = "io.panel.unit"

// unitRE is the only shape a panel container's unit may have.
var unitRE = regexp.MustCompile(`^panel-[a-z0-9][a-z0-9-]{0,62}\.service$`)

// nameRE is Podman's own rule for a container's name.
var nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

type containers struct {
	cfg ContainersConfig
	pm  *podman.Client
}

// RegisterContainersVerbs installs the verbs and the module's hooks.
func RegisterContainersVerbs(reg *Registry, cfg ContainersConfig) {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.OnCmds == nil {
		cfg.OnCmds = [][]string{{"systemctl", "enable", "--now", "podman.socket"}}
	}
	if len(cfg.Systemctl) == 0 {
		cfg.Systemctl = []string{"systemctl"}
	}
	c := &containers{cfg: cfg, pm: podman.New(cfg.Socket)}
	if cfg.Gate != nil {
		cfg.Gate.SetHooks("containers", ModuleHooks{
			Enable:    c.enable,
			CanRemove: c.canRemove,
		})
	}

	reg.Add(&Verb{
		Name: "containers.state", Module: "containers", HighVolume: true,
		Summary: "Podman's version, and every container on the machine with what it is using.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return c.state(ctx), nil
		},
	})

	type actArgs struct {
		Name   string `json:"name"`
		Action string `json:"action"`
	}
	parse := func(raw json.RawMessage) (actArgs, error) {
		var a actArgs
		if err := json.Unmarshal(raw, &a); err != nil || !nameRE.MatchString(a.Name) {
			return a, proto.Errorf(proto.CodeBadArgs, "args must name a container")
		}
		for _, x := range podman.Actions {
			if x == a.Action {
				return a, nil
			}
		}
		return a, proto.Errorf(proto.CodeBadArgs, "action is start, stop or restart")
	}
	reg.Add(&Verb{
		Name: "containers.action", Module: "containers", Mutates: true,
		Summary: "Start, stop or restart one of the panel's containers, through its systemd unit.",
		Validate: func(args json.RawMessage) error {
			_, err := parse(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := parse(args)
			return a.Action + " container " + a.Name
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			/* Only the panel's own, found by name in Podman's own list --
			 * never a name taken on trust -- and acted on through the unit
			 * its label names, which must look like the panel's. */
			list, err := c.pm.List(ctx)
			if err != nil {
				return map[string]any{"ok": false, "problem": problemOf(err)}, nil
			}
			var found *podman.Container
			for i := range list {
				if list[i].Name == a.Name {
					found = &list[i]
				}
			}
			unit := ""
			if found != nil {
				unit = found.Labels[LabelUnit]
			}
			switch {
			case found == nil:
				return map[string]any{"ok": false, "problem": "there is no container called " + a.Name}, nil
			case found.Module == "" || !unitRE.MatchString(unit):
				return map[string]any{"ok": false, "problem": a.Name +
					" was not made by the panel, so the panel leaves it alone"}, nil
			}
			/* --no-block: systemd queues it and answers; the page sees the
			 * container change on its next look. A stop waits for the
			 * application to finish, which can outlast a call (review). */
			argv := outside(append(append([]string{}, c.cfg.Systemctl...), "--no-block", a.Action, unit))
			actx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if out, err := exec.CommandContext(actx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
				return map[string]any{"ok": false, "problem": a.Action + " " + unit + ": " +
					firstLine(string(out), err.Error())}, nil
			}
			c.cfg.Logger.Printf("containers: %s %s (%s), by %s", a.Action, a.Name, unit, req.Actor.User)
			return map[string]any{"ok": true}, nil
		},
	})
}

// problemOf says a Podman failure in a sentence.
func problemOf(err error) string {
	if errors.Is(err, podman.ErrUnreachable) {
		return "Podman's service is not answering; switching Apps off and on again starts it"
	}
	return err.Error()
}

func (c *containers) state(ctx context.Context) map[string]any {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	v, err := c.pm.Version(ctx)
	if err != nil {
		return map[string]any{"unavailable": problemOf(err)}
	}
	list, err := c.pm.List(ctx)
	if err != nil {
		return map[string]any{"podman": v, "unavailable": problemOf(err)}
	}
	/* Figures are extra: a machine whose Podman cannot say them still
	 * lists its containers. */
	statsErr := ""
	if err := c.pm.Stats(ctx, list); err != nil {
		statsErr = problemOf(err)
	}
	out := map[string]any{"podman": v, "containers": list}
	if statsErr != "" {
		out["stats_unavailable"] = statsErr
	}
	return out
}

/* canRemove refuses removing Podman while it holds any container (review,
 * 1.107.0): the package's own scripts stop the ones set to restart, and
 * the rest would run on with nothing to manage them. Nobody's containers
 * are removed by the panel -- only the panel's, with their modules. */
func (c *containers) canRemove() string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	list, err := c.pm.List(ctx)
	if errors.Is(err, podman.ErrUnreachable) {
		return "Podman is not answering, so the panel cannot tell whether removing it would " +
			"take containers with it; switch Containers on so it can look, or remove Podman by hand"
	}
	if err != nil {
		return "the containers could not be listed: " + err.Error()
	}
	if len(list) == 0 {
		return ""
	}
	var names []string
	for _, ct := range list {
		names = append(names, ct.Name)
	}
	return "Podman still holds " + strings.Join(names, ", ") +
		"; remove them first (the panel's go with their modules)"
}

/* enable has systemd listen on Podman's socket. Through systemd-run once
 * the broker is confined: `systemctl enable` of a unit can run tools in the
 * caller (decision 56). The panel's containers are their modules' to start. */
func (c *containers) enable(ctx context.Context) string {
	var problems []string
	for _, cmd := range c.cfg.OnCmds {
		argv := outside(cmd)
		cctx, cancel := context.WithTimeout(ctx, time.Minute)
		out, err := exec.CommandContext(cctx, argv[0], argv[1:]...).CombinedOutput()
		cancel()
		if err != nil {
			problems = append(problems, strings.Join(cmd, " ")+": "+
				strings.TrimSpace(firstLine(string(out), err.Error())))
		}
	}
	return strings.Join(problems, "; ")
}

func firstLine(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
