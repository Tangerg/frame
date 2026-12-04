package main

import (
	"bytes"
	"database/sql"
	json "encoding/json/v2"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestClosedBackupKeepsOriginalHandoffAndRollsBackConflicts(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.db")
	openStore := func() sqlite.Store {
		t.Helper()
		s, err := sqlite.Open(ctx, sqlite.Config{Path: path, Admission: host.NewAdmission()})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := openStore()
	source := host.UnitRef{InstallationID: "author", Release: value.Hash(nil), UnitID: "view"}
	a := host.Attempt{ID: "a", Epoch: s.Epoch(), Source: source, Units: []host.UnitBinding{{Source: source, Configuration: value.Hash(nil)}}, Realm: "window", Profile: host.BrowserJS, Scope: "app", ScopeGeneration: 1, Generation: 1}
	if _, err := s.RecordAttempt(ctx, a); err != nil {
		t.Fatal(err)
	}
	proof := a.LocalExit("not-started", "original")
	if err := s.AcceptExit(ctx, proof); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	legacy := func(id string, graph host.BindingSnapshot) []byte {
		t.Helper()
		encoded, err := json.Marshal(map[string]any{
			"id": id, "epoch": a.Epoch, "source": a.Source, "binding": graph, "realm": a.Realm,
			"profile": a.Profile, "scope": a.Scope, "scopeGeneration": a.ScopeGeneration, "generation": a.Generation,
		})
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	first := legacy(a.ID, a.Binding())
	if _, err := db.Exec("UPDATE frame_attempts SET request=?,request_digest=? WHERE id=?", first, value.Hash(first), a.ID); err != nil {
		t.Fatal(err)
	}
	foreign := source
	foreign.UnitID = "other"
	wider := a.Binding()
	wider.UnitRoots = append(wider.UnitRoots, foreign)
	wider.Units = append(wider.Units, host.UnitBinding{Source: foreign, Configuration: value.Hash(nil)})
	second := legacy("b", wider)
	if _, err := db.Exec("INSERT INTO frame_attempts(id, request, request_digest) VALUES(?,?,?)", "b", second, value.Hash(second)); err != nil {
		t.Fatal(err)
	}
	if err := migrate("attempt-root", path); err == nil {
		t.Fatal("converted independent roots")
	}
	var unchanged []byte
	if err := db.QueryRow("SELECT request FROM frame_attempts WHERE id=?", a.ID).Scan(&unchanged); err != nil || !bytes.Equal(unchanged, first) {
		t.Fatalf("failed conversion changed the first approval: %s, %v", unchanged, err)
	}
	second = legacy("b", a.Binding())
	if _, err := db.Exec("UPDATE frame_attempts SET request=?, request_digest=? WHERE id='b'", second, value.Hash(second)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrate("attempt-root", path); err != nil {
			t.Fatal(err)
		}
	}

	reopened := openStore()
	defer reopened.Close()
	record, err := reopened.Attempt(ctx, a.ID)
	if err != nil || !record.ExitProven() || record.State() != host.AttemptHandoff || !bytes.Equal(record.Proof.Evidence, proof.Evidence) {
		t.Fatalf("original handoff: %+v %v", record, err)
	}
	if err := reopened.SettleAttempt(ctx, a, proof); err != nil {
		t.Fatalf("original request failed byte-exact settlement: %v", err)
	}
	dependencies, err := reopened.ExecutionDependencies(ctx)
	if err != nil || len(dependencies) != 1 || dependencies[0] != source.ReleaseRef {
		t.Fatalf("other approval lost protection: %+v %v", dependencies, err)
	}
}
