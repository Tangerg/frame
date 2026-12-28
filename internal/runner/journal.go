package runner

import (
	"crypto/rand"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	journalFilename       = "attempts.json"
	temporaryRecordPrefix = ".record-"
	lostWaitReason        = "the runner was restarted before the process ended"
)

type storedAttempt struct {
	Observation   Observation       `json:"observation"`
	RequestDigest framevalue.Digest `json:"requestDigest"`
	uncommitted   bool
}

type journal struct {
	Epoch    uint64                   `json:"epoch"`
	Attempts map[string]storedAttempt `json:"attempts"`
}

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
		return journal{}, err
	}
	if len(loaded.Attempts) > maxAttempts {
		return journal{}, fmt.Errorf("%w: %d attempts exceed the limit of %d", frame.ErrCapacity, len(loaded.Attempts), maxAttempts)
	}
	for id, attempt := range loaded.Attempts {
		if id != attempt.Observation.AttemptID || attempt.Observation.validate() != nil || attempt.Observation.Epoch > loaded.Epoch || attempt.RequestDigest.Validate() != nil {
			return journal{}, fmt.Errorf("the record of attempt %s is damaged", id)
		}
		switch attempt.Observation.State {
		case Starting, Running:
			attempt.Observation.State = Unknown
			attempt.Observation.Reason = lostWaitReason
			attempt.Observation.PID = 0
			loaded.Attempts[id] = attempt
		case Exited, Unknown:
		default:
			return journal{}, fmt.Errorf("the record of attempt %s has the state %s", id, attempt.Observation.State)
		}
	}
	return loaded, nil
}

func (s *Server) persistLocked() error {
	projection := journal{Epoch: s.journal.Epoch, Attempts: make(map[string]storedAttempt, len(s.journal.Attempts))}
	for id, item := range s.journal.Attempts {
		if item.Observation.State == NotCreated {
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
	data, err := boundedio.ReadAll(file, info.Size(), info.Size())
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
