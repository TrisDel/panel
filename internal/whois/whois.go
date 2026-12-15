//go:build linux

/* Package whois is how the broker learns who is calling it: by asking the
 * master, which started every daemon allowed to (1.103.0; design/
 * appliances.md, decision 53).
 *
 * The broker used to read /proc/<pid>/exe for the caller's binary.
 * Landlock forbids a confined process to look at another process's exe,
 * so a confined broker could not tell its callers apart -- which is why it
 * was never confined. The master needs no such look: it holds the process
 * of every daemon it started, by pid. It is also a stronger answer. A
 * root module that exec'd another module's binary passed for that module
 * by its exe; to the master it is still the daemon it started.
 *
 * The line is one end of a socketpair the master makes each time it starts
 * the broker, passed to it alone: there is no path anybody else could
 * reach, race or be pointed at. A line {"pid":N} and a line back
 * {"child":"mod-net"}, or {"child":""} for a process the master did not
 * start.
 */
package whois

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"
)

type request struct {
	PID int32 `json:"pid"`
}

type answer struct {
	Child string `json:"child"`
}

/* ServeConn answers on c until it closes. who names the daemon a pid is,
 * if the master started it. At once: a daemon just started that the
 * master has not noted yet is the broker's to ask about again. */
func ServeConn(c *net.UnixConn, who func(pid int32) (string, bool)) {
	defer c.Close()
	sc := bufio.NewScanner(c)
	enc := json.NewEncoder(c)
	for sc.Scan() {
		var q request
		if json.Unmarshal(sc.Bytes(), &q) != nil {
			return
		}
		name := ""
		if q.PID > 0 {
			if n, ok := who(q.PID); ok {
				name = n
			}
		}
		c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if enc.Encode(answer{Child: name}) != nil {
			return
		}
	}
}

// Client is the broker's side of the line.
type Client struct {
	mu   sync.Mutex
	conn *net.UnixConn
	rd   *bufio.Scanner
	dead bool
}

// NewClient asks the master over conn.
func NewClient(conn *net.UnixConn) *Client {
	return &Client{conn: conn, rd: bufio.NewScanner(conn)}
}

// ErrUnreachable is the master not answering.
var ErrUnreachable = errors.New("whois: the master cannot be asked")

/* Who names the daemon a pid is: "api", "mod-net"; "" for a process the
 * master did not start. One question at a time, each answered at once. */
func (c *Client) Who(pid int32) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return "", ErrUnreachable
	}
	c.conn.SetDeadline(time.Now().Add(3 * time.Second))
	b, _ := json.Marshal(request{PID: pid})
	if _, err := c.conn.Write(append(b, '\n')); err == nil && c.rd.Scan() {
		var a answer
		if json.Unmarshal(c.rd.Bytes(), &a) == nil {
			return a.Child, nil
		}
	}
	// The line is gone -- the master with it, in practice. Not made again:
	// only the master could, and it would start a new broker to do it.
	c.dead = true
	c.conn.Close()
	return "", ErrUnreachable
}
