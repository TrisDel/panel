// Package conf reads the small "key = value" configuration files used by the
// panel daemons. The format is deliberately close to other OpenBSD daemons:
// one directive per line, '#' starts a comment, no nesting, no includes.
package conf

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

/* The keys read and what they came to, for scripts/smoke.sh (1.145.7):
 * with PANEL_CONF_TRACE naming a file, every Str and MustStr appends
 * "key<TAB>value" to it, and smoke fails if a path a daemon used lies
 * outside its temp tree. Opened once, at the first Load -- before any
 * daemon applies its sandbox, after which it could not be opened. */
var (
	traceOnce sync.Once
	traceMu   sync.Mutex
	traceFile *os.File
)

func openTrace() {
	traceOnce.Do(func() {
		if p := os.Getenv("PANEL_CONF_TRACE"); p != "" {
			traceFile, _ = os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		}
	})
}

func trace(key, value string) {
	if traceFile == nil {
		return
	}
	traceMu.Lock()
	defer traceMu.Unlock()
	fmt.Fprintf(traceFile, "%s\t%s\n", key, value)
}

type Conf struct {
	path string
	kv   map[string]string
}

func Load(path string) (*Conf, error) {
	openTrace()
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	c := &Conf{path: path, kv: map[string]string{}}
	sc := bufio.NewScanner(f)
	for line := 1; sc.Scan(); line++ {
		s := strings.TrimSpace(sc.Text())
		if i := strings.IndexByte(s, '#'); i >= 0 {
			s = strings.TrimSpace(s[:i])
		}
		if s == "" {
			continue
		}
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected \"key = value\"", path, line)
		}
		key := strings.TrimSpace(k)
		if key == "" {
			return nil, fmt.Errorf("%s:%d: empty key", path, line)
		}
		c.kv[key] = strings.Trim(strings.TrimSpace(v), `"`)
	}
	return c, sc.Err()
}

func (c *Conf) Path() string { return c.path }

func (c *Conf) Str(key, def string) string {
	if v, ok := c.kv[key]; ok && v != "" {
		trace(key, v)
		return v
	}
	trace(key, def)
	return def
}

func (c *Conf) MustStr(key string) (string, error) {
	if v, ok := c.kv[key]; ok && v != "" {
		trace(key, v)
		return v, nil
	}
	return "", fmt.Errorf("%s: required directive %q is missing", c.path, key)
}

func (c *Conf) Bool(key string, def bool) bool {
	v, ok := c.kv[key]
	if !ok {
		return def
	}
	switch strings.ToLower(v) {
	case "yes", "true", "on", "1":
		return true
	case "no", "false", "off", "0":
		return false
	}
	return def
}

func (c *Conf) Int(key string, def int) int {
	if v, ok := c.kv[key]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func (c *Conf) Dur(key string, def time.Duration) time.Duration {
	if v, ok := c.kv[key]; ok {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// List splits a comma-separated directive, trimming blanks.
func (c *Conf) List(key string) []string {
	raw := c.Str(key, "")
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
