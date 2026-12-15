package installer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"
)

/* This machine put onto a disk from the browser (1.139.0; design/
 * appliances.md, decisions 198-200): `panelctl install <disk> --confirm
 * <disk>`, the console's own command, run here as root, its lines passed
 * on as the job's progress. Nothing of the install is done twice: panelctl
 * lists the disks, refuses the one this machine runs from, checks the name
 * typed, partitions, copies and writes the bootloader, as on the console. */

// MachineRequest is one install onto a disk.
type MachineRequest struct {
	Op      string `json:"op"`      // install
	Disk    string `json:"disk"`    // sda, nvme0n1, mmcblk1
	Confirm string `json:"confirm"` // the disk's name again, as panelctl's prompt takes it
}

// MachineConfig is where panelctl is, and its configuration.
type MachineConfig struct {
	Panelctl string // <sbin_dir>/panelctl
	Conf     string // /etc/panel/panel.conf
}

func (c *MachineConfig) defaults() {
	if c.Panelctl == "" {
		c.Panelctl = "/usr/local/sbin/panelctl"
	}
	if c.Conf == "" {
		c.Conf = "/etc/panel/panel.conf"
	}
}

// A disk's kernel name: letters and digits only, so it can be nothing but a name to panelctl.
var diskNameRE = regexp.MustCompile(`^[a-z][a-z0-9]{1,31}$`)

// Check refuses anything but an install onto a disk named as the kernel names them, confirmed as the same.
func (r MachineRequest) Check() error {
	if r.Op != "install" {
		return fmt.Errorf("the installer does not %q a machine", r.Op)
	}
	if !diskNameRE.MatchString(r.Disk) {
		return errors.New("that is not a disk's name")
	}
	if r.Confirm != r.Disk {
		return errors.New("the disk named to confirm is not the one chosen")
	}
	return nil
}

// Machine runs the install, its lines as progress; the answer is its last lines.
func (l *Local) Machine(ctx context.Context, r MachineRequest, progress func(string)) (string, error) {
	if err := r.Check(); err != nil {
		return err.Error(), err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cfg := l.cfg.Machine
	cmd := exec.CommandContext(ctx, cfg.Panelctl, "-f", cfg.Conf, "install", "/dev/"+r.Disk, "--confirm", r.Confirm)
	gentle(cmd)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	var lines []string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			lines = append(lines, line)
			if progress != nil {
				progress(line)
			}
		}
		io.Copy(io.Discard, pr)
	}()
	err := cmd.Run()
	pw.Close()
	wg.Wait()
	if len(lines) > 12 {
		lines = lines[len(lines)-12:]
	}
	out := strings.Join(lines, "\n")
	if err != nil {
		return out, fmt.Errorf("the install did not finish: %s", lastLineOf(out, err))
	}
	return out, nil
}
