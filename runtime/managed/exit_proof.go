package managed

import (
	json "encoding/json/v2"
	"errors"

	"github.com/Tangerg/frame/internal/runner"
	framehost "github.com/Tangerg/frame/runtime/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	runnerExitProofKind    = "runner-exit"
	undispatchedProofKind  = "not-dispatched"
	sealedAbsenceProofKind = "sealed-not-started"
)

const undispatchedEvidence = `{"dispatched":false}`

func undispatchedProof(attempt framehost.Attempt) framehost.ExitProof {
	return attempt.LocalExit(undispatchedProofKind, undispatchedEvidence)
}

func runnerExitProof(attempt framehost.Attempt, observed runner.Observation) (framehost.ExitProof, error) {
	receipt, err := observed.ExitReceipt()
	if err != nil {
		return framehost.ExitProof{}, err
	}
	evidence, err := json.Marshal(receipt)
	return framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, Kind: runnerExitProofKind, Evidence: evidence}, err
}

func exitReceipt(proof framehost.ExitProof) (runner.ExitReceipt, error) {
	var receipt runner.ExitReceipt
	if err := framevalue.DecodeValue(proof.Evidence, &receipt, "runner exit receipt"); err != nil {
		return runner.ExitReceipt{}, errors.Join(runner.ErrUnknown, err)
	}
	return receipt, nil
}

func absenceExitProof(attempt framehost.Attempt, proof runner.AbsenceProof) (framehost.ExitProof, error) {
	evidence, err := json.Marshal(proof)
	return framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, Kind: sealedAbsenceProofKind, Evidence: evidence}, err
}
