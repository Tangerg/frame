package managed

import (
	json "encoding/json/v2"
	"errors"

	"github.com/Tangerg/frame/internal/runner"
	framehost "github.com/Tangerg/frame/runtime/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Proof kinds name what the evidence of an exit is. A runner receipt carries its
// own terminal state, so one kind covers exit and refusal.
const (
	runnerExitProofKind    = "runner-exit"
	undispatchedProofKind  = "not-dispatched"
	sealedAbsenceProofKind = "sealed-not-started"
)

// undispatchedEvidence is the fixed document of an attempt whose creation
// request never left this driver.
const undispatchedEvidence = `{"dispatched":false}`

func undispatchedProof(attempt framehost.Attempt) framehost.ExitProof {
	return attempt.LocalExit(undispatchedProofKind, undispatchedEvidence)
}

// Runner diagnostics remain with its original observation. Durable handoff
// retains only the immutable identity that the runner itself acknowledges.
func runnerExitProof(attempt framehost.Attempt, observed runner.Observation) (framehost.ExitProof, error) {
	if observed.AttemptRef != runnerAttempt(attempt) {
		return framehost.ExitProof{}, runner.ErrUnknown
	}
	receipt, err := observed.ExitReceipt()
	if err != nil {
		return framehost.ExitProof{}, err
	}
	evidence, err := json.Marshal(receipt)
	return framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, Kind: runnerExitProofKind, Evidence: evidence}, err
}

// exitReceipt recovers what the runner is still to be told about a stored exit.
func exitReceipt(attempt framehost.Attempt, proof framehost.ExitProof) (runner.ExitReceipt, error) {
	var receipt runner.ExitReceipt
	if err := framevalue.DecodeValue(proof.Evidence, &receipt, "runner exit receipt"); err != nil {
		return runner.ExitReceipt{}, errors.Join(runner.ErrUnknown, err)
	}
	if proof.Kind != runnerExitProofKind || receipt.AttemptRef != runnerAttempt(attempt) {
		return runner.ExitReceipt{}, runner.ErrUnknown
	}
	return receipt, nil
}

func absenceExitProof(attempt framehost.Attempt, proof runner.AbsenceProof) (framehost.ExitProof, error) {
	evidence, err := json.Marshal(proof)
	return framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, Kind: sealedAbsenceProofKind, Evidence: evidence}, err
}
