package managed

import (
	json "encoding/json/v2"

	"github.com/Tangerg/frame/internal/runner"
	framehost "github.com/Tangerg/frame/runtime/host"
)

// Proof kinds name the evidence encoding the driver later decodes. A runner
// receipt carries its own terminal state, so one kind covers exit and refusal.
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
	return framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, ExitID: receipt.ProofID, Kind: runnerExitProofKind, Evidence: evidence}, err
}

func absenceExitProof(attempt framehost.Attempt, proof runner.AbsenceProof) (framehost.ExitProof, error) {
	evidence, err := json.Marshal(proof)
	return framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, ExitID: proof.ProofID, Kind: sealedAbsenceProofKind, Evidence: evidence}, err
}
