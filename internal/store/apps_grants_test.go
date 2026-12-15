package store

import (
	"path/filepath"
	"strings"
	"testing"
)

// A role granted Media's permissions has Apps' after 1.109.0's migration.
func TestMediaGrantsBecomeApps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db := st.DB()
	for _, q := range []string{
		`INSERT INTO roles (id, name) VALUES (90, 'watcher'), (91, 'both')`,
		`INSERT INTO role_grants (role_id, pattern) VALUES (90, 'media.access'), (90, 'media.control'),
			(91, 'media.*'), (91, 'apps.*'), (91, 'net.access')`,
		`DELETE FROM schema_migrations WHERE name = 'schema/0012_apps_grants.sql'`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	got := map[int][]string{}
	rows, err := st.DB().Query(`SELECT role_id, pattern FROM role_grants WHERE role_id IN (90, 91) ORDER BY role_id, pattern`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int
		var p string
		rows.Scan(&id, &p)
		got[id] = append(got[id], p)
	}
	rows.Close()
	if strings.Join(got[90], " ") != "apps.access apps.control" || strings.Join(got[91], " ") != "apps.* net.access" {
		t.Errorf("grants: %v", got)
	}
}
