// Package sqlite owns the single-authority durable submission and execution
// boundaries. Applications retain ownership of their business tables.
package sqlite

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

var (
	ErrConflict          = errors.New("sqlite: submission identity conflict")
	ErrEvidenceExpired   = errors.New("sqlite: settlement evidence expired")
	ErrIndeterminate     = errors.New("sqlite: submission settlement is indeterminate")
	ErrUnsettled         = errors.New("sqlite: submission is not settled and synchronized")
	ErrUnknownSubmission = errors.New("sqlite: submission was not issued by this owner")
)

const (
	defaultMaxRequestBytes      = 1 << 20
	defaultMaxSubmissions       = 4096
	defaultMaxRealmHistoryBytes = 256 << 20
	// Frame's own submission owners live in this namespace; application
	// owners cannot claim it.
	reservedOwnerPrefix = "frame."
	// Write-ahead logging lets readers proceed beside the single writer.
	walJournalMode      = "wal"
	installationOwnerID = reservedOwnerPrefix + "installations"
	synchronousFull     = 2
	pragmaEnabled       = 1
	pragmaDisabled      = 0
)

type Reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *Row
}

type Executor interface {
	Reader
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// OwnerSchema is a trusted application integration, never a plugin callback.
// References reads the owner's authoritative business facts in the supplied
// current transaction; Frame does not mirror those facts in a reference ledger.
type OwnerSchema struct {
	ID         string
	Statements []string
	References func(context.Context, Reader, framehost.InstallationID) ([]framevalue.Digest, error)
	// ReclaimSettledOnCapacity allows a new reservation to retire synchronized,
	// unpinned receipts in the same transaction when this owner's ledger is full.
	ReclaimSettledOnCapacity bool
	// ProjectInstallation writes this owner's projection in the original
	// installation transaction, without authority over Frame's state.
	ProjectInstallation func(context.Context, Executor, framehost.InstallationChange) error
}

type Config struct {
	Path                   string
	Admission              framehost.Admission
	Owners                 []OwnerSchema
	MaxRequestBytes        int
	MaxSubmissionsPerOwner int
	MaxRealmHistoryBytes   int64
}

// Store is a value handle. Passing it to a Host or driver captures the original
// authority rather than a caller-owned variable that can later be rebound.
type Store struct{ *storeAuthority }

// Valid reports whether the handle names an opened store; the zero Store does not.
func (s Store) Valid() bool { return s.storeAuthority != nil }

// Issued capabilities retain this authority, never a caller-owned Store handle.
type storeAuthority struct {
	*databaseOwner
	admission            framehost.Admission
	id                   string
	epoch                uint64
	owners               map[string]Owner
	control              Owner
	maxRequestBytes      int
	maxSubmissions       int
	maxRealmHistoryBytes int64
}

// Owner is a value capability for an admitted schema. Copies keep that original
// authority even when a caller reassigns its handle after registering it.
type Owner struct {
	store               *storeAuthority
	id                  string
	reclaimOnCapacity   bool
	references          func(context.Context, Reader, framehost.InstallationID) ([]framevalue.Digest, error)
	schema              schemaWriteSet
	projectInstallation func(context.Context, Executor, framehost.InstallationChange) error
}

// Each generated column follows the wire member owned by its request type.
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
  epoch INTEGER NOT NULL CHECK(epoch>0),
  realm_history_bytes INTEGER NOT NULL DEFAULT 0 CHECK(typeof(realm_history_bytes)='integer' AND realm_history_bytes>=0)
);
CREATE TABLE frame_owners (
  id TEXT PRIMARY KEY,
  write_set BLOB NOT NULL,
  next_sequence INTEGER NOT NULL DEFAULT 0 CHECK(next_sequence>=0),
  compacted_through INTEGER NOT NULL DEFAULT 0 CHECK(compacted_through BETWEEN 0 AND next_sequence),
  retained_submissions INTEGER NOT NULL DEFAULT 0 CHECK(retained_submissions>=0)
) STRICT;
CREATE TABLE frame_submissions (
  owner_id TEXT NOT NULL REFERENCES frame_owners(id),
  sequence INTEGER NOT NULL CHECK(sequence>0),
  digest TEXT NOT NULL,
  request BLOB NOT NULL,
  state TEXT NOT NULL CHECK(state IN (` + sqlStrings(submissionPrepared, submissionCommitted, submissionNotCommitted, submissionCommittedSynchronized, submissionNotCommittedSynchronized) + `)),
  evidence BLOB,
  CHECK(state IN (` + sqlStrings(submissionCommitted, submissionCommittedSynchronized) + `) OR evidence IS NULL),
  PRIMARY KEY(owner_id,sequence)
) STRICT;
CREATE TRIGGER frame_submission_insert AFTER INSERT ON frame_submissions BEGIN
  UPDATE frame_owners SET retained_submissions=retained_submissions+1 WHERE id=NEW.owner_id;
END;
CREATE TRIGGER frame_submission_delete AFTER DELETE ON frame_submissions BEGIN
  UPDATE frame_owners SET retained_submissions=retained_submissions-1 WHERE id=OLD.owner_id;
