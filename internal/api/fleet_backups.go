package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/backup"
	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/homecards"
	"panel/internal/httpx"
	"panel/internal/nas"
	"panel/internal/store"
)

/* Backups to the NAS (1.183.0; design/appliances.md, decisions 366-370).
 * The third kind of request (fleet_requests.go).
 *
 * A panel asks a NAS to keep its backups, with a passphrase chosen once
 * and kept here to lock each one. Approved there -- on a disk the NAS's
 * administrator picks -- every night this panel makes a backup, as
 * Maintenance's, and sends it over the paired connection when anything in
 * it changed since the last; the NAS keeps the newest of each of the last
 * 7 days and of the 4 weeks before. Restore lists them, to restore one as
 * a file chosen from disk would be. Sealed here: the NAS cannot read them. */

// KindBackups is a NAS asked to keep this panel's backups.
const KindBackups = "backups"

// The night's backup: between these hours, local time, once in so long.
const (
	backupFrom   = 2
	backupUntil  = 5
	backupEvery  = 20 * time.Hour
	backupRetry  = 30 * time.Minute
	backupMaxLen = 3 << 20 // a backup, as sent: its base64 within the fleet's 4 MB
)

type backupTries struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (s *Server) tries() *backupTries {
	s.backupTriesOnce.Do(func() { s.backupTriesS = &backupTries{last: map[string]time.Time{}} })
	return s.backupTriesS
}

// --- the NAS's side ---------------------------------------------------------

// nasDisk is a disk the NAS may keep other panels' backups on.
type nasDisk struct {
	Name string `json:"name"`
	At   string `json:"at"`
	Free int64  `json:"free,omitempty"`
}

// backupDisks are the NAS's disks a backup can be written to: mounted, and writable.
func (s *Server) backupDisks(ctx context.Context) []nasDisk {
	var st struct {
		Mounts []struct {
			Name     string `json:"name"`
			At       string `json:"at"`
			Writable bool   `json:"writable"`
			Mounted  bool   `json:"mounted"`
			Free     int64  `json:"free"`
		} `json:"mounts"`
	}
	out := []nasDisk{}
	if !s.sharesHere() || s.cfg.Broker.Call(ctx, "nas.state", nil, actorFor("panel"), &st) != nil {
		return out
	}
	for _, m := range st.Mounts {
		if m.Writable && m.Mounted {
			out = append(out, nasDisk{Name: m.Name, At: m.At, Free: m.Free})
		}
	}
	return out
}

// fleetBackupsAsked is a NAS asked to keep a panel's backups (handleFleetRequest's).
func (s *Server) fleetBackupsAsked(w http.ResponseWriter, r *http.Request, p store.Peer, in requestAsk) {
	ctx := r.Context()
	if !s.sharesHere() {
		writeFleetErr(w, http.StatusConflict, "not_a_nas", "This panel keeps no backups: it is not a NAS.")
		return
	}
	reqs, _ := s.cfg.Store.FleetRequests(ctx)
	for _, x := range reqs {
		if x.Direction == "in" && x.Peer == p.Fingerprint && x.Kind == KindBackups {
			switch x.State {
			case store.RequestWaiting, store.RequestApplying:
				writeFleetErr(w, http.StatusConflict, "already_asked", p.Name+" has asked already; it waits for an answer.")
				return
			case store.RequestDone:
				writeFleetErr(w, http.StatusConflict, "already_kept", "This NAS keeps "+p.Name+"'s backups already.")
				return
			}
		}
	}
	req := store.FleetRequest{ID: in.ID, Direction: "in", Peer: p.Fingerprint, PeerName: p.Name, Kind: KindBackups,
		State: store.RequestWaiting, MadeBy: cleanText(in.By, 64), MadeAt: time.Now()}
	if err := s.cfg.Store.PutFleetRequest(ctx, req); err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "failed", "The request could not be kept.")
		return
	}
	s.audit(ctx, store.AuditEntry{Actor: cleanText(in.By, 64) + ", on " + p.Name, Action: "core.fleet.request",
		Target: p.Name, Result: store.ResultOK, Detail: "asks this NAS to keep its backups"})
	s.requestsChanged()
	writeFleetJSON(w, s.saidOf(ctx, req))
}

/* approveBackups gives the panel a folder on the disk chosen, there the
 * backups it sends are kept; done at once. */
