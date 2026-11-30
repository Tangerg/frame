package sqlite

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/internal/localfile"
	framevalue "github.com/Tangerg/frame/value"
)

type pragmaRequirement struct {
	query string
	want  int
}

const authorityLockSuffix = ".frame-lock"

// Open returns a sealed Store together with an error only when its original
// cleanup is unconfirmed. That Store permits Close and identity diagnostics,
// not database work.
func Open(ctx context.Context, config Config) (result Store, err error) {
	if !config.Admission.Valid() || config.Path == "" || config.Path == memoryDatabase {
		return Store{}, errors.New("sqlite: a file path and the host admission are required")
	}
	path, err := databasePath(config.Path)
	if err != nil {
		return Store{}, err
	}
	lock, err := acquireAuthority(path)
	if err != nil {
		return Store{}, err
	}
	authority := &storeAuthority{
		databaseOwner:        &databaseOwner{lock: lock, onFailure: config.Admission.RequireRecovery},
		admission:            config.Admission,
		owners:               make(map[string]Owner),
		maxRequestBytes:      config.MaxRequestBytes,
		maxSubmissions:       config.MaxSubmissionsPerOwner,
		maxRealmHistoryBytes: config.MaxRealmHistoryBytes,
	}
	store := Store{storeAuthority: authority}
	store.control = Owner{store: authority, id: installationOwnerID}
	defer func() {
		if err != nil {
			err = errors.Join(err, store.Close())
			select {
			case <-store.closeDone:
			default:
				result = store
			}
		}
	}()
	if err := store.resolveLimits(); err != nil {
		return Store{}, err
	}
	owners := slices.SortedFunc(slices.Values(config.Owners), func(a, b OwnerSchema) int { return strings.Compare(a.ID, b.ID) })
	for index := range owners {
		owners[index].Statements = slices.Clone(owners[index].Statements)
	}
	digest, err := store.registerOwners(owners)
	if err != nil {
		return Store{}, err
	}
	expectedShape, err := store.admitSchema(ctx, owners)
	if err != nil {
		return Store{}, fmt.Errorf("sqlite: owner schema: %w", err)
	}
	if err := store.openDatabase(ctx, path); err != nil {
		return Store{}, err
	}
	if err := store.openEpoch(ctx, owners, digest, expectedShape); err != nil {
		return Store{}, err
	}
	return store, nil
}

func (s *storeAuthority) resolveLimits() error {
	var err error
	if s.maxRequestBytes, err = frame.ResolveLimit("request bytes", s.maxRequestBytes, defaultMaxRequestBytes); err != nil {
		return err
	}
	if s.maxSubmissions, err = frame.ResolveLimit("submissions per owner", s.maxSubmissions, defaultMaxSubmissions); err != nil {
		return err
	}
	s.maxRealmHistoryBytes, err = frame.ResolveLimit("realm history bytes", s.maxRealmHistoryBytes, defaultMaxRealmHistoryBytes)
	return err
}

// SQL may contain any comment or statement separator. Structured encoding
// preserves the owner and statement boundaries that grant write authority.
type ownerSchemaIdentity struct {
	ID         string   `json:"id"`
	Statements []string `json:"statements"`
}

func (s *storeAuthority) registerOwners(owners []OwnerSchema) (framevalue.Digest, error) {
	declarations := struct {
		Frame  string
		Owners []ownerSchemaIdentity
	}{Frame: schema}
	for _, owner := range owners {
		if !frame.ValidName(owner.ID) || strings.HasPrefix(owner.ID, reservedOwnerPrefix) || owner.References == nil {
			return framevalue.Digest{}, errors.New("sqlite: owner requires an identity and a reference reader")
		}
		if _, duplicate := s.owners[owner.ID]; duplicate {
			return framevalue.Digest{}, errors.New("sqlite: duplicate owner")
		}
		s.owners[owner.ID] = Owner{store: s, id: owner.ID, references: owner.References, projectInstallation: owner.ProjectInstallation}
		declarations.Owners = append(declarations.Owners, ownerSchemaIdentity{owner.ID, append([]string{}, owner.Statements...)})
	}
	encoded, err := json.Marshal(declarations)
	return framevalue.Hash(encoded), err
}

func databasePath(requested string) (string, error) {
	path, err := filepath.Abs(requested)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), localfile.PrivateDirectoryMode); err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	path = filepath.Join(parent, filepath.Base(path))
	if info, statErr := os.Lstat(path); statErr == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return "", errors.New("sqlite: database must be a regular file")
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", statErr
	}
	return path, nil
}

