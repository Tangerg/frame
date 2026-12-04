// Command frame-migrate upgrades one historical evidence format on a closed SQLite backup.
package main

import (
	"bytes"
	"database/sql"
	"embed"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
	_ "modernc.org/sqlite"
)

//go:embed *.sql
var schemaChanges embed.FS

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: frame-migrate <use-release-proof|attempt-acknowledgement|attempt-root> <closed-database-copy>")
		os.Exit(2)
	}
	if err := migrate(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func migrate(name, path string) (err error) {
	var apply func(*sql.Tx) error
	switch name {
	case "attempt-root":
		apply = rootAttempts
	case "use-release-proof", "attempt-acknowledgement":
		script, err := schemaChanges.ReadFile(name + ".sql")
		if err != nil {
			return err
		}
		apply = func(tx *sql.Tx) error { _, err := tx.Exec(string(script)); return err }
	default:
		return fmt.Errorf("unknown migration %q", name)
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	location := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_txlock=immediate"}
	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if rollback := tx.Rollback(); !errors.Is(rollback, sql.ErrTxDone) {
			err = errors.Join(err, rollback)
		}
	}()
	if err := apply(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func rootAttempts(tx *sql.Tx) error {
	const records = "SELECT id,request,request_digest FROM frame_attempts "
	row := tx.QueryRow(records + "ORDER BY id LIMIT 1")
	for {
		var id string
		var raw []byte
		var digest value.Digest
		err := row.Scan(&id, &raw, &digest)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if value.Hash(raw) != digest {
			return fmt.Errorf("attempt %q: original request digest mismatch", id)
		}
		updated, err := rootedRequest(id, raw)
		if err != nil {
			return fmt.Errorf("attempt %q: %w", id, err)
		}
		if !bytes.Equal(raw, updated) {
			if _, err := tx.Exec("UPDATE frame_attempts SET request=?, request_digest=? WHERE id=?", updated, value.Hash(updated), id); err != nil {
				return err
			}
		}
		row = tx.QueryRow(records+"WHERE id>? ORDER BY id LIMIT 1", id)
	}
}

func rootedRequest(id string, raw []byte) ([]byte, error) {
	var original struct {
		host.Attempt
		Graph    jsontext.Value `json:"binding"`
		Bindings jsontext.Value `json:"units"`
	}
	strict := json.RejectUnknownMembers(true)
	if err := json.Unmarshal(raw, &original, strict); err != nil {
		return nil, err
	}
	attempt := original.Attempt
	var previous host.BindingSnapshot
	if original.Graph != nil {
		if original.Bindings != nil {
			return nil, errors.New("mixed request formats")
		}
		if err := json.Unmarshal(original.Graph, &previous, strict); err != nil {
			return nil, err
		}
		if err := previous.Validate(); err != nil {
			return nil, err
		}
		if !previous.Selection.IsZero() {
			return nil, errors.New("original request retains an independent selection")
		}
		attempt.Units = previous.Units
	} else if err := json.Unmarshal(original.Bindings, &attempt.Units, strict); err != nil {
		return nil, err
	}
	if err := attempt.Validate(); err != nil {
		return nil, err
	}
	if attempt.ID != id {
		return nil, errors.New("request identity mismatch")
	}
	for _, unit := range previous.UnitRoots {
		if unit != attempt.Source {
			return nil, errors.New("unit root disagrees with the original source")
		}
	}
	for _, export := range previous.Roots {
		if export.UnitRef != attempt.Source {
			return nil, errors.New("export root disagrees with the original source")
		}
	}
	return json.Marshal(attempt)
}