func (s *Server) approveBackups(w http.ResponseWriter, r *http.Request, x store.FleetRequest) {
	ctx := r.Context()
	if !httpx.Grants(ctx).Can("nas.manage") {
		httpx.Fail(w, http.StatusForbidden, "forbidden", "Approving uses a disk of the NAS's, which this account may not.")
		return
	}
	var in struct {
		Disk string `json:"disk"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in)
	disks := s.backupDisks(ctx)
	var disk *nasDisk
	for i := range disks {
		if disks[i].Name == in.Disk || (in.Disk == "" && len(disks) == 1) {
			disk = &disks[i]
		}
	}
	if disk == nil {
		why := "Choose the disk to keep them on."
		if len(disks) == 0 {
			why = "There is no disk to keep them on: this NAS has none mounted that can be written to."
		}
		httpx.Fail(w, http.StatusConflict, "choose_disk", why)
		return
	}
	actor := s.actorOf(r)
	x.Mount = nas.BackupFolder(disk.At, x.Peer[:16])
	x.State, x.Problem, x.DecidedBy, x.DecidedAt = store.RequestDone, "", actor.User, time.Now()
	s.cfg.Store.PutFleetRequest(ctx, x)
	s.audit(ctx, store.AuditEntry{Actor: actor.User, Action: "core.fleet.request.approve", Target: x.PeerName,
		Result: store.ResultOK, RemoteAddr: actor.RemoteAddr, Detail: x.PeerName + "'s backups, kept in " + x.Mount})
	s.requestsChanged()
	httpx.JSON(w, http.StatusOK, x)
}

// keeperFor is the request by which this NAS keeps p's backups, while it does.
func (s *Server) keeperFor(ctx context.Context, p store.Peer, ended bool) (store.FleetRequest, bool) {
	reqs, _ := s.cfg.Store.FleetRequests(ctx)
	for _, x := range reqs {
		// A folder is given on approving: with one, it is kept or was (ended).
		if x.Direction == "in" && x.Peer == p.Fingerprint && x.Kind == KindBackups && x.Mount != "" &&
			(ended || x.State == store.RequestDone) {
			return x, true
		}
	}
	return store.FleetRequest{}, false
}

/* handleFleetBackupPut is POST /fleet/v1/backups: a panel whose backups
 * this NAS keeps sends one. */
func (s *Server) handleFleetBackupPut(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(peerCtxKey{}).(store.Peer)
	ctx := r.Context()
	x, ok := s.keeperFor(ctx, p, false)
	if !ok {
		writeFleetErr(w, http.StatusForbidden, "not_kept", "This NAS does not keep "+p.Name+"'s backups.")
		return
	}
	var in struct {
		Name string `json:"name"`
		Data string `json:"data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !nas.ValidBackupName(in.Name) {
		writeFleetErr(w, http.StatusBadRequest, "bad_request", "That is not a backup.")
		return
	}
	var res struct {
		OK      bool     `json:"ok"`
		Problem string   `json:"problem"`
		Removed []string `json:"removed"`
	}
	if err := s.cfg.Broker.Call(ctx, "nas.backups.put", map[string]any{"dir": x.Mount, "name": in.Name, "data": in.Data},
		actorFor(p.Name), &res); err != nil || !res.OK {
		why := res.Problem
		if err != nil {
			why = err.Error()
		}
		writeFleetErr(w, http.StatusConflict, "not_kept", "Not kept: "+why)
		return
	}
	x.LastAt = time.Now()
	s.cfg.Store.PutFleetRequest(ctx, x)
	writeFleetJSON(w, map[string]any{"ok": true, "removed": len(res.Removed)})
}

/* handleFleetBackupList is GET /fleet/v1/backups: the backups kept here
 * for the panel asking -- also once it sends them no longer. */
func (s *Server) handleFleetBackupList(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(peerCtxKey{}).(store.Peer)
	x, ok := s.keeperFor(r.Context(), p, true)
	if !ok {
		writeFleetErr(w, http.StatusNotFound, "not_kept", "This NAS keeps no backups of "+p.Name+"'s.")
		return
	}
	var res struct {
		Backups []nas.KeptBackup `json:"backups"`
	}
	if err := s.cfg.Broker.Call(r.Context(), "nas.backups.list", map[string]any{"dir": x.Mount}, actorFor(p.Name), &res); err != nil {
		writeFleetErr(w, http.StatusConflict, "failed", "They could not be read: "+err.Error())
		return
	}
	writeFleetJSON(w, map[string]any{"backups": res.Backups})
}

