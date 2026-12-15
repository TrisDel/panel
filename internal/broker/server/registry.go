package server

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	"panel/internal/broker/proto"
)

// UnveilPath is filesystem access a verb requires.
//
// A verb declares what it needs and the daemon unveils the union at startup,
// so the cost of adding a verb to the root process is visible in the verb's
// own definition rather than buried in a list somewhere else. unveil settings
// survive execve, so a verb that runs a base utility has to name what that
// utility needs too.
type UnveilPath struct {
	Path  string
	Perms string
}

// Verb is one privileged operation the broker is willing to perform.
//
// Verbs are compiled into panel-brokerd. A module cannot add code to the root
// process; installing a module only makes the broker willing to route existing
// verbs to a caller. Adding a verb is a change to this binary, reviewed and
// packaged as such.
type Verb struct {
	// Name is dotted and namespaced by module, e.g. "smtpd.config.apply".
	Name string
	// Module is the caller identity that owns this verb. Verbs under "core"
	// are callable by any registered tier.
	Module string
	/* AlsoFor names other modules permitted to invoke it.
	 *
	 * Added for one real case: connection sharing is a NAT rule, so the
	 * firewall owns it, but the question "does this appliance share its
	 * uplink" belongs on the Interfaces page -- it is about which
	 * interface faces which way. The net module has to be able to ask.
	 *
	 * Declared on the verb rather than loosened in the check, so the
	 * exception is visible at the point it is granted and every other verb
	 * stays owned by one module. Empty for almost everything.
	 *
	 * This was worth adding rather than working around: all three module
	 * daemons currently run as root, so the broker registers one uid for
	 * all of them and net could already call fw verbs by accident. Relying
	 * on that would have been building on a hole; naming the grant means
	 * the hole can be closed without breaking this.
	 */
	AlsoFor []string
	/* CoreOnly narrows a core verb to the web tier -- the caller
	 * registered as "core" -- instead of every registered tier (1.92.0).
	 * For a verb whose permission check lives in the web tier, so no
	 * module daemon can reach around it. */
	CoreOnly bool
	// Summary appears in the verb inventory and in audit records.
	Summary string
	// Mutates marks verbs that change system state, for audit emphasis and for
	// the interface's privileged-action treatment.
	Mutates bool
	/* Sensitive says the arguments carry a secret -- a password, a
	 * passphrase -- so the audit record gets no args_sha256 (1.93.0). An
	 * unsalted hash of a short secret is the secret, to a dictionary. The
	 * record says the arguments were withheld instead. */
	Sensitive bool
	// HighVolume opts a verb into audit summarisation.
	//
	// A verb behind a live chart is called every few seconds, and recording
	// each call would write tens of thousands of rows a day and bury the
	// handful that matter. Successful calls to such a verb are counted and
	// flushed periodically instead. Failures and refusals are always recorded
	// in full, and so is every call to every other verb: this is opt-in, so
	// the safe behaviour is what you get by saying nothing.
	//
	// It is deliberately not the same question as Mutates. core.ping changes
	// nothing and is still a deliberate action worth a line of its own.
	HighVolume bool
	// Needs declares the filesystem access this verb requires.
	Needs []UnveilPath
	// Validate rejects malformed arguments before Run is reached. It runs in
	// the root process, so it must not trust anything the caller sent.
	Validate func(args json.RawMessage) error
	// Run performs the operation.
	Run func(ctx context.Context, req proto.Request) (any, error)
	/* Detail supplies the audit record's detail for a SUCCESSFUL call.
	 *
	 * Until 1.56.0 a successful record carried an empty detail always, so
	 * every successful commit of every subject looked identical in the
	 * audit trail: the verb, the actor, and a hash of arguments nobody can
	 * reverse. `ArgsHash` is deliberate -- the trail records that a
	 * ruleset was committed and not the ruleset, and that discipline
	 * stays -- but it left no room for a change to say what it WAS, which
	 * is the question somebody reading the trail actually has.
	 *
	 * Reordering is what forced this. A move can be the change that
	 * locked somebody out, and "fw.ruleset.commit by alice" is a record
	 * that the ruleset is different and no record of how.
	 *
	 * Optional, and only consulted on success -- a failure already
	 * records its error. It runs in the root process on caller-supplied
	 * arguments, so it must not trust them: anything it returns is
	 * written to a log a wider audience can read, which is the whole
	 * subject of scripts/log-discipline-check.py. Return a DESCRIPTION,
	 * never the content being operated on, and bound its length.
	 */
	Detail func(args json.RawMessage) string
}

// Registry is the broker's allowlist. Anything not in here does not exist.
type Registry struct {
	mu    sync.RWMutex
	verbs map[string]*Verb
}

func NewRegistry() *Registry { return &Registry{verbs: map[string]*Verb{}} }

// Add installs a verb. It panics on a bad definition because registration
// happens at process start, before the socket is listening: a malformed verb
// table must stop the daemon, not be discovered at request time.
func (r *Registry) Add(v *Verb) {
	if v.Name == "" || v.Module == "" || v.Run == nil {
		panic("broker: verb needs a name, a module and a Run function")
	}
	if !strings.HasPrefix(v.Name, v.Module+".") {
		panic(fmt.Sprintf("broker: verb %q must be namespaced under module %q", v.Name, v.Module))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.verbs[v.Name]; dup {
		panic("broker: duplicate verb " + v.Name)
	}
	r.verbs[v.Name] = v
}

func (r *Registry) Lookup(name string) (*Verb, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.verbs[name]
	return v, ok
}

// VerbInfo is the inventory shape returned by core.verbs.
type VerbInfo struct {
	Name    string `json:"name"`
	Module  string `json:"module"`
	Summary string `json:"summary"`
	Mutates bool   `json:"mutates"`
}

// Unveils returns the union of every registered verb's declared needs.
func (r *Registry) Unveils() []UnveilPath {
	r.mu.RLock()
	defer r.mu.RUnlock()

	seen := map[string]string{}
	for _, v := range r.verbs {
		for _, u := range v.Needs {
			// If two verbs want the same path with different permissions,
			// take the union of the letters rather than the last one seen.
			cur := seen[u.Path]
			for _, c := range u.Perms {
				if !strings.ContainsRune(cur, c) {
					cur += string(c)
				}
			}
			seen[u.Path] = cur
		}
	}
	out := make([]UnveilPath, 0, len(seen))
	for p, perms := range seen {
		out = append(out, UnveilPath{Path: p, Perms: perms})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func (r *Registry) List() []VerbInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]VerbInfo, 0, len(r.verbs))
	for _, v := range r.verbs {
		out = append(out, VerbInfo{Name: v.Name, Module: v.Module, Summary: v.Summary, Mutates: v.Mutates})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