END;
CREATE TRIGGER frame_submission_address BEFORE UPDATE OF owner_id,sequence ON frame_submissions
WHEN OLD.owner_id<>NEW.owner_id OR OLD.sequence<>NEW.sequence BEGIN
  SELECT RAISE(ABORT,'submission address is immutable');
END;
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
  record BLOB NOT NULL
);
CREATE TABLE frame_use_approvals (
  id TEXT PRIMARY KEY,
  request BLOB NOT NULL,
  realm TEXT GENERATED ALWAYS AS (json_extract(CAST(request AS TEXT),'` + useRealmPath + `')) VIRTUAL NOT NULL,
  execution_id TEXT GENERATED ALWAYS AS (json_extract(CAST(request AS TEXT),'` + useExecutionPath + `')) VIRTUAL NOT NULL,
  request_digest TEXT NOT NULL,
  proof BLOB
);
CREATE INDEX frame_uses_by_execution ON frame_use_approvals(execution_id,id);
CREATE INDEX frame_open_uses_by_realm ON frame_use_approvals(realm,id) WHERE proof IS NULL;
CREATE TABLE frame_use_instances (
  instance_id TEXT NOT NULL,
  use_id TEXT NOT NULL REFERENCES frame_use_approvals(id) ON DELETE CASCADE,
  PRIMARY KEY(instance_id,use_id)
) WITHOUT ROWID;
CREATE TRIGGER frame_use_instances_insert AFTER INSERT ON frame_use_approvals BEGIN
  INSERT INTO frame_use_instances(instance_id,use_id)
  SELECT value,NEW.id FROM json_each(CAST(NEW.request AS TEXT),'` + useInstancesPath + `');
END;
CREATE TRIGGER frame_use_original BEFORE UPDATE OF id,request ON frame_use_approvals
WHEN OLD.id<>NEW.id OR OLD.request<>NEW.request BEGIN
  SELECT RAISE(ABORT,'use approval is immutable');
END;
CREATE TABLE frame_realms (
  id TEXT NOT NULL PRIMARY KEY,
  operation_id TEXT NOT NULL UNIQUE,
  resume_verifier TEXT NOT NULL,
  destroyed INTEGER NOT NULL DEFAULT 0 CHECK(destroyed IN (0,1)),
  history_bytes INTEGER GENERATED ALWAYS AS (
    length(CAST(id AS BLOB))+length(CAST(operation_id AS BLOB))+length(CAST(resume_verifier AS BLOB))
  ) VIRTUAL
);
CREATE TABLE frame_exit_proofs (
  attempt_id TEXT NOT NULL REFERENCES frame_attempts(id),
  scope TEXT NOT NULL,
  proof_id TEXT NOT NULL,
  evidence BLOB NOT NULL,
  PRIMARY KEY(attempt_id,proof_id),
  UNIQUE(attempt_id,scope)
);
` + realmReceiptSchema + realmHistoryTriggers("frame_realms") + realmHistoryTriggers("frame_realm_receipts")

// sqlStrings renders closed state values as an SQL list; the values are
// package constants, never caller input.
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
	for _, statement := range statements {
		if _, err := database.ExecContext(ctx, statement); err != nil {
			return framevalue.Digest{}, err
		}
	}
	return readSchemaShape(ctx, database)
}

// schemaObject records the installed catalog definition and its ownership name.
type schemaObject struct {
	Type  string   `json:"type"`
	Name  string   `json:"name"`
	Table string   `json:"table"`
	SQL   []string `json:"sql"`
}

func readSchemaShape(ctx context.Context, executor interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (framevalue.Digest, error) {
	rows, err := executor.QueryContext(ctx, `SELECT type,name,tbl_name,sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT GLOB 'sqlite_*' ORDER BY type,name`)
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

// BindHost captures the issued Store even when the caller supplied a pointer
// to a replaceable handle.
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
		return Owner{}, frame.ErrInvalid
	}
	owner, ok := s.owners[id]
	if !ok {
		return Owner{}, fmt.Errorf("sqlite: required owner %q is unavailable", id)
	}
	return owner, nil
}

func (o Owner) ID() string { return o.id }

// UseOwner binds retention reads to this Store and owner.
func (o Owner) UseOwner() framehost.UseOwner {
	return framehost.UseOwner{ID: o.id, Held: o.Held}
}

// Held starts a new read after admission. It must not be called from an owner
// mutation callback; that callback already has the current transaction.
func (o Owner) Held(ctx context.Context, installation framehost.InstallationID) ([]framevalue.Digest, error) {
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

// Admission is the gate every Store transaction enters. A Host composed with
// this Store as its Durable admits through the same gate.
func (s Store) Admission() framehost.Admission {
	if !s.Valid() {
		return framehost.Admission{}
	}
	return s.admission
}

// Recovery and diagnostics may read without reopening admission. Mutations
// require an Owner so they cannot bypass the recovery barrier.
func (s *storeAuthority) Read(ctx context.Context, query func(Reader) error) error {
	_, err := s.transact(ctx, readTransaction, func(tx Executor) error { return query(readAccess{access: tx}) }, nil)
	return err
}
