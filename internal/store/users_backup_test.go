package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

/* The restore path had two faults in a row with the same shape: a write that
 * is correct read on its own, and a reader somewhere else that stops working
 * because of it.
 *
 * First the ids. `DELETE FROM users` then re-insert gave every account a new
 * id, `sessions.user_id` pointed at rows that no longer existed, and the
 * person doing the restore was logged out before they could confirm it -- so
 * the restore reverted at the deadline and read as "restore is flaky".
 *
 * Then the timestamps. The fix for the ids wrote `updated_at` as a
 * `time.Time` into an INTEGER column, which SQLite stores as TEXT, and every
 * later read of that row failed to scan. The session survived and became
 * unverifiable instead: 500 rather than 401, on every authenticated request,
 * for ever.
 *
 * Both were caught by `make smoke` and by nothing else, because a store test
 * that only asks "were the accounts replaced" answers yes in both cases. The
 * tests here ask what the REST of the system needs from the rows afterwards.
 */

// The one the second fault broke. This is the unit-level form of the smoke
// assertion `and the session still works after the undo`, and it runs in a
// fifth of a second rather than needing the whole stack up.
func TestRestoreKeepsTheRestoringSessionUsable(t *testing.T) {
	s, id := testStore(t)
	ctx := context.Background()

	sess, err := s.CreateSession(ctx, id, time.Hour, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}

	users, err := s.ExportUsersForBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) == 0 {
		t.Fatal("exported no accounts, so this test would prove nothing")
	}
	if err := s.ReplaceUsersFromBackup(ctx, users); err != nil {
		t.Fatal(err)
	}

	got, gotUser, err := s.LookupSession(ctx, sess.Token)
	if err != nil {
		t.Fatalf("the session that performed the restore no longer resolves: %v", err)
	}
	if got.UserID != id || gotUser.ID != id {
		t.Errorf("session now belongs to %d/%d, not %d", got.UserID, gotUser.ID, id)
	}
}

// Guards the FIRST fix, which had no test of its own. An account present in
// both the machine and the backup keeps its id; that is the whole reason the
// session above survives.
func TestRestoreKeepsTheIdOfAnAccountInBoth(t *testing.T) {
	s, id := testStore(t)
	ctx := context.Background()

	users, err := s.ExportUsersForBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceUsersFromBackup(ctx, users); err != nil {
		t.Fatal(err)
	}

	u, err := s.userByName(ctx, users[0].Username)
	if err != nil {
		t.Fatal(err)
	}
	if u.ID != id {
		t.Errorf("id moved from %d to %d; every live session for it is now dangling", id, u.ID)
	}
}

// Documented behaviour with no test until now: a backup with no accounts is
// an appliance nobody can sign in to, so it is refused rather than applied.
func TestRestoreRefusesABackupWithNoAccounts(t *testing.T) {
	s, _ := testStore(t)
	if err := s.ReplaceUsersFromBackup(context.Background(), nil); err == nil {
		t.Fatal("an empty account set was accepted")
	}
}

/* The general form of the second fault, rather than a test of the one column
 * that was wrong.
 *
 * SQLite stores what it is given: a string in an INTEGER column is accepted
 * silently and only fails when something reads it back into an int64, which
 * may be a different request, a different package, or a week later. So this
 * asserts the storage class of every value in every column the schema
 * declares INTEGER, after the restore path has run over the database.
 *
 * The column list is read out of the live schema rather than repeated here,
 * so a table added later is covered without anybody remembering to add it.
 * It counts what it inspected and fails on zero: a version of this that
 * silently examined nothing would pass on exactly the fault it exists for.
 */
func TestRestoreLeavesIntegerColumnsHoldingIntegers(t *testing.T) {
	s, id := testStore(t)
	ctx := context.Background()

	if _, err := s.CreateSession(ctx, id, time.Hour, "127.0.0.1", "test"); err != nil {
		t.Fatal(err)
	}
	users, err := s.ExportUsersForBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceUsersFromBackup(ctx, users); err != nil {
		t.Fatal(err)
	}

	checked, bad := integerColumnsHoldIntegers(t, s.db)
	for _, b := range bad {
		t.Errorf("%s", b)
	}
	if checked == 0 {
		t.Fatal("inspected no integer columns at all, so this check proved nothing")
	}
	t.Logf("inspected %d integer columns", checked)
}

// Returns how many INTEGER-declared columns were inspected, and a complaint
// for each that holds a value of some other storage class.
func integerColumnsHoldIntegers(t *testing.T, db *sql.DB) (int, []string) {
	t.Helper()
	ctx := context.Background()

	var tables []string
	rows, err := db.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatal("the schema reported no tables")
	}

	checked := 0
	var bad []string
	for _, table := range tables {
		cols, err := db.QueryContext(ctx,
			`SELECT name, type FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for cols.Next() {
			var name, typ string
			if err := cols.Scan(&name, &typ); err != nil {
				cols.Close()
				t.Fatal(err)
			}
			if strings.EqualFold(strings.TrimSpace(typ), "INTEGER") {
				names = append(names, name)
			}
		}
		cols.Close()
		if err := cols.Err(); err != nil {
			t.Fatal(err)
		}

		for _, name := range names {
			checked++
			// Quoted because a column may be a keyword; NULL is a
			// legitimate storage class for a nullable column.
			q := fmt.Sprintf(
				`SELECT COUNT(*), COALESCE(MIN(typeof("%s")), '') FROM "%s"
				 WHERE "%s" IS NOT NULL AND typeof("%s") <> 'integer'`,
				name, table, name, name)
			var n int
			var found string
			if err := db.QueryRowContext(ctx, q).Scan(&n, &found); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				bad = append(bad, fmt.Sprintf(
					"%s.%s is declared INTEGER but %d row(s) hold %s; "+
						"anything scanning it into an int64 will fail on read",
					table, name, n, found))
			}
		}
	}
	return checked, bad
}
