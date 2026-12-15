package server

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/install"
	"panel/internal/installer"
)

/* This machine put onto a disk from the browser (1.139.0; design/
 * appliances.md, decisions 198-200).
 *
 * Only while it runs the live image: a band on every page says so and
 * offers it. The disks as `panelctl install` lists them, the one it runs
 * from marked and never offered; the disk chosen confirmed by typing its
 * model (its name, when it has none); then panelctl install itself, run
 * by the installer as a job of its own, its lines the job's progress. The
 * restart after is the person's: the stick has to come out first. */

// MachineConfig is where the machine is read: install.Machine, or a test's tree.
type MachineConfig struct {
	Roots     install.Roots
	Installer *Installer
}

const machineModule = "machine" // a job's Module, for the Modules page's job and the install page

var machineDiskRE = regexp.MustCompile(`^[a-z][a-z0-9]{1,31}$`)

// machineWord is what a disk is confirmed with: its model, or its name when it has none.
func machineWord(d install.Disk) string {
	if m := strings.Join(strings.Fields(d.Model), " "); m != "" {
		return m
	}
	return d.Name
}

func machineConfirmed(d install.Disk, typed string) bool {
	return strings.EqualFold(strings.Join(strings.Fields(typed), " "), machineWord(d))
}

func RegisterMachineVerbs(reg *Registry, cfg MachineConfig) {
	if cfg.Roots == (install.Roots{}) {
		cfg.Roots = install.Machine
	}
	reg.Add(&Verb{
		Name: "core.machine.state", Module: "core", CoreOnly: true, HighVolume: true,
		Summary:  "Whether this machine runs the live image, and the disks it could be installed onto.",
		Validate: osNoArgs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			s, err := cfg.Roots.Look()
			if err != nil {
				return map[string]any{"live": s.Live, "problem": "the disks could not be read: " + err.Error()}, nil
			}
			disks := []map[string]any{}
			for _, d := range s.Disks {
				why := ""
				switch {
				case s.Protected != "" && d.Name == s.Protected:
					why = "This machine is running from it."
				case d.ReadOnly:
					why = "It is read-only."
				case d.Bytes < install.MinBytes:
					why = "It is too small: an install needs at least 4GB."
				}
				disks = append(disks, map[string]any{"name": d.Name, "path": d.Path(), "model": d.Model,
					"size": d.Size(), "bytes": d.Bytes, "removable": d.Removable, "partitions": len(d.Partitions),
					"confirm": machineWord(d), "running_from": s.Protected != "" && d.Name == s.Protected, "refused": why})
			}
			out := map[string]any{"live": s.Live, "disks": disks, "marked": s.Marked}
			if cfg.Installer != nil {
				if j := cfg.Installer.Current(); j != nil && j.Module == machineModule {
					out["job"] = j
				}
			}
			return out, nil
		},
	})
	type installArgs struct {
		Disk    string `json:"disk"`
		Confirm string `json:"confirm"`
	}
	parse := func(raw json.RawMessage) (installArgs, error) {
		var a installArgs
		if err := json.Unmarshal(raw, &a); err != nil || !machineDiskRE.MatchString(a.Disk) {
			return a, proto.Errorf(proto.CodeBadArgs, "args must name a disk")
		}
		return a, nil
	}
	reg.Add(&Verb{
		Name: "core.machine.install", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Put this machine, running the live image, onto a disk: everything on the disk is erased.",
		Validate: func(raw json.RawMessage) error {
			_, err := parse(raw)
			return err
		},
		Detail: func(raw json.RawMessage) string {
			a, _ := parse(raw)
			return "installing this machine onto /dev/" + a.Disk
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			refuse := func(p string) (any, error) { return map[string]any{"ok": false, "problem": p}, nil }
			if cfg.Installer == nil {
				return refuse("the installer is not running")
			}
			s, err := cfg.Roots.Look()
			if err != nil {
				return refuse("the disks could not be read: " + err.Error())
			}
			if !s.Live {
				return refuse("this machine is installed already; it runs the live image only from the USB stick")
			}
			if !s.Marked {
				/* The one refusal that matters most is the stick it runs
				 * from. Not found among the disks, it would not be in force:
				 * from the console, panelctl says so and lets an operator who
				 * has looked go on; from a page, no. */
				return refuse("the USB stick this machine runs from could not be told apart from the other disks, " +
					"so nothing is installed from here; use `panelctl install` on its console")
			}
			d, err := install.Choose(s.Disks, a.Disk, s.Protected)
			if err != nil {
				return refuse(err.Error())
			}
			if !machineConfirmed(d, a.Confirm) {
				return refuse("type " + machineWord(d) + " to confirm the disk; nothing was done")
			}
			label := machineWord(d) + " (" + d.Path() + ", " + d.Size() + ")"
			job, problem := cfg.Installer.startJobOf(Job{Module: machineModule, Disk: d.Name, Name: "This machine",
				Action: "install", By: req.Actor.User}, []string{"Installing onto " + label},
				func(r runner) string {
					r.step(0, "running", "")
					jctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
					defer cancel()
					out, err := cfg.Installer.ops.Machine(jctx, installer.MachineRequest{Op: "install", Disk: d.Name, Confirm: d.Name},
						func(line string) { r.detail(0, line) })
					if err != nil {
						r.step(0, "failed", lastLine(out))
						return err.Error()
					}
					r.step(0, "done", lastLine(out))
					return ""
				})
			if problem != "" {
				return refuse(problem)
			}
			return map[string]any{"ok": true, "job": job}, nil
		},
	})
}