// handleFleetBackupGet is GET /fleet/v1/backups/{name}: one of them, back.
func (s *Server) handleFleetBackupGet(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(peerCtxKey{}).(store.Peer)
	x, ok := s.keeperFor(r.Context(), p, true)
	if !ok || !nas.ValidBackupName(r.PathValue("name")) {
		writeFleetErr(w, http.StatusNotFound, "not_kept", "This NAS keeps no such backup of "+p.Name+"'s.")
		return
	}
	var res struct {
		OK      bool   `json:"ok"`
		Problem string `json:"problem"`
		Data    string `json:"data"`
	}
	if err := s.cfg.Broker.Call(r.Context(), "nas.backups.get", map[string]any{"dir": x.Mount, "name": r.PathValue("name")},
		actorFor(p.Name), &res); err != nil || !res.OK {
		writeFleetErr(w, http.StatusNotFound, "not_kept", "This NAS keeps no such backup of "+p.Name+"'s.")
		return
	}
	writeFleetJSON(w, map[string]any{"data": res.Data})
}

// --- the sending panel's side -----------------------------------------------

// handleBackupsAsk is a NAS asked to keep this panel's backups, from a person's page.
func (s *Server) handleBackupsAsk(w http.ResponseWriter, r *http.Request, f *fleetState, to, passphrase string) {
	ctx := r.Context()
	p, err := s.cfg.Store.Peer(ctx, to)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_paired", "This panel is not paired with that one.")
		return
	}
	who := s.actorOf(r).User
	x, status, problem := s.backupsAsk(ctx, f, p, passphrase, who)
	if problem != "" {
		httpx.Fail(w, status, "not_asked", problem)
		return
	}
	s.audit(ctx, store.AuditEntry{Actor: who, Action: "core.fleet.request", Target: p.Name, Result: store.ResultOK,
		RemoteAddr: s.clientIP(r), Detail: "asked " + p.Name + " to keep this panel's backups"})
	s.fleetChanged()
	httpx.JSON(w, http.StatusOK, x)
}

// backupsAsk is a NAS asked to keep this panel's backups (handleRequestAsk's).
func (s *Server) backupsAsk(ctx context.Context, f *fleetState, p store.Peer, passphrase, who string) (store.FleetRequest, int, string) {
	if n := len([]rune(passphrase)); n < 8 {
		return store.FleetRequest{}, http.StatusBadRequest, "A passphrase is 8 characters at least: it locks every backup, and you need it to restore one."
	}
	reqs, _ := s.cfg.Store.FleetRequests(ctx)
	for _, x := range reqs {
		if x.Direction == "out" && x.Peer == p.Fingerprint && x.Kind == KindBackups &&
			(x.State == store.RequestWaiting || x.State == store.RequestApplying || x.State == store.RequestDone) {
			return store.FleetRequest{}, http.StatusConflict, p.Name + " has been asked already."
		}
	}
	id := newRequestID()
	var said requestSaid
	if err := s.askPeer(ctx, f, p, http.MethodPost, "/fleet/v1/requests",
		requestAsk{ID: id, Kind: KindBackups, By: who}, &said); err != nil {
		return store.FleetRequest{}, http.StatusBadGateway, p.Name + " was not asked: " + err.Error()
	}
	x := store.FleetRequest{ID: id, Direction: "out", Peer: p.Fingerprint, PeerName: p.Name, Kind: KindBackups,
		Secret: passphrase, State: store.RequestWaiting, MadeBy: who, MadeAt: time.Now()}
	if err := s.cfg.Store.PutFleetRequest(ctx, x); err != nil {
		return x, http.StatusInternalServerError, "Asked, but not kept here."
	}
	return x, http.StatusOK, ""
}

/* sendBackup makes a backup, as Maintenance's, and sends it to the NAS:
 * unless force, only when its contents changed since the last kept. */
