package server

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"panel/internal/broker/proto"
)

/* A verb that carries a secret leaves no hash of its arguments (1.93.0).
 *
 * Every record carries args_sha256, "a hash nobody can reverse" -- true for
 * a ruleset, false for a password: an unsalted SHA-256 of
 * {"passphrase":"summer2026"} falls to a dictionary in seconds, and the
 * audit trail is exactly the file that gets copied off a machine for
 * somebody to read. The backup passphrase has been in it since backups
 * existed. */
func TestASecretIsNotHashedIntoTheAuditTrail(t *testing.T) {
	reg, _ := backupReg(t)
	srv, path := serverWithAuditor(t, reg, []Caller{{UID: 5, Module: "core"}})
	args := []byte(`{"passphrase":"summer2026 summer2026"}`)
	srv.dispatch(5, []string{"core"}, proto.Request{ID: "1", Verb: "core.backup.create", Args: args})

	sum := sha256.Sum256(args)
	for _, rec := range auditLines(t, path) {
		if h, _ := rec["args_sha256"].(string); h != "" {
			if h == hex.EncodeToString(sum[:]) {
				t.Fatal("the trail holds an unsalted hash of the backup passphrase")
			}
			t.Errorf("a sensitive verb's record carries an args hash: %v", rec)
		}
		if rec["args_withheld"] != true {
			t.Errorf("the record does not say its arguments were withheld: %v", rec)
		}
	}
}
