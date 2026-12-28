// Package sqlite stores installations, execution protection and submissions in
// one SQLite file, in which applications also keep their own tables.
package sqlite

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

var (
	ErrConflict          = errors.New("sqlite: the ID is already used for a different request")
	ErrEvidenceExpired   = errors.New("sqlite: the submission is settled and no longer stored")
	ErrIndeterminate     = errors.New("sqlite: the result of a commit is unknown")
	ErrUnsettled         = errors.New("sqlite: a submission is not settled or its evidence is retained")
	ErrUnknownSubmission = errors.New("sqlite: the owner has no such submission")
)

const (
	defaultMaxRequestBytes = 1 << 20
	defaultMaxSubmissions  = 4096
	walJournalMode         = "wal"
	synchronousFull        = 2
	pragmaEnabled          = 1
	pragmaDisabled         = 0
)

type Reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *Row
}

type Executor interface {
	Reader
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// OwnerSchema adds the tables of an application. References reads which
// releases of an installation its rows still need.
type OwnerSchema struct {
	ID         string
	Statements []string
	References func(context.Context, Reader, frame.InstallationID) ([]framevalue.Digest, error)
	// ReclaimSettledOnCapacity lets a full ledger drop settled submissions that
	// nobody holds.
	ReclaimSettledOnCapacity bool
	// ProjectInstallation writes the application's view of an installation
	// change in the same transaction.
	ProjectInstallation func(context.Context, Executor, framehost.InstallationChange) error
}

type Config struct {
	Path                   string
	Admission              framehost.Admission
	Owners                 []OwnerSchema
	MaxRequestBytes        int
	MaxSubmissionsPerOwner int
}

// Store is the storage of one Host. Only one process can have its file open.
type Store struct{ *storeAuthority }

func (s Store) Valid() bool { return s.storeAuthority != nil }

func (s *storeAuthority) admitSize(subject string, data []byte) error {
	if len(data) > s.maxRequestBytes {
		return fmt.Errorf("%w: %s has %d bytes; MaxRequestBytes is %d", frame.ErrCapacity, subject, len(data), s.maxRequestBytes)
	}
	return nil
}

func (s *storeAuthority) admitEpoch(epoch uint64) error {
	if epoch != s.epoch {
		return fmt.Errorf("%w: the request belongs to epoch %d, but the database is at epoch %d", framehost.ErrFenced, epoch, s.epoch)
	}
	return nil
}

type storeAuthority struct {
	*databaseOwner
	admission       framehost.Admission
	id              string
	epoch           uint64
	owners          map[string]Owner
	maxRequestBytes int
	maxSubmissions  int
}

// Owner gives an application access to its own tables and submissions.
type Owner struct {
	store               *storeAuthority
	id                  string
	reclaimOnCapacity   bool
	references          func(context.Context, Reader, frame.InstallationID) ([]framevalue.Digest, error)
	schema              schemaWriteSet
	projectInstallation func(context.Context, Executor, framehost.InstallationChange) error
}

var (
	attemptRealmPath = "$." + wireMember[framehost.Attempt]("Realm")
	attemptUnitsPath = "$." + wireMember[framehost.Attempt]("Units")
	useRealmPath     = "$." + wireMember[framehost.UseApproval]("Realm")
	useExecutionPath = "$." + wireMember[framehost.UseApproval]("ExecutionID")
	useInstancesPath = "$." + wireMember[framehost.UseApproval]("Instances")
	useUnitsPath     = "$." + wireMember[framehost.UseApproval]("Binding") + "." + wireMember[framehost.BindingSnapshot]("Units")
)

func wireMember[T any](goName string) string {
	for _, field := range framevalue.Fields(reflect.TypeFor[T]()) {
		if field.GoName == goName {
			return field.Name
		}
	}
	panic(fmt.Sprintf("sqlite: %T has no wire member for %s", *new(T), goName))
}

var schema = `
CREATE TABLE frame_meta (
  singleton INTEGER PRIMARY KEY CHECK(singleton=1),
  store_id TEXT NOT NULL,
  epoch INTEGER NOT NULL CHECK(epoch>0)
);
CREATE TABLE frame_owners (
  id TEXT PRIMARY KEY,
  write_set BLOB NOT NULL,
  issued_through INTEGER NOT NULL DEFAULT 0,
  compacted_through INTEGER NOT NULL DEFAULT 0 CHECK(compacted_through BETWEEN 0 AND issued_through)
) STRICT;
CREATE TABLE frame_submissions (
  owner_id TEXT NOT NULL REFERENCES frame_owners(id),
  sequence INTEGER NOT NULL CHECK(sequence>0),
  digest TEXT NOT NULL,
  request BLOB NOT NULL,
  state TEXT NOT NULL CHECK(state IN (` + sqlStrings(submissionPrepared, submissionCommitted, submissionNotCommitted) + `)),
  evidence BLOB,
  CHECK(state='` + string(submissionCommitted) + `' OR evidence IS NULL),
  PRIMARY KEY(owner_id,sequence)
) STRICT;
CREATE TABLE frame_evidence_references (
  owner_id TEXT NOT NULL,
  sequence INTEGER NOT NULL,
  holder TEXT NOT NULL,
  PRIMARY KEY(owner_id,sequence,holder),
  FOREIGN KEY(owner_id,sequence) REFERENCES frame_submissions(owner_id,sequence)
);
CREATE TABLE frame_attempts (
  id TEXT PRIMARY KEY,
  request BLOB NOT NULL,
  realm TEXT GENERATED ALWAYS AS (json_extract(CAST(request AS TEXT),'` + attemptRealmPath + `')) VIRTUAL NOT NULL,
  request_digest TEXT NOT NULL,
  proof BLOB,
  acknowledged INTEGER NOT NULL DEFAULT 0 CHECK(acknowledged IN (0,1) AND (acknowledged=0 OR proof IS NOT NULL))
);
CREATE INDEX frame_open_attempts_by_realm ON frame_attempts(realm,id) WHERE proof IS NULL;
CREATE INDEX frame_attempts_by_realm ON frame_attempts(realm,id);
CREATE INDEX frame_pending_attempts ON frame_attempts(id) WHERE acknowledged=0;
CREATE TABLE frame_installations (
  id TEXT PRIMARY KEY,
  release TEXT NOT NULL,
  configuration BLOB NOT NULL,
  enabled INTEGER NOT NULL CHECK(enabled IN (0,1))
) STRICT;
CREATE TABLE frame_use_approvals (
  id TEXT PRIMARY KEY,
  request BLOB NOT NULL,
  realm TEXT GENERATED ALWAYS AS (json_extract(CAST(request AS TEXT),'` + useRealmPath + `')) VIRTUAL NOT NULL,
  execution_id TEXT GENERATED ALWAYS AS (json_extract(CAST(request AS TEXT),'` + useExecutionPath + `')) VIRTUAL NOT NULL,
  request_digest TEXT NOT NULL,
  proof BLOB
);
CREATE INDEX frame_uses_by_execution ON frame_use_approvals(execution_id,id);
CREATE INDEX frame_open_uses_by_execution ON frame_use_approvals(execution_id) WHERE proof IS NULL;
CREATE TABLE frame_use_instances (
  instance_id TEXT NOT NULL,
  use_id TEXT NOT NULL REFERENCES frame_use_approvals(id) ON DELETE CASCADE,
  PRIMARY KEY(instance_id,use_id)
) WITHOUT ROWID;
CREATE TRIGGER frame_use_instances_insert AFTER INSERT ON frame_use_approvals BEGIN
  INSERT INTO frame_use_instances(instance_id,use_id)
  SELECT value,NEW.id FROM json_each(CAST(NEW.request AS TEXT),'` + useInstancesPath + `');
END;
CREATE TABLE frame_realms (
  id TEXT NOT NULL PRIMARY KEY,
  operation_id TEXT NOT NULL UNIQUE,
  resume_verifier TEXT NOT NULL,
  destroyed INTEGER NOT NULL DEFAULT 0 CHECK(destroyed IN (0,1))
);
`

func sqlStrings[T ~string](values ...T) string {
	return strings.Join(lo.Map(values, func(value T, _ int) string { return "'" + string(value) + "'" }), ",")
}

func schemaShape(ctx context.Context, statements []string) (framevalue.Digest, error) {
	database, err := openDatabase(memoryDatabase)
	if err != nil {
		return framevalue.Digest{}, err
	}
	defer database.Close()
	database.SetMaxOpenConns(1)
	for index, statement := range statements {
		if _, err := database.ExecContext(ctx, statement); err != nil {
			return framevalue.Digest{}, statementError(index, statement, err)
		}
	}
	return readSchemaShape(ctx, database)
}

type schemaObject struct {
	Type  string   `json:"type"`
	Name  string   `json:"name"`
	Table string   `json:"table"`
	SQL   []string `json:"sql"`
}

type rowsQuery interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func readSchemaShape(ctx context.Context, database rowsQuery) (framevalue.Digest, error) {
	rows, err := database.QueryContext(ctx, `SELECT type,name,tbl_name,sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT GLOB 'sqlite_*' ORDER BY type,name`)
	if err != nil {
		return framevalue.Digest{}, err
	}
	defer rows.Close()
	var objects []schemaObject
	for rows.Next() {
		var object schemaObject
		var statement string
		if err := rows.Scan(&object.Type, &object.Name, &object.Table, &statement); err != nil {
			return framevalue.Digest{}, err
		}
		object.SQL = schemaLayout(statement)
		objects = append(objects, object)
	}
	if err := rows.Err(); err != nil {
		return framevalue.Digest{}, err
	}
	if len(objects) == 0 {
		return framevalue.Digest{}, nil
	}
	data, err := json.Marshal(objects)
	if err != nil {
		return framevalue.Digest{}, err
	}
	return framevalue.Hash(data), nil
}

var _ framehost.Durable = Store{}

func (s Store) BindHost() (framehost.Admission, framehost.Durable) { return s.Admission(), s }

func (s Store) ID() string {
	if !s.Valid() {
		return ""
	}
	return s.id
}

func (s Store) Epoch() uint64 {
	if !s.Valid() {
		return 0
	}
	return s.epoch
}

func (s *storeAuthority) Owner(id string) (Owner, error) {
	if s == nil {
		return Owner{}, fmt.Errorf("%w: the Store is empty", frame.ErrInvalid)
	}
	owner, ok := s.owners[id]
	if !ok {
		return Owner{}, fmt.Errorf("sqlite: Config.Owners has no owner %q", id)
	}
	return owner, nil
}

func (o Owner) ID() string { return o.id }

func (o Owner) UseOwner() framehost.UseOwner {
	return framehost.UseOwner{ID: o.id, Held: o.Held}
}

// Held reads in a transaction of its own. Do not call it from a callback that
// already has one.
func (o Owner) Held(ctx context.Context, installation frame.InstallationID) ([]framevalue.Digest, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	var dependencies []framevalue.Digest
	err := o.store.Read(ctx, func(tx Reader) error {
		var err error
		dependencies, err = o.references(ctx, tx, installation)
		return err
	})
	return dependencies, err
}

// Admission is the gate that changes to the Store enter. A Host on this Store
// uses the same one.
func (s Store) Admission() framehost.Admission {
	if !s.Valid() {
		return framehost.Admission{}
	}
	return s.admission
}

// Read also works while recovery is required. Changes need an Owner.
func (s *storeAuthority) Read(ctx context.Context, query func(Reader) error) error {
	_, err := s.transact(ctx, readTransaction, func(tx *transactionAccess) error { return query(readAccess{access: tx}) }, nil)
	return err
}
