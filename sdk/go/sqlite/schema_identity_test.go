package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestStoreSchemaIdentityComparesInstalledLayoutAndOwnerGrants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owners.db")
	references := func(context.Context, Reader, framehost.InstallationID) ([]value.Digest, error) {
		return nil, nil
	}
	const left = `CREATE TABLE left_facts(value TEXT CHECK(value <> 'two  spaces'))`
	const formattedLeft = `CREATE TABLE left_facts (
		-- Keep the business predicate.
		value TEXT CHECK (
			value <> 'two  spaces'
		)
	)`
	const right = `CREATE TABLE right_facts (value TEXT)`
	a := OwnerSchema{ID: "a", References: references}
	b := OwnerSchema{ID: "b", References: references}
	a.Statements = []string{left, `INSERT INTO left_facts VALUES('original')`}
	b.Statements = []string{right}
	original, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), Owners: []OwnerSchema{a, b}})
	if err != nil {
		t.Fatal(err)
	}
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}

	a.Statements = []string{formattedLeft, `INSERT INTO left_facts VALUES('new seed')`}
	reopened, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), Owners: []OwnerSchema{b, a}})
	if err != nil {
		t.Fatalf("layout or bootstrap source changed the schema identity: %v", err)
	}
	if err := reopened.Read(t.Context(), func(tx Reader) error {
		var fact string
		if err := tx.QueryRowContext(t.Context(), `SELECT value FROM left_facts`).Scan(&fact); err != nil {
			return err
		}
		if fact != "original" {
			t.Errorf("reopening replayed initialization: %q", fact)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	changed := a
	changed.Statements = []string{strings.ReplaceAll(formattedLeft, "two  spaces", "two spaces")}
	swappedA, swappedB := a, b
	swappedA.Statements, swappedB.Statements = b.Statements, a.Statements
	for _, test := range []struct {
		name   string
		owners []OwnerSchema
	}{
		{"changed literal", []OwnerSchema{changed, b}},
		{"reassigned tables", []OwnerSchema{swappedA, swappedB}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), Owners: test.owners})
			if err == nil {
				_ = store.Close()
				t.Fatal("incompatible schema was admitted")
			}
		})
	}
}