func (s *storeAuthority) openDatabase(ctx context.Context, path string) error {
	database, err := openDatabase(storeDataSource(path))
	if err != nil {
		return err
	}
	s.db = database
	s.db.SetMaxOpenConns(1)
	s.db.SetMaxIdleConns(1)
	var journal string
	if err := s.db.QueryRowContext(ctx, `PRAGMA journal_mode=WAL`).Scan(&journal); err != nil {
		return err
	}
	if journal != walJournalMode {
		return errors.New("sqlite: wal was not enabled")
	}
	for _, requirement := range []pragmaRequirement{
		{query: "PRAGMA synchronous", want: synchronousFull},
		{query: "PRAGMA read_uncommitted", want: pragmaDisabled},
		{query: "PRAGMA foreign_keys", want: pragmaEnabled},
	} {
		var got int
		if err := s.db.QueryRowContext(ctx, requirement.query).Scan(&got); err != nil {
			return err
		}
		if got != requirement.want {
			return fmt.Errorf("sqlite: %s was not applied", requirement.query)
		}
	}
	return nil
}

func storeDataSource(path string) string {
	filePath := filepath.ToSlash(path)
	if !strings.HasPrefix(filePath, "/") {
		filePath = "/" + filePath
	}
	return (&url.URL{Scheme: "file", Path: filePath}).String() + fmt.Sprintf(
		"?_pragma=foreign_keys(%d)&_pragma=synchronous(%d)&_pragma=read_uncommitted(%d)&_pragma=busy_timeout(%d)",
		pragmaEnabled, synchronousFull, pragmaDisabled, busyTimeout/time.Millisecond,
	)
}

func (s *storeAuthority) openEpoch(ctx context.Context, owners []OwnerSchema, digest, expectedShape framevalue.Digest) error {
	return s.transaction(ctx, func(tx Executor) error {
		actualShape, err := readSchemaShape(ctx, tx)
		if err != nil {
			return err
		}
		if actualShape.IsZero() {
			return s.createSchema(ctx, tx, owners, digest)
		}
		if actualShape != expectedShape {
			return errors.New("sqlite: incompatible database schema; open a fresh data directory")
		}
		return s.resumeEpoch(ctx, tx, digest)
	})
}

func (s *storeAuthority) createSchema(ctx context.Context, tx Executor, owners []OwnerSchema, digest framevalue.Digest) error {
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	var random [24]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	s.id = hex.EncodeToString(random[:])
	s.epoch = 1
	if _, err := tx.ExecContext(ctx, `INSERT INTO frame_meta VALUES(1,?,?,1)`, s.id, digest); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO frame_owners(id) VALUES(?)`, s.control.id); err != nil {
		return err
	}
	for _, owner := range owners {
		for _, statement := range owner.Statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO frame_owners(id) VALUES(?)`, owner.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *storeAuthority) resumeEpoch(ctx context.Context, tx Executor, digest framevalue.Digest) error {
	var storedDigest framevalue.Digest
	if err := tx.QueryRowContext(ctx, `SELECT store_id,schema_digest,epoch FROM frame_meta WHERE singleton=1`).Scan(&s.id, &storedDigest, &s.epoch); err != nil {
		return fmt.Errorf("sqlite: incompatible schema: %w", err)
	}
	if storedDigest != digest {
		return errors.New("sqlite: incompatible owner schema; open a fresh data directory")
	}
	if err := s.validateRegisteredOwners(ctx, tx); err != nil {
		return err
	}
	protection, err := readProtectionSnapshot(ctx, tx)
	if err != nil {
		return err
	}
	recoveryRequired := protection.requiresRecovery()
	for _, owner := range append(slices.Collect(maps.Values(s.owners)), s.control) {
		submissions, err := owner.readSubmissions(ctx, tx)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(submissions, func(record Settlement) bool { return !record.Synchronized }) {
			recoveryRequired = true
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM frame_realm_receipts`); err != nil {
		return err
	}
	s.epoch++
	if _, err := tx.ExecContext(ctx, `UPDATE frame_meta SET epoch=? WHERE singleton=1`, s.epoch); err != nil {
		return err
	}
	if recoveryRequired {
		s.admission.RequireRecovery(ErrIndeterminate)
	}
	return nil
}

func (s *storeAuthority) validateRegisteredOwners(ctx context.Context, tx Reader) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM frame_owners`)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if _, declared := s.owners[id]; !declared && id != s.control.id {
			return errors.New("sqlite: incompatible persisted owner set")
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != len(s.owners)+1 {
		return errors.New("sqlite: incomplete persisted owner set")
	}
	return nil
}
