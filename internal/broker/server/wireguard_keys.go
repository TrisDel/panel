package server

import (
	"encoding/json"
	"os"
	"sync"
	"time"

	"panel/internal/wgconf"
)

/* The tunnel's keys, kept at this end (1.135.2; design/appliances.md,
 * decisions 186-187).
 *
 * No verb hands a page the tunnel's private key or a peer's preshared key:
 * every model is Stripped and every rendered file Redacted on the way out.
 * The model a page sends back (to vpn.conf.render, and through the module's
 * /apply to vpn.conf.commit) has its keys put in again here, from the
 * stored configuration when it is the same tunnel -- matched by its public
 * key -- and otherwise from a key this end has just made (vpn.conf.create)
 * or read (vpn.conf.import), held for ten minutes, by its public key, in
 * memory only. Whatever keys the request carried are dropped: a page
 * cannot choose the tunnel's key.
 *
 * vpn.peer.create's configuration for a new device still carries that
 * device's private key, once: it is the device's, to be given to it. */

const wgKeyHold = 10 * time.Minute

type wgHeld struct {
	priv string
	psk  map[string]string // by peer public key
	at   time.Time
}

type wgKeys struct {
	mgr  *CommitManager
	now  func() time.Time
	mu   sync.Mutex
	held map[string]wgHeld // by the tunnel's public key
}

func newWGKeys(mgr *CommitManager) *wgKeys {
	return &wgKeys{mgr: mgr, now: time.Now, held: map[string]wgHeld{}}
}

func (k *wgKeys) prune() {
	now := k.now()
	for pub, h := range k.held {
		if now.Sub(h.at) > wgKeyHold {
			delete(k.held, pub)
		}
	}
}

// hold keeps a key just made or read, for the commit that follows.
func (k *wgKeys) hold(c wgconf.Config) {
	if c.PublicKey == "" || c.PrivateKey == "" {
		return
	}
	h := wgHeld{priv: c.PrivateKey, psk: map[string]string{}, at: k.now()}
	for _, p := range c.Peers {
		if p.PresharedKey != "" {
			h.psk[p.PublicKey] = p.PresharedKey
		}
	}
	k.mu.Lock()
	k.prune()
	k.held[c.PublicKey] = h
	k.mu.Unlock()
}

/* fill puts this end's keys into a model a caller sent, over whatever it
 * carried; says whether the tunnel's private key was found. */
func (k *wgKeys) fill(c *wgconf.Config) bool {
	var stored wgconf.Config
	err := os.ErrNotExist
	if k.mgr != nil {
		stored, err = loadWGModel(k.mgr)
	}
	same := err == nil && stored.PublicKey != "" && stored.PublicKey == c.PublicKey && stored.PrivateKey != ""
	k.mu.Lock()
	k.prune()
	h, held := k.held[c.PublicKey]
	k.mu.Unlock()

	c.PrivateKey = ""
	psk := map[string]string{}
	switch {
	case same:
		c.PrivateKey = stored.PrivateKey
		for _, p := range stored.Peers {
			if p.PresharedKey != "" {
				psk[p.PublicKey] = p.PresharedKey
			}
		}
	case held && c.PublicKey != "":
		c.PrivateKey = h.priv
		psk = h.psk
	}
	if c.Peers != nil {
		peers := make([]wgconf.Peer, len(c.Peers))
		copy(peers, c.Peers)
		for i := range peers {
			peers[i].PresharedKey = psk[peers[i].PublicKey]
		}
		c.Peers = peers
	}
	return c.PrivateKey != ""
}

/* renderWGRequest is renderWGModel for a model from a caller: its keys
 * this end's, or a problem saying the key is not here. */
func renderWGRequest(raw json.RawMessage, keys *wgKeys) (rendered, wgconf.Config, error) {
	var c wgconf.Config
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &c) != nil {
		return renderWGModel(raw) // its own refusal
	}
	if !keys.fill(&c) {
		return rendered{Problems: []string{"this tunnel's key is not on the panel: " +
			"set the tunnel up, or import its configuration, again"}}, c, nil
	}
	filled, _ := json.Marshal(c)
	return renderWGModel(filled)
}
