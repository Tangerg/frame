package runner

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// The Host persists this original exit identity before acknowledging it, because
// acknowledgement returns the runner's outstanding-attempt capacity.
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
	if (receipt.State != Exited && receipt.State != NotCreated) || receipt.AttemptRef.Validate() != nil || !frame.ValidName(receipt.ProofID) {
		return frame.ErrInvalid
	}
	return nil
}
func (receipt ExitReceipt) matches(o Observation) bool {
	return o.AttemptRef == receipt.AttemptRef && o.State == receipt.State && o.ProofID == receipt.ProofID
}

const receiptDirectory = "exit-receipts"

func receiptPath(id string) string {
	return filepath.Join(receiptDirectory, value.Hash([]byte(id)).String())
}

func (s *Server) lookupAttempt(id string) (storedAttempt, bool, error) {
	if item, ok := s.journal.Attempts[id]; ok {
		return item, true, nil
	}
	return s.readReceipt(id)
}

func (s *Server) originalAttempt(ref AttemptRef) (storedAttempt, error) {
	item, exists, err := s.lookupAttempt(ref.AttemptID)
	if err != nil {
		return storedAttempt{}, err
	}
	if !exists {
		return storedAttempt{}, ErrNotFound
	}
	if item.Observation.AttemptRef != ref {
		return storedAttempt{}, ErrFenced
	}
	return item, nil
}

func (s *Server) readReceipt(id string) (storedAttempt, bool, error) {
	data, err := s.directory.ReadFile(receiptPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return storedAttempt{}, false, nil
	}
	if err != nil {
		return storedAttempt{}, false, err
	}
	var item storedAttempt
	if err := value.DecodeValue(data, &item, "runner exit receipt"); err != nil {
		return storedAttempt{}, false, err
	}
	if _, err := item.Observation.ExitReceipt(); err != nil || item.Observation.AttemptID != id || item.RequestDigest.Validate() != nil {
		return storedAttempt{}, false, ErrConflict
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
		if receipt.RequestDigest != outstanding.RequestDigest || receipt.Observation.AttemptRef != outstanding.Observation.AttemptRef {
			return ErrConflict
		}
		if outstanding.Observation.State == Exited {
			proof, err := receipt.Observation.ExitReceipt()
			if err != nil || !proof.matches(outstanding.Observation) {
				return ErrConflict
			}
		}
		// Receipt persistence precedes removal from the active journal. A crash
		// between those writes cannot erase the original terminal observation.
		delete(s.journal.Attempts, id)
	}
	return nil
}

// AcknowledgeExit moves a confirmed exit outside the outstanding-attempt budget.
// Its compact disk receipt retains only the original request digest and terminal
// observation. Attempt IDs remain single-use across epochs and runner restarts.
func (s *Server) AcknowledgeExit(ctx context.Context, receipt ExitReceipt) error {
	if err := receipt.Validate(); err != nil {
		return err
	}
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase == authorityClosing {
		return ErrFenced
	}
	item, found, err := s.lookupAttempt(receipt.AttemptID)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	if item.uncommitted {
		return ErrUnknown
	}
	if !receipt.matches(item.Observation) {
		return ErrConflict
	}
	if _, outstanding := s.journal.Attempts[receipt.AttemptID]; !outstanding {
		return nil
	}
	if err := s.storeReceipt(item); err != nil {
		return err
	}
	delete(s.journal.Attempts, receipt.AttemptID)
	if err := s.persist(); err != nil {
		s.journal.Attempts[receipt.AttemptID] = item
		s.requireNewEpoch()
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
			return errors.New("runner: exit receipts require an original directory")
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
	// The directory entry must reach disk before any receipt can let the
	// active journal omit an original attempt.
	return commitRecord(root, staged, receiptDirectory)
}