func (s *Server) sendBackup(ctx context.Context, f *fleetState, x store.FleetRequest, force bool) store.FleetRequest {
	s.tries().mu.Lock()
	s.tries().last[x.ID] = time.Now()
	s.tries().mu.Unlock()
	/* Failing, and kept again, said on Activity -- and so to who gets
	 * problems (notify.go, 1.205.0) -- once each way, not each try. */
	was := x.Problem
	defer func() {
		switch {
		case was == "" && x.Problem != "":
			s.addMoment(ctx, store.Moment{Source: "core", Kind: "backup", Level: cards.LevelWarn,
				Text: "The backup to " + x.PeerName + " is failing", Detail: x.Problem, Link: "maint"})
		case was != "" && x.Problem == "":
			s.addMoment(ctx, store.Moment{Source: "core", Kind: "backup", Level: cards.LevelGood,
				Text: "The backup to " + x.PeerName + " is kept again", Link: "maint"})
		}
	}()
	fail := func(why string) store.FleetRequest {
		x.Problem = "The last backup was not kept on " + x.PeerName + ": " + why
		s.cfg.Store.PutFleetRequest(ctx, x)
		return x
	}
	if s.cfg.Broker == nil {
		return fail("the privileged helper is not running")
	}
	p, err := s.cfg.Store.Peer(ctx, x.Peer)
	if err != nil {
		return fail("it is not paired with this panel")
	}
	// The accounts and the household's records (1.203.0), as a backup from Maintenance carries them.
	enc, err := s.backupBlob(ctx)
	if err != nil {
		return fail(err.Error())
	}
	args := map[string]any{"passphrase": x.Secret, "accounts": enc}
	if !force && x.Digest != "" {
		args["if_changed"] = x.Digest
	}
	var got struct {
		OK       bool   `json:"ok"`
		Same     bool   `json:"same"`
		Problem  string `json:"problem"`
		Filename string `json:"filename"`
		Archive  string `json:"archive"`
		Digest   string `json:"digest"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.backup.create", args, actorFor("panel"), &got); err != nil {
		return fail(err.Error())
	}
	if !got.OK {
		return fail(got.Problem)
	}
	if len(got.Archive)/4*3 > backupMaxLen {
		return fail("it is too big to send")
	}
	if got.Same {
		if x.Problem != "" {
			x.Problem = ""
			s.cfg.Store.PutFleetRequest(ctx, x)
		}
		return x
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := s.askPeer(cctx, f, p, http.MethodPost, "/fleet/v1/backups", map[string]any{"name": got.Filename, "data": got.Archive}, nil); err != nil {
		return fail(err.Error())
	}
	x.LastAt, x.Digest, x.Problem = time.Now(), got.Digest, ""
	s.cfg.Store.PutFleetRequest(ctx, x)
	return x
}

// backupDue is whether tonight's backup is to be made now.
func (s *Server) backupDue(x store.FleetRequest, now time.Time) bool {
	if h := now.Hour(); h < backupFrom || h >= backupUntil {
		return false
	}
	if !x.LastAt.IsZero() && now.Sub(x.LastAt) < backupEvery {
		return false
	}
	s.tries().mu.Lock()
	tried := s.tries().last[x.ID]
	s.tries().mu.Unlock()
	return now.Sub(tried) >= backupRetry
}

/* handleBackupNow is POST /api/fleet/requests/out/{id}/backup: one now,
 * changed or not. */
func (s *Server) handleBackupNow(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	x, err := s.cfg.Store.FleetRequest(r.Context(), "out", r.PathValue("id"))
	if err != nil || x.Kind != KindBackups || x.State != store.RequestDone || f == nil {
		httpx.Fail(w, http.StatusNotFound, "no_backups", "No NAS keeps this panel's backups by that request.")
		return
	}
	x = s.sendBackup(r.Context(), f, x, true)
	s.audit(r.Context(), store.AuditEntry{Actor: s.actorOf(r).User, Action: "core.fleet.backup", Target: x.PeerName,
		Result: map[bool]string{true: store.ResultOK, false: "failed"}[x.Problem == ""], RemoteAddr: s.clientIP(r),
		Detail: "a backup, sent to " + x.PeerName + map[bool]string{true: "", false: ": " + x.Problem}[x.Problem == ""]})
	s.fleetChanged()
	if x.Problem != "" {
		httpx.Fail(w, http.StatusBadGateway, "not_kept", x.Problem)
		return
	}
	httpx.JSON(w, http.StatusOK, x)
}

// nasBackup is a backup kept on a NAS, as Restore lists it.
type nasBackup struct {
	Request string    `json:"request"`
	NAS     string    `json:"nas"`
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	At      time.Time `json:"at"`
}

/* handleNASBackups is GET /api/backup/nas: the backups this panel's NAS
 * keep for it, newest first, each NAS asked now. */
func (s *Server) handleNASBackups(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f := s.fleetReady()
	out := []nasBackup{}
	problems := []string{}
	reqs, _ := s.cfg.Store.FleetRequests(ctx)
	for _, x := range reqs {
		if f == nil || x.Direction != "out" || x.Kind != KindBackups || (x.State != store.RequestDone && x.State != store.RequestEnded) {
			continue
		}
		p, err := s.cfg.Store.Peer(ctx, x.Peer)
		if err != nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		var got struct {
			Backups []nas.KeptBackup `json:"backups"`
		}
		err = s.askPeer(cctx, f, p, http.MethodGet, "/fleet/v1/backups", nil, &got)
		cancel()
		if err != nil {
			problems = append(problems, p.Name+" did not say: "+err.Error())
			continue
		}
		for _, b := range got.Backups {
			if nas.ValidBackupName(b.Name) {
				out = append(out, nasBackup{Request: x.ID, NAS: p.Name, Name: b.Name, Size: b.Size, At: b.At})
			}
		}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"backups": out, "problems": problems})
}

/* handleNASBackupFetch is POST /api/backup/nas/fetch: one of them, brought
 * back as the file Restore reads ({archive: base64}). */
func (s *Server) handleNASBackupFetch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Request string `json:"request"`
		Name    string `json:"name"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	f := s.fleetReady()
	x, err := s.cfg.Store.FleetRequest(ctx, "out", in.Request)
	if err != nil || x.Kind != KindBackups || f == nil || !nas.ValidBackupName(in.Name) {
		httpx.Fail(w, http.StatusNotFound, "no_backup", "There is no such backup on a NAS.")
		return
	}
	p, err := s.cfg.Store.Peer(ctx, x.Peer)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_paired", "That NAS is not paired with this panel now.")
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var got struct {
		Data string `json:"data"`
	}
	if err := s.askPeer(cctx, f, p, http.MethodGet, "/fleet/v1/backups/"+in.Name, nil, &got); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "not_fetched", p.Name+" did not send it: "+err.Error())
		return
	}
	raw, _ := base64.StdEncoding.DecodeString(got.Data)
	if _, err := backup.ReadHeader(raw); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "not_fetched", p.Name+" sent something that is not a backup: "+err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"archive": got.Data, "name": in.Name, "nas": p.Name})
}

