package nas

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

/* Who is using the shares now (1.167.0; design/appliances.md, decision
 * 288): Samba's own account of its sessions and the shares each has open,
 * from `smbstatus --json` (Samba 4.16 and later; Debian 12 has 4.17).
 * testdata/smbstatus-4.19.json is a real one, from a Samba and smbclient
 * run for it. */

// Session is one person on one machine, and the shares they have open.
type Session struct {
	User    string    `json:"user"`    // the panel account: anna, not nas-anna
	Machine string    `json:"machine"` // the address they came from
	Shares  []string  `json:"shares"`  // by name, sorted; none while only signed in
	Since   time.Time `json:"since"`   // the first share opened; zero with none
}

type smbStatus struct {
	Sessions map[string]struct {
		Username      string `json:"username"`
		RemoteMachine string `json:"remote_machine"`
	} `json:"sessions"`
	Tcons map[string]struct {
		Service     string `json:"service"`
		SessionID   string `json:"session_id"`
		ConnectedAt string `json:"connected_at"`
	} `json:"tcons"`
}

/* ParseSessions reads smbstatus --json: each session as the panel's
 * account, on its machine, with its shares. One person on one machine with
 * two sessions (Windows opens more than one) is one. IPC$, Samba's own
 * plumbing, is not a share. */
func ParseSessions(b []byte) ([]Session, error) {
	var st smbStatus
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("smbstatus: %w", err)
	}
	byKey := map[string]*Session{}
	keyOf := map[string]string{}
	for id, s := range st.Sessions {
		user := strings.TrimPrefix(s.Username, "nas-")
		k := user + "\x00" + s.RemoteMachine
		// The same person on the same machine again is the same row: its shares are added below.
		byKey[k] = &Session{User: user, Machine: s.RemoteMachine, Shares: []string{}}
		keyOf[id] = k
	}
	for _, t := range st.Tcons {
		s := byKey[keyOf[t.SessionID]]
		if s == nil || strings.EqualFold(t.Service, "IPC$") {
			continue
		}
		if !slices.Contains(s.Shares, t.Service) {
			s.Shares = append(s.Shares, t.Service)
		}
		if at, err := time.Parse(time.RFC3339Nano, t.ConnectedAt); err == nil && (s.Since.IsZero() || at.Before(s.Since)) {
			s.Since = at.UTC()
		}
	}
	// By person, then machine: the keys, sorted, are in that order.
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]Session, 0, len(keys))
	for _, k := range keys {
		sort.Strings(byKey[k].Shares)
		out = append(out, *byKey[k])
	}
	return out, nil
}
