/* Package dnslog keeps dnsmasq's log to today, and reads today out of it
 * (1.158.0; design/appliances.md, decisions 255-258).
 *
 * dnsmasq writes its statistics, its leases and -- when lookups are
 * logged -- a line or three for every lookup into one file. The DNS page
 * counts from it what was asked and what was blocked today. The operator's
 * answers: the log keeps at most 24 hours and at most 200 MB; what was
 * blocked counts from 00:00 and starts again at midnight; when the log had
 * to be cut sooner, the page says "since" then. No history.
 *
 * So the file is today. The broker's Keeper starts it again at midnight,
 * and sooner when it passes MaxBytes, emptying it and writing a first line
 * that says when and why (Marker); logrotate no longer keeps a week of
 * copies (release.sh removes the ones it kept). The DNS module's Day reads the file as it grows
 * and counts. */
package dnslog

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"syscall"
	"time"
)

// MaxBytes is the most the log may hold before it is started again.
const MaxBytes = 200 << 20

// Why a log was started again, as the page says it.
const (
	AtMidnight = "at midnight"
	TooBig     = "it reached 200 MB"
)

const markerWord = " panel: this log was started "

/* Marker is the first line of a log the panel started: dnsmasq's own
 * timestamp shape, then when (RFC 3339, so it reads back without a year
 * or zone to guess) and why. */
func Marker(at time.Time, why string) string {
	return at.Format("Jan _2 15:04:05") + markerWord + at.Format(time.RFC3339) + ", " + why + "\n"
}

// ParseMarker reads a Marker line back.
func ParseMarker(line string) (time.Time, string, bool) {
	i := strings.Index(line, markerWord)
	if i < 0 {
		return time.Time{}, "", false
	}
	rest := strings.TrimSpace(line[i+len(markerWord):])
	when, why, _ := strings.Cut(rest, ", ")
	t, err := time.Parse(time.RFC3339, when)
	if err != nil {
		return time.Time{}, "", false
	}
	return t, why, true
}

// Keeper starts the log again at midnight and when it is too big.
type Keeper struct {
	Path string
	// Max is the size that starts it again; MaxBytes when 0.
	Max int64
	Now func() time.Time
	/* Reopen has dnsmasq write to the new file (SIGUSR2, as logrotate
	 * did). Nil, or dnsmasq not running: nothing to tell. */
	Reopen func() error
	/* Midnight is called at each new day, after the log is started again:
	 * where lookups logged "for today only" are switched off. */
	Midnight func(ctx context.Context)
	/* Empty, when set, empties the log and writes marker first, in place of
	 * doing it here: Unbound's log (1.201.0) is not the broker's to write,
	 * so a command outside its sandbox does it. */
	Empty  func(path, marker string) error
	Logger *log.Logger

	day string // the date the current file is for, "2006-01-02"
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

func (k *Keeper) logf(format string, a ...any) {
	if k.Logger != nil {
		k.Logger.Printf(format, a...)
	}
}

/* Tick looks once: a new day starts the log again (and calls Midnight), a
 * log past Max starts it again. It says why it started the log again, or
 * "". */
func (k *Keeper) Tick(ctx context.Context) string {
	now := k.now()
	today := now.Format("2006-01-02")
	if k.day == "" {
		/* The day the file is for: its marker's, or -- a file from before
		 * the panel kept it -- today's, so a start at noon does not throw
		 * the morning away. */
		k.day = today
		if t, _, ok := markerIn(k.Path); ok {
			k.day = t.In(now.Location()).Format("2006-01-02")
		}
	}
	max := k.Max
	if max <= 0 {
		max = MaxBytes
	}
	switch {
	case today != k.day:
		/* No log, nothing to start again: the machine is not a router, or
		 * dnsmasq has not written yet. It makes its own. */
		why := AtMidnight
		if err := k.start(now, AtMidnight); errors.Is(err, os.ErrNotExist) {
			why = ""
		} else if err != nil {
			k.logf("the DNS log could not be started again at midnight: %v", err)
			return ""
		}
		k.day = today
		if k.Midnight != nil {
			k.Midnight(ctx)
		}
		return why
	case size(k.Path) > max:
		if err := k.start(now, TooBig); err != nil {
			k.logf("the DNS log could not be started again: %v", err)
			return ""
		}
		return TooBig
	}
	return ""
}

/* start empties the log in place and writes the marker first. In place,
 * not a new file renamed over it: the broker may write that one file and
 * not create in /var/log. dnsmasq writes with O_APPEND, so it goes on at
 * the new end (measured: no gap, no zeros); a line it writes between the
 * emptying and the marker comes before the marker, which is why it is
 * looked for in the first few lines. It is told to reopen anyway. */
func (k *Keeper) start(now time.Time, why string) error {
	if k.Empty != nil {
		if _, err := os.Stat(k.Path); err != nil {
			return err
		}
		if err := k.Empty(k.Path, Marker(now, why)); err != nil {
			return err
		}
		if k.Reopen != nil {
			if err := k.Reopen(); err != nil {
				k.logf("the DNS log's writer was not told to reopen it: %v", err)
			}
		}
		k.logf("started the DNS log again, %s", why)
		return nil
	}
	f, err := os.OpenFile(k.Path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		f.Close()
		return err
	}
	if _, err := io.WriteString(f, Marker(now, why)); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if k.Reopen != nil {
		if err := k.Reopen(); err != nil {
			k.logf("dnsmasq was not told to reopen its log: %v", err)
		}
	}
	k.logf("started the DNS log again, %s", why)
	return nil
}

// Run ticks every until ctx ends.
func (k *Keeper) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		k.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func size(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// markerLines is how far into a log its marker is looked for.
const markerLines = 5

// markerIn is the marker in the first lines of the log at path.
func markerIn(path string) (time.Time, string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, "", false
	}
	defer f.Close()
	r := bufio.NewReader(io.LimitReader(f, 64<<10))
	for i := 0; i < markerLines; i++ {
		// At its end the reader gives "": nothing more to find.
		line, _ := r.ReadString('\n')
		if t, why, ok := ParseMarker(line); ok {
			return t, why, true
		}
	}
	return time.Time{}, "", false
}

// ReopenPid signals the process in pidFile to reopen its log: dnsmasq's way.
func ReopenPid(pidFile string) func() error {
	return func() error {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return nil // not running: it opens the new file when it starts
		}
		var pid int
		if _, err := fmt.Sscan(strings.TrimSpace(string(b)), &pid); err != nil || pid <= 1 {
			return fmt.Errorf("%s does not hold a process id", pidFile)
		}
		if err := syscall.Kill(pid, syscall.SIGUSR2); err != nil && err != syscall.ESRCH {
			return err
		}
		return nil
	}
}
