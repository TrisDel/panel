package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"time"

	"panel/internal/modreg"
	"panel/internal/modstate"
	"panel/internal/supervise"
)

// moduleGroup is the part of supervise.Group the watch uses, so a test can
// hold it still.
type moduleGroup interface {
	Has(name string) bool
	Start(c *supervise.Child) error
	Stop(name string, grace time.Duration) error
}

/* moduleWatch starts and stops module daemons to match the state file
 * (1.92.0). See the note where it is started in main.go.
 */
type moduleWatch struct {
	path   string
	mods   []*modreg.Module
	forced map[string]bool
	group  moduleGroup
	child  func(m *modreg.Module) *supervise.Child
	grace  time.Duration
	logger *log.Logger

	last []byte
	// failed remembers a module whose start failed, so it is tried again
	// when the file next changes rather than every second into the log.
	failed map[string]bool
	// warned keeps an unreadable file to one line until it changes.
	warned bool
}

func (w *moduleWatch) run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.tick()
		}
	}
}

// tick reads the file and, when it has changed, reconciles.
func (w *moduleWatch) tick() {
	body, err := os.ReadFile(w.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		if !w.warned {
			w.logger.Printf("WARNING: cannot read the module state: %v", err)
			w.warned = true
		}
		return
	}
	w.warned = false
	if w.last != nil && bytes.Equal(body, w.last) && len(w.failed) == 0 {
		return
	}
	changed := w.last == nil || !bytes.Equal(body, w.last)
	w.last = append([]byte{}, body...)
	if body == nil {
		w.last = []byte{}
	}
	st, err := modstate.Load(w.path)
	if err != nil {
		w.logger.Printf("WARNING: the module state could not be read: %v", err)
		return
	}
	if changed {
		w.failed = map[string]bool{}
	}
	w.reconcile(st)
}

func (w *moduleWatch) reconcile(st modstate.File) {
	for _, m := range w.mods {
		if w.forced[m.ID] {
			continue
		}
		name := "mod-" + m.ID
		want, _ := modstate.Resolve(m.ID, m.Base, false, m.DefaultOff, st)
		have := w.group.Has(name)
		switch {
		case want && !have:
			if w.failed[m.ID] {
				continue
			}
			c := w.child(m)
			if c == nil {
				w.failed[m.ID] = true
				continue
			}
			if err := w.group.Start(c); err != nil {
				/* Not running yet is a race with the group's own start,
				 * not a failure: tried again on the next tick. */
				if !errors.Is(err, supervise.ErrNotRunning) {
					w.logger.Printf("module %s is enabled but could not be started: %v", m.ID, err)
					w.failed[m.ID] = true
				} else {
					w.last = nil
				}
				continue
			}
			w.logger.Printf("module %s enabled: started", m.ID)
		case !want && have:
			if err := w.group.Stop(name, w.grace); err != nil {
				w.logger.Printf("module %s is disabled but could not be stopped: %v", m.ID, err)
				// Tried again on the next tick, not only when the file changes.
				w.last = nil
				continue
			}
			w.logger.Printf("module %s disabled: stopped", m.ID)
		}
	}
}
