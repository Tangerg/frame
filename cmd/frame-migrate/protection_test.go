package main

import (
	"bytes"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOfflineProtectionMigrations(t *testing.T) {
	for _, tc := range []struct {
		table, migration string
		proofs           map[string][]byte
	}{
		{"frame_use_approvals", "use-release-proof", map[string][]byte{
			"approved": nil,
			"released": []byte(`{"host":{"closeId":7}}`),
		}},
		{"frame_attempts", "attempt-acknowledgement", map[string][]byte{
			"approved": nil,
			"handoff":  []byte(`{"attemptId":"handoff","realm":"worker","exitId":"exit","kind":"exited","evidence":"b2s="}`),
			"released": []byte(`{"attemptId":"released","realm":"worker","exitId":"exit","kind":"exited","evidence":"b2s="}`),
		}},
	} {
		t.Run(tc.migration, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "backup.db")
			open := func() *sql.DB {
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				db.SetMaxOpenConns(1)
				t.Cleanup(func() {
					if err := db.Close(); err != nil {
						t.Error(err)
					}
				})
				return db
			}
			db := open()
			convert := func() error {
				t.Helper()
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				err := migrate(tc.migration, path)
				db = open()
				return err
			}
			ctx := t.Context()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec("CREATE TABLE " + tc.table + " (id TEXT PRIMARY KEY,state TEXT NOT NULL,proof BLOB)")
			exec("CREATE INDEX " + tc.table + "_by_state ON " + tc.table + "(state,id)")
			insert := "INSERT INTO " + tc.table + "(id,state,proof) VALUES(?,?,?)"
			for state, proof := range tc.proofs {
				exec(insert, state, state, proof)
			}
			exec(insert, "broken", "released", nil)
			if err := convert(); err == nil {
				t.Fatal("converted a release without original evidence")
			}
			exec("DELETE FROM " + tc.table + " WHERE state='released' AND id='broken'")
			if err := convert(); err != nil {
				t.Fatal(err)
			}
			for state, want := range tc.proofs {
				var stored []byte
				if err := db.QueryRowContext(ctx, "SELECT proof FROM "+tc.table+" WHERE id=?", state).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if (stored == nil) != (want == nil) || !bytes.Equal(stored, want) {
					t.Errorf("%s proof = %q, want %q", state, stored, want)
				}
			}
			if tc.table == "frame_attempts" {
				var acknowledged string
				if err := db.QueryRowContext(ctx, `SELECT group_concat(id) FROM frame_attempts WHERE acknowledged=1`).Scan(&acknowledged); err != nil || acknowledged != "released" {
					t.Fatalf("acknowledged attempts = %q, %v", acknowledged, err)
				}
			}
		})
	}
}
