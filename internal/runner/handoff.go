package runner

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type ExitReceipt struct {
	AttemptRef
	ProofID string `json:"proofId"`
	State   State  `json:"state"`
}

func (o Observation) ExitReceipt() (ExitReceipt, error) {
	if err := o.validate(); err != nil {
		return ExitReceipt{}, errors.Join(ErrUnknown, err)
	}
	receipt := ExitReceipt{AttemptRef: o.AttemptRef, ProofID: o.ProofID, State: o.State}
	if err := receipt.Validate(); err != nil {
		return ExitReceipt{}, errors.Join(ErrUnknown, err)
	}
	return receipt, nil
}

func (receipt ExitReceipt) Validate() error {
	if receipt.State != Exited && receipt.State != NotCreated {
		return fmt.Errorf("%w: the exit receipt of the attempt %s has the state %q", frame.ErrInvalid, receipt.AttemptID, receipt.State)
	}
	return cmp.Or(receipt.AttemptRef.Validate(), frame.ValidateName("proof ID", receipt.ProofID))
}
func (receipt ExitReceipt) matches(o Observation) bool {
	return o.AttemptRef == receipt.AttemptRef && o.State == receipt.State && o.ProofID == receipt.ProofID
}

const receiptDirectory = "exit-receipts"

func receiptPath(id string) string {
	return filepath.Join(receiptDirectory, framevalue.Hash([]byte(id)).String())
}

func (s *Server) lookupAttemptLocked(id string) (storedAttempt, bool, error) {
	if item, ok := s.journal.Attempts[id]; ok {
		return item, true, nil
	}
	return s.readReceipt(id)
}

func (s *Server) originalAttemptLocked(ref AttemptRef) (storedAttempt, error) {
	item, exists, err := s.lookupAttemptLocked(ref.AttemptID)
	if err != nil {
		return storedAttempt{}, err
	}
	if !exists {
		return storedAttempt{}, fmt.Errorf("%w %s", ErrNotFound, ref.AttemptID)
	}
	if item.Observation.AttemptRef != ref {
		return storedAttempt{}, fmt.Errorf("%w: attempt %s belongs to another epoch or runner", ErrFenced, ref.AttemptID)
	}
	return item, nil
}

func (s *Server) readReceipt(id string) (storedAttempt, bool, error) {
	data, err := readRecord(s.directory, receiptPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return storedAttempt{}, false, nil
	}
	if err != nil {
		return storedAttempt{}, false, err
	}
	var item storedAttempt
	if err := framevalue.DecodeValue(data, &item, "runner exit receipt"); err != nil {
		return storedAttempt{}, false, err
	}
	if _, err := item.Observation.ExitReceipt(); err != nil || item.Observation.AttemptID != id || item.RequestDigest.Validate() != nil {
		return storedAttempt{}, false, fmt.Errorf("%w: the stored receipt of attempt %s is damaged", ErrConflict, id)
	}
	return item, true, nil
}

func (s *Server) restoreReceipts() error {
	for id, outstanding := range s.journal.Attempts {
		receipt, found, err := s.readReceipt(id)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		contradiction := fmt.Errorf("%w: the journal contradicts the receipt of attempt %s", ErrConflict, id)
		if receipt.RequestDigest != outstanding.RequestDigest || receipt.Observation.AttemptRef != outstanding.Observation.AttemptRef {
			return contradiction
		}
		if outstanding.Observation.State == Exited {
			proof, err := receipt.Observation.ExitReceipt()
			if err != nil || !proof.matches(outstanding.Observation) {
				return contradiction
			}
		}
		delete(s.journal.Attempts, id)
	}
	return nil
}

func (s *Server) AcknowledgeExit(ctx context.Context, receipt ExitReceipt) error {
	if err := receipt.Validate(); err != nil {
		return err
	}
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown.Started() {
		return s.fencedLocked(receipt.Epoch)
	}
	item, found, err := s.lookupAttemptLocked(receipt.AttemptID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w %s", ErrNotFound, receipt.AttemptID)
	}
	if item.uncommitted {
		return fmt.Errorf("%w: the end of attempt %s is not stored", ErrUnknown, receipt.AttemptID)
	}
	if !receipt.matches(item.Observation) {
		return fmt.Errorf("%w: attempt %s ended with a different receipt", ErrConflict, receipt.AttemptID)
	}
	if _, outstanding := s.journal.Attempts[receipt.AttemptID]; !outstanding {
		return nil
	}
	if err := s.storeReceipt(item); err != nil {
		return err
	}
	delete(s.journal.Attempts, receipt.AttemptID)
	if err := s.persistLocked(); err != nil {
		s.journal.Attempts[receipt.AttemptID] = item
		s.requireNewEpochLocked()
		return err
	}
	return nil
}

func (s *Server) storeReceipt(item storedAttempt) error {
	if err := publishReceiptDirectory(s.directory); err != nil {
		return err
	}
	return storeRecord(s.directory, receiptPath(item.Observation.AttemptID), item)
}

func publishReceiptDirectory(root *os.Root) (err error) {
	info, err := root.Lstat(receiptDirectory)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("runner: %s in the state directory is not a directory", receiptDirectory)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	staged := temporaryRecordPrefix + rand.Text()
	if err := root.Mkdir(staged, localfile.PrivateDirectoryMode); err != nil {
		return err
	}
	defer func() {
		if cleanupErr := root.Remove(staged); !errors.Is(cleanupErr, os.ErrNotExist) {
			err = errors.Join(err, cleanupErr)
		}
	}()
	return commitRecord(root, staged, receiptDirectory)
}