/* keptHere is the request by which this NAS keeps a panel's backups, for
 * its own admin (decision 370): by the request's id, also once it ended --
 * a panel that was reinstalled is a new panel, and the old one's backups
 * are reached from here. */
func (s *Server) keptHere(r *http.Request) (store.FleetRequest, bool) {
	x, err := s.cfg.Store.FleetRequest(r.Context(), "in", r.PathValue("id"))
	// A folder is given on approving: with one, it is kept or was.
	return x, err == nil && x.Kind == KindBackups && x.Mount != ""
}

/* handleKeptBackups is GET /api/fleet/requests/in/{id}/backups: the backups
 * this NAS keeps for that panel, newest first. */
func (s *Server) handleKeptBackups(w http.ResponseWriter, r *http.Request) {
	x, ok := s.keptHere(r)
	if !ok {
		httpx.Fail(w, http.StatusNotFound, "not_kept", "This NAS keeps no backups for that request.")
		return
	}
	var res struct {
		Backups []nas.KeptBackup `json:"backups"`
	}
	if err := s.cfg.Broker.Call(r.Context(), "nas.backups.list", map[string]any{"dir": x.Mount}, s.actorOf(r), &res); err != nil {
		httpx.Fail(w, http.StatusConflict, "failed", "They could not be read: "+err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"backups": res.Backups})
}

/* handleKeptBackupDownload is GET /api/fleet/requests/in/{id}/backups/{name}:
 * one of them as the file Restore takes. Sealed with the asking panel's
 * passphrase, which this NAS does not have. */
