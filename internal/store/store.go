// Package store owns the panel's SQLite database: schema migration and every
// query the API tier makes. No SQL is written anywhere else in the tree.
package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

//go:embed schema/*.sql
var schemaFS embed.FS

type Store struct {
	db *sql.DB

	/* Sharing accounts (1.113.0): origin is this panel's fingerprint, the
	 * "by" of every change made here; touched is told after one, so the
	 * panels sharing accounts hear of it. Both set by panel-api; a store
	 * opened by panelctl has neither, and its changes travel at the next
	 * exchange. */
	shareMu sync.Mutex
	origin  string
	touched func()
	// totpSaid is told of a two-factor code used or wrong at a sign-in
	// here (1.177.0, decisions 337-338): the fleet's to pass on.
	totpSaid func(TOTPEvent)
}

// Open connects to the database at path and brings the schema up to date.
func Open(path string) (*Store, error) {
	/* FULL rather than NORMAL, because this machine loses power.
	 *
	 * WAL survives a power cut either way: the database will not be corrupt,
	 * which is what NORMAL buys and why it is the usual choice. What NORMAL
	 * does not promise is that a transaction reported as committed is on the
	 * disk -- the write-ahead log is not flushed on every commit, so the last
	 * few can be gone after the lights come back.
	 *
	 * For a panel that means an audit entry, a password change or a role grant
	 * quietly not having happened, with nothing anywhere saying so. The audit
	 * trail in particular is meant to be the record of what was done; a record
	 * that loses its last entries in exactly the circumstances somebody would
	 * later be investigating is not one.
	 *
	 * The cost is a flush per commit. This database is written when somebody
	 * logs in, changes a setting or is granted a role -- human-paced work, not
	 * a request path -- so the flush is not on anything that has to be fast.
	 */
	dsn := path + "?_busy_timeout=5000&_journal_mode=WAL&_foreign_keys=on&_synchronous=FULL&_txlock=immediate"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite writes are serialised anyway; a small pool keeps lock contention
	// predictable and makes the busy_timeout meaningful.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(time.Hour)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	if err := matchDirOwner(path); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

/* matchDirOwner gives the database files the owner of the directory holding
 * them, when this process is root and they do not already have it.
 *
 * # WHY
 *
 * The panel's database is written by two kinds of process: panel-api, which
 * runs as the unprivileged `_panel`, and panelctl, which is run by an
 * administrator as root. Whichever CREATES the file decides who owns it,
 * and SQLite makes three -- the database, its write-ahead log and its
 * shared-memory index.
 *
 * A freshly installed appliance creates the first account with
 *
 *	panelctl user add admin
 *
 * as root, so panel.db ended up root:root. Every page loaded and signing in
 * returned
 *
 *	create session: attempt to write a readonly database
 *
 * A panel that serves its login form and cannot record a session is worse
 * than one that does not start, because it looks like a password problem.
 *
 * # THE RULE
 *
 * Match the directory. /var/db/panel is installed owned by the panel's own
 * account, so anything created inside it should belong to that account too.
 * That needs no configuration, no guessing at a user name, and it is
 * correct for whatever account an operator chose at install time.
 *
 * Only when running as root, only when it differs, and never loosening the
 * mode -- 0640 is kept because this file holds password hashes and
 * second-factor seeds.
 */
func matchDirOwner(path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return nil
	}
	dst, ok := di.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		fst, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || (fst.Uid == dst.Uid && fst.Gid == dst.Gid) {
			continue
		}
		if err := os.Chown(p, int(dst.Uid), int(dst.Gid)); err != nil {
			return fmt.Errorf("store: %s is owned by %d:%d and the panel "+
				"account cannot write it: %w", p, fst.Uid, fst.Gid, err)
		}
		if fi.Mode().Perm()&0o007 != 0 {
			// World-readable is wrong for a file holding password hashes
			// and TOTP seeds, and it is what SQLite creates by default.
			_ = os.Chmod(p, 0o640)
		}
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }
func (s *Store) DB() *sql.DB  { return s.db }

func (s *Store) migrate() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		name       TEXT PRIMARY KEY,
		applied_at INTEGER NOT NULL
	)`)
	if err != nil {
		return err
	}

	entries, err := fs.Glob(schemaFS, "schema/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(entries)

	for _, name := range entries {
		var seen int
		err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name = ?`, name).Scan(&seen)
		if err != nil {
			return err
		}
		if seen > 0 {
			continue
		}
		body, err := schemaFS.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: migration %s: %w", name, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`,
			name, time.Now().Unix()); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// AppliedMigrations lists the migrations recorded in the database.
func (s *Store) AppliedMigrations(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM schema_migrations ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
