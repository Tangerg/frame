package runner

import (
	"crypto/rand"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	journalFilename       = "attempts.json"
	temporaryRecordPrefix = ".record-"
	lostWaitReason        = "runner restarted without the original child wait identity"
)

type storedAttempt struct {
	Observation   Observation       `json:"observation"`
	RequestDigest framevalue.Digest `json:"requestDigest"`
	// Only a durable observation may leave the runner as evidence.
	uncommitted bool
}

type journal struct {
	Epoch    uint64                   `json:"epoch"`
	Attempts map[string]storedAttempt `json:"attempts"`
}

// loadJournal reads the attempts of an earlier runner. A child it was still
// waiting for becomes Unknown: no later runner holds that wait identity.
func loadJournal(directory *os.Root, maxAttempts int) (journal, error) {
	data, err := readRecord(directory, journalFilename)
	if errors.Is(err, os.ErrNotExist) {
		return journal{Attempts: make(map[string]storedAttempt)}, nil
	}
	if err != nil {
		return journal{}, err
	}
	var loaded journal
	if err := framevalue.DecodeValue(data, &loaded, "runner journal"); err != nil {
		return journal{}, fmt.Errorf("runner: invalid journal: %w", err)
	}
	if loaded.Attempts == nil || len(loaded.Attempts) > maxAttempts {
		return journal{}, errors.New("runner: incompatible journal")
	}
	for id, attempt := range loaded.Attempts {
		if id != attempt.Observation.AttemptID || attempt.Observation.validate() != nil || attempt.Observation.Epoch > loaded.Epoch || attempt.RequestDigest.Validate() != nil {
			return journal{}, errors.New("runner: invalid attempt record")
		}
		switch attempt.Observation.State {
		case Starting, Running:
			attempt.Observation.State = Unknown
			attempt.Observation.Reason = lostWaitReason
			attempt.Observation.PID = 0
			loaded.Attempts[id] = attempt
		case Exited, Unknown:
		default:
			return journal{}, errors.New("runner: invalid attempt state")
		}
	}
	return loaded, nil
}

func (s *Server) persist() error {
	projection := journal{Epoch: s.journal.Epoch, Attempts: make(map[string]storedAttempt, len(s.journal.Attempts))}
	for id, item := range s.journal.Attempts {
		if item.Observation.State == NotCreated {
			// A refused launch stays replayable without occupying an active slot.
			if err := s.storeReceipt(item); err != nil {
				return err
			}
			continue
		}
		item.uncommitted = false
		projection.Attempts[id] = item
	}
	if err := storeRecord(s.directory, journalFilename, projection); err != nil {
		return err
	}
	s.journal = projection
	return nil
}

func readRecord(directory *os.Root, path string) ([]byte, error) {
	file, info, err := localfile.OpenRegularIn(directory, path)
	if err != nil {
		return nil, err
	}
	// storeRecord replaces an immutable record by rename. Changes to the
	// opened file itself cannot be part of a legitimate commit.
	data, err := boundedio.ReadAll(file, info.Size(), info.Size())
	if err == nil && int64(len(data)) != info.Size() {
		err = io.ErrUnexpectedEOF
	}
	return data, errors.Join(err, file.Close())
}

func storeRecord(directory *os.Root, path string, value any) (err error) {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	name := filepath.Join(filepath.Dir(path), temporaryRecordPrefix+rand.Text())
	file, err := directory.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, localfile.PrivateFileMode)
	if err != nil {
		return err
	}
	defer func() {
		if cleanupErr := directory.Remove(name); !errors.Is(cleanupErr, os.ErrNotExist) {
			err = errors.Join(err, cleanupErr)
		}
	}()
	if _, err := file.Write(data); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return commitRecord(directory, name, path)
}
