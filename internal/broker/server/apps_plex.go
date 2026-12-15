package server

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
)

/* Plex's add-on (1.128.0; the operator's answers of 4 October): a Plex
 * server belongs to a Plex account. It is linked to the operator's here,
 * with a claim code from plex.tv/claim (valid four minutes), sent to Plex
 * itself on 127.0.0.1 -- which a server not yet claimed takes from the
 * machine it runs on -- while its ports are still shut, so nobody on the
 * network can claim it first. The panel keeps that it was claimed, by
 * whom and when; never a token. */

// plexRecord is what the panel keeps of Plex: plex.json.
type plexRecord struct {
	Claimed bool      `json:"claimed"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at,omitzero"`
}

type plexAddon struct {
	m   *appsModule
	app apps.App
	mu  sync.Mutex
}

func newPlexAddon(m *appsModule) *plexAddon {
	a, _ := apps.Get("plex")
	return &plexAddon{m: m, app: a}
}

func (p *plexAddon) path() string { return filepath.Join(p.m.cfg.StateDir, "plex.json") }

func (p *plexAddon) load() plexRecord {
	var r plexRecord
	if b, err := os.ReadFile(p.path()); err == nil {
		json.Unmarshal(b, &r)
	}
	return r
}

func (p *plexAddon) save(r plexRecord) error {
	b, _ := json.MarshalIndent(r, "", "  ")
	return installFile(p.path(), b, 0o600)
}

// plexClaimRE is a claim code as plex.tv/claim gives it.
var plexClaimRE = regexp.MustCompile(`^claim-[A-Za-z0-9_-]{8,64}$`)

// plexIdentity is Plex's /identity: no token needed.
type plexIdentity struct {
	Claimed string `xml:"claimed,attr"`
	Version string `xml:"version,attr"`
	Machine string `xml:"machineIdentifier,attr"`
}

func (p *plexAddon) identity(ctx context.Context) (plexIdentity, error) {
	var id plexIdentity
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.m.url(p.app)+"/identity", nil)
	if err != nil {
		return id, err
	}
	req.Header.Set("Accept", "application/xml")
	resp, err := p.m.http.Do(req)
	if err != nil {
		return id, errors.New("Plex is not answering; it may still be starting")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return id, fmt.Errorf("Plex answered %d", resp.StatusCode)
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err := xml.Unmarshal(b, &id); err != nil {
		return id, errors.New("Plex's answer could not be read")
	}
	return id, nil
}

func plexClaimed(id plexIdentity) bool { return id.Claimed == "1" || id.Claimed == "true" }

func (p *plexAddon) register(reg *Registry, needs []UnveilPath) {
	type claimArgs struct {
		Code string `json:"code"`
	}
	parse := func(raw json.RawMessage) (claimArgs, error) {
		var a claimArgs
		if err := json.Unmarshal(raw, &a); err != nil || !plexClaimRE.MatchString(a.Code) {
			return a, proto.Errorf(proto.CodeBadArgs, "args must be a claim code from plex.tv/claim (claim-...)")
		}
		return a, nil
	}
	reg.Add(&Verb{
		Name: "apps.plex.claim", Module: apps.Module, Mutates: true, Sensitive: true, Needs: needs,
		Summary: "Link Plex to a Plex account with a claim code from plex.tv/claim, sent to Plex on this machine; then its ports open.",
		Validate: func(args json.RawMessage) error {
			_, err := parse(args)
			return err
		},
		Detail: func(json.RawMessage) string { return "linked Plex to a Plex account" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			return p.claim(ctx, a.Code, req.Actor), nil
		},
	})
}

func (p *plexAddon) claim(ctx context.Context, code string, actor proto.Actor) map[string]any {
	if _, set := p.m.installed(p.app); !set {
		return map[string]any{"ok": false, "problem": "Plex is not installed"}
	}
	if problem := p.m.listener(p.app, p.app.WebPort()); problem != "" {
		return map[string]any{"ok": false, "problem": problem}
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	id, err := p.identity(cctx)
	if err != nil {
		return map[string]any{"ok": false, "problem": err.Error()}
	}
	if !plexClaimed(id) {
		req, err := http.NewRequestWithContext(cctx, http.MethodPost,
			p.m.url(p.app)+"/myplex/claim?token="+url.QueryEscape(code), nil)
		if err != nil {
			return map[string]any{"ok": false, "problem": err.Error()}
		}
		resp, err := (&http.Client{Timeout: 25 * time.Second}).Do(req)
		if err != nil {
			return map[string]any{"ok": false, "problem": "Plex did not answer the claim: " + err.Error()}
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			return map[string]any{"ok": false, "problem": fmt.Sprintf("Plex refused the code (%d): it may be used "+
				"already, or older than four minutes. Get a new one at plex.tv/claim and try again", resp.StatusCode)}
		}
		if id, err = p.identity(cctx); err != nil || !plexClaimed(id) {
			return map[string]any{"ok": false, "problem": "Plex took the code and still says it is not claimed; " +
				"its log says why: journalctl -u " + p.app.Unit()}
		}
	}
	p.mu.Lock()
	err = p.save(plexRecord{Claimed: true, By: actor.User, At: time.Now().UTC()})
	p.mu.Unlock()
	if err != nil {
		return map[string]any{"ok": false, "problem": "Plex is claimed, and it could not be recorded: " + err.Error()}
	}
	p.m.cfg.Logger.Printf("apps: Plex is linked to a Plex account, by %s; its ports open to the local networks", actor.User)
	if p.m.cfg.Gate != nil {
		p.m.cfg.Gate.Changed(ctx, "Plex linked to a Plex account, so its ports open", actor.User)
	}
	return map[string]any{"ok": true}
}

func (p *plexAddon) ready() bool { return p.load().Claimed }

/* info is what the Apps page shows: claimed, as Plex says it -- one claimed
 * some other way is recorded, and its ports open; one recorded and no
 * longer claimed is said so (unclaimed). */
func (p *plexAddon) info(ctx context.Context) map[string]any {
	r := p.load()
	out := map[string]any{"set_up": r.Claimed}
	if r.Claimed {
		out["claimed_by"], out["claimed_at"] = r.By, r.At
	}
	id, err := p.identity(ctx)
	if err != nil {
		out["answering"] = false
		return out
	}
	out["answering"], out["version"] = true, id.Version
	/* Plex says it is not claimed, though the panel recorded it was
	 * (1.137.0, decision 195): the page goes by Plex and offers the link
	 * again. Its port stays as it was: the record stands until it is
	 * linked again, or the app is removed with its data. */
	if !plexClaimed(id) && r.Claimed {
		out["unclaimed"] = true
	}
	if plexClaimed(id) && !r.Claimed {
		p.mu.Lock()
		err := p.save(plexRecord{Claimed: true, By: "Plex itself", At: time.Now().UTC()})
		p.mu.Unlock()
		if err == nil {
			out["set_up"] = true
			if p.m.cfg.Gate != nil {
				p.m.cfg.Gate.Changed(ctx, "Plex linked to a Plex account, so its ports open", "")
			}
		}
	}
	return out
}

func (p *plexAddon) effect(ctx context.Context) string { return "" }

// purge forgets that it was claimed. The server's own link is in its data, which goes with it.
func (p *plexAddon) purge(ctx context.Context) (string, error) {
	p.mu.Lock()
	err := os.Remove(p.path())
	p.mu.Unlock()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return "that Plex was linked to a Plex account", nil
}