func (s *Server) handleKeptBackupDownload(w http.ResponseWriter, r *http.Request) {
	x, ok := s.keptHere(r)
	name := r.PathValue("name")
	if !ok || !nas.ValidBackupName(name) {
		httpx.Fail(w, http.StatusNotFound, "not_kept", "This NAS keeps no such backup.")
		return
	}
	var res struct {
		Data string `json:"data"`
	}
	// Not kept, or the broker not reached: it comes back without data.
	s.cfg.Broker.Call(r.Context(), "nas.backups.get", map[string]any{"dir": x.Mount, "name": name}, s.actorOf(r), &res)
	raw, _ := base64.StdEncoding.DecodeString(res.Data)
	if len(raw) == 0 {
		httpx.Fail(w, http.StatusNotFound, "not_kept", "This NAS keeps no such backup.")
		return
	}
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Write(raw)
}

// keptFor is one panel's backups, as the NAS page shows them (decision 371).
type keptFor struct {
	ID      string           `json:"id"`
	Panel   string           `json:"panel"`
	State   string           `json:"state"`
	Disk    string           `json:"disk"`
	LastAt  *time.Time       `json:"last_at,omitempty"`
	Bytes   int64            `json:"bytes"`
	Backups []nas.KeptBackup `json:"backups"`
	Problem string           `json:"problem,omitempty"`
}

/* handleBackupsKept is GET /api/backups-kept: on a NAS, the panels whose
 * backups it keeps, or kept, each with what is there now (1.184.0). */
func (s *Server) handleBackupsKept(w http.ResponseWriter, r *http.Request) {
	httpx.JSON(w, http.StatusOK, map[string]any{"kept": s.keptBackups(r.Context(), s.actorOf(r))})
}

// keptBackups is each panel whose backups this NAS keeps, or kept, with what is there.
func (s *Server) keptBackups(ctx context.Context, actor proto.Actor) []keptFor {
	out := []keptFor{}
	reqs, _ := s.cfg.Store.FleetRequests(ctx)
	for _, x := range reqs {
		// A folder is given on approving, on the NAS: a request asked from here has none.
		if x.Kind != KindBackups || x.Mount == "" {
			continue
		}
		k := keptFor{ID: x.ID, Panel: x.PeerName, State: x.State, Disk: filepath.Dir(filepath.Dir(x.Mount)), Backups: []nas.KeptBackup{}}
		if !x.LastAt.IsZero() {
			k.LastAt = &x.LastAt
		}
		var res struct {
			Backups []nas.KeptBackup `json:"backups"`
		}
		if err := s.cfg.Broker.Call(ctx, "nas.backups.list", map[string]any{"dir": x.Mount}, actor, &res); err != nil {
			k.Problem = "They could not be read: " + err.Error()
		}
		for _, b := range res.Backups {
			k.Backups = append(k.Backups, b)
			k.Bytes += b.Size
		}
		out = append(out, k)
	}
	return out
}

/* keptCard is the backups this NAS keeps, as a card (1.185.0): a row a
 * panel, as the NAS page says it; off when it keeps none. */
func keptCard(ks []keptFor) cards.Card {
	c := cards.Card{Type: cards.TypeStatus, Level: cards.LevelGood, Status: &cards.Status{}}
	if len(ks) == 0 {
		c.Level, c.Status.Text = cards.LevelOff, "None kept"
		return c
	}
	names := []string{}
	for _, k := range ks {
		r := cards.Row{Name: k.Panel}
		parts := []string{"sent here no longer"}
		if k.State == store.RequestDone {
			parts = []string{"every night", "none yet"}
			names = append(names, k.Panel)
			if k.LastAt != nil {
				parts[1] = "the last " + k.LastAt.Local().Format("2 Jan 2006, 15:04")
			}
		}
		held := "none kept"
		if n := len(k.Backups); n > 0 {
			held = strconv.Itoa(n) + " kept, " + homecards.Size(k.Bytes)
		}
		r.Detail = strings.Join(append(parts, held), " \u00b7 ")
		if k.Problem != "" {
			r.Detail, r.Level = k.Problem, cards.LevelWarn
		}
		if len(c.Status.Rows) < 12 {
			c.Status.Rows = append(c.Status.Rows, r)
		}
	}
	switch len(names) {
	case 0:
		c.Status.Text = "Kept from before; none come now"
	case 1:
		c.Status.Text = "Keeps the backups of " + names[0]
	default:
		c.Status.Text = "Keeps the backups of " + strconv.Itoa(len(names)) + " panels"
	}
	return c
}
