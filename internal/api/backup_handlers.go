package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"

	"panel/internal/httpx"
	"panel/internal/store"
)

/* handleBackupCreate makes an encrypted backup and sends it as a download.
 *
 * The accounts come from HERE, because this tier owns the database and the
 * broker has no store. They travel DOWN to the broker, which collects the
 * root-only files, seals everything and returns ciphertext. The alternative
 * -- the broker handing up panel.conf, the WireGuard private key and the
 * TLS key for this tier to assemble -- would move every secret on the
 * appliance across a boundary that exists to stop them crossing.
 *
 * So this function holds the account hashes and TOTP seeds briefly, which
 * it cannot avoid: it read them. It never holds the rest.
 */
func (s *Server) handleBackupCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}

	enc, err := s.backupBlob(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store", err.Error())
		return
	}

	var got map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.backup.create", map[string]any{
		"passphrase": req.Passphrase,
		"accounts":   json.RawMessage(enc),
	}, s.actorOf(r), &got); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if ok, _ := got["ok"].(bool); !ok {
		problem, _ := got["problem"].(string)
		if problem == "" {
			problem = "the backup could not be made"
		}
		httpx.Fail(w, http.StatusBadRequest, "backup", problem)
		return
	}

	b64, _ := got["archive"].(string)
	sealed, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(sealed) == 0 {
		httpx.Fail(w, http.StatusInternalServerError, "backup",
			"the archive did not arrive intact")
		return
	}
	name, _ := got["filename"].(string)
	if name == "" {
		name = "panel.panelbackup"
	}

	/* Not cached, anywhere, by anything. This response IS the appliance's
	 * secrets; a proxy or a browser holding a copy is a copy nobody knows
	 * about. */
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	/* What could not be read, in a header rather than in the body -- the
	 * body is the archive and must be exactly the archive. The page shows
	 * it, because a backup missing the VPN configuration looks identical
	 * to a backup of a machine that has none. */
	if missing, ok := got["missing"].(map[string]any); ok && len(missing) > 0 {
		if b, err := json.Marshal(missing); err == nil {
			w.Header().Set("X-Panel-Backup-Missing", string(b))
		}
	}
	w.WriteHeader(http.StatusOK)
	w.Write(sealed)
}

/* handleBackupPreview says what restoring an uploaded archive would change.
 *
 * Read-only. It uploads the file, decrypts it in the broker and returns a
 * list of differences; nothing on the machine moves until a later call.
 *
 * The usernames come from here because this tier owns the database --
 * usernames ALONE, because the preview only needs to say which accounts
 * would be replaced and which removed. Sending hashes and second-factor
 * seeds down to answer that would move secrets for no reason.
 */
func (s *Server) handleBackupPreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Archive    string `json:"archive"`
		Passphrase string `json:"passphrase"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}

	users, err := s.cfg.Store.ListUsers(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store",
			"the accounts could not be read: "+err.Error())
		return
	}
	names := make([]string, 0, len(users))
	for _, u := range users {
		names = append(names, u.Username)
	}

	s.forwardVerb(w, r, "core.backup.preview", map[string]any{
		"archive":    req.Archive,
		"passphrase": req.Passphrase,
		"accounts":   names,
	})
}

/* handleBackupRestore applies a restore.
 *
 * The split this dance exists for: the broker owns the files and panel-api
 * owns the database, so a restore that covers both has to cross the tier
 * boundary once in each direction.
 *
 *   up:   nothing, until the broker has written the files
 *   down: this machine's current accounts, so the snapshot the broker
 *         keeps is complete and an undo can put everything back
 *   up:   the archive's accounts, for this tier to write
 *
 * The snapshot stays in ONE place -- beside the files, in the broker --
 * because two snapshots in two tiers is two things to keep in step and a
 * half-undone restore when they disagree.
 */
func (s *Server) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Archive    string `json:"archive"`
		Passphrase string `json:"passphrase"`
		LanIface   string `json:"lan_iface"`
		WanIface   string `json:"wan_iface"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}

	// The accounts and the household's records as they are, for an undo to put back (1.203.0).
	currentRaw, err := s.backupBlob(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store",
			"so a restore could not be undone: "+err.Error())
		return
	}

	var got map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.backup.restore", map[string]any{
		"archive":          req.Archive,
		"passphrase":       req.Passphrase,
		"lan_iface":        req.LanIface,
		"wan_iface":        req.WanIface,
		"current_accounts": json.RawMessage(currentRaw),
	}, s.actorOf(r), &got); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if ok, _ := got["ok"].(bool); !ok {
		problem, _ := got["problem"].(string)
		httpx.Fail(w, http.StatusBadRequest, "restore", problem)
		return
	}

	if err := s.writeAccounts(r, got["accounts"]); err != nil {
		/* The files are restored and the accounts are not. Undone rather
		 * than left: a machine with one version's firewall and another's
		 * accounts is the state nobody can reason about, and the undo
		 * path exists precisely for this. */
		var undo map[string]any
		s.cfg.Broker.Call(r.Context(), "core.backup.restore.undo",
			map[string]any{}, s.actorOf(r), &undo)
		httpx.Fail(w, http.StatusInternalServerError, "restore",
			"the files were restored but the accounts could not be, so the "+
				"restore was undone: "+err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, got)
}

// handleBackupRestoreUndo puts back what was there before.
func (s *Server) handleBackupRestoreUndo(w http.ResponseWriter, r *http.Request) {
	var got map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.backup.restore.undo",
		map[string]any{}, s.actorOf(r), &got); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if ok, _ := got["ok"].(bool); !ok {
		problem, _ := got["problem"].(string)
		httpx.Fail(w, http.StatusBadRequest, "restore", problem)
		return
	}
	if err := s.writeAccounts(r, got["accounts"]); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "restore",
			"the files were put back but the accounts were not: "+err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

/* backupBlob is the database's part of a backup: the accounts, and since
 * 1.203.0 the household's records beside them (decision 413) --
 * {"users": [...], "records": {...}}. The broker carries it as it is, in
 * the archive, the snapshot an undo puts back, and the nightly copy to a
 * NAS. */
func (s *Server) backupBlob(ctx context.Context) (json.RawMessage, error) {
	users, err := s.cfg.Store.ExportUsersForBackup(ctx)
	if err != nil {
		return nil, fmt.Errorf("the accounts could not be read: %w", err)
	}
	records, err := s.cfg.Store.ExportRecordsForBackup(ctx)
	if err != nil {
		return nil, fmt.Errorf("the household's records could not be read: %w", err)
	}
	return json.Marshal(struct {
		Users   []store.BackupUser   `json:"users"`
		Records *store.BackupRecords `json:"records"`
	}{users, records})
}

/* writeAccounts replaces every account from a blob the broker handed up,
 * and the household's records when it has them: an older backup's blob is
 * the accounts alone, and leaves the records here as they are. */
func (s *Server) writeAccounts(r *http.Request, blob any) error {
	raw, err := json.Marshal(blob)
	if err != nil {
		return err
	}
	users, records, err := store.ParseBackupBlob(raw)
	if err != nil {
		return fmt.Errorf("the accounts could not be read: %w", err)
	}
	if err := s.cfg.Store.ReplaceUsersFromBackup(r.Context(), users); err != nil {
		return err
	}
	if err := s.cfg.Store.ReplaceRecordsFromBackup(r.Context(), records); err != nil {
		return fmt.Errorf("the household's records could not be put back: %w", err)
	}
	// Administrators' Linux accounts follow the restored list (1.93.0).
	s.afterAccountChange()
	return nil
}
