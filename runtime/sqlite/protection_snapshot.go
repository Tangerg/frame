package sqlite

import (
	"context"
	json "encoding/json/v2"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

type RecordedExitProof struct {
	AttemptID string
	Scope     string
	ProofID   string
}

type ProtectionObservation struct {
	Attempts []framehost.AttemptRecord
	Uses     []UseRecord
	Proofs   []RecordedExitProof
}

// ProtectionScope names the original participants and the release whose
// outstanding protection belongs in a retirement observation.
type ProtectionScope struct {
	Release   frame.ReleaseRef
	Instances []string
	Realms    []framehost.RealmID
	Uses      []string
}

var unitSourcePath = "$." + wireMember[framehost.UnitBinding]("Source")
var observedRelease = `json_extract(unit.value,'` + unitSourcePath + `.` + wireMember[frame.UnitRef]("InstallationID") + `')=?3
	AND json_extract(unit.value,'` + unitSourcePath + `.` + wireMember[frame.UnitRef]("Release") + `')=?4`

var observedAttempts = attemptRecords + ` WHERE frame_attempts.id IN (
	SELECT value FROM json_each(?1)
	UNION ALL SELECT id FROM frame_attempts WHERE realm IN (SELECT value FROM json_each(?2))
	UNION ALL SELECT frame_attempts.id FROM frame_attempts, json_each(CAST(request AS TEXT),'` + attemptUnitsPath + `') AS unit
		WHERE acknowledged=0 AND ` + observedRelease + `
) ORDER BY frame_attempts.id`

var observedUses = useRecords + ` WHERE frame_use_approvals.id IN (
	SELECT value FROM json_each(?1)
	UNION ALL SELECT id FROM frame_use_approvals WHERE execution_id IN (SELECT value FROM json_each(?2))
	UNION ALL SELECT use_id FROM frame_use_instances WHERE instance_id IN (SELECT value FROM json_each(?2))
	UNION ALL SELECT frame_use_approvals.id FROM frame_use_approvals, json_each(CAST(request AS TEXT),'` + useUnitsPath + `') AS unit
		WHERE proof IS NULL AND ` + observedRelease + `
) ORDER BY frame_use_approvals.id`

// ObserveProtection reads the selected executions, Uses and recorded proofs in
// one committed view. Exact participants retain their original exit evidence.
func (s *storeAuthority) ObserveProtection(ctx context.Context, scope ProtectionScope) (ProtectionObservation, error) {
	instances, err := json.Marshal(scope.Instances)
	if err != nil {
		return ProtectionObservation{}, err
	}
	realms, err := json.Marshal(scope.Realms)
	if err != nil {
		return ProtectionObservation{}, err
	}
	uses, err := json.Marshal(scope.Uses)
	if err != nil {
		return ProtectionObservation{}, err
	}
	installation, release := scope.Release.InstallationID, scope.Release.Release.String()
	var result ProtectionObservation
	err = s.Read(ctx, func(tx Reader) error {
		var matched []string
		if err := visitRecords(ctx, tx, observedAttempts, (*protectedRecord).attempt, func(record framehost.AttemptRecord) {
			result.Attempts = append(result.Attempts, record)
			matched = append(matched, record.Attempt.ID)
		}, string(instances), string(realms), installation, release); err != nil {
			return err
		}
		related, err := json.Marshal(slices.Concat(scope.Instances, matched))
		if err != nil {
			return err
		}
		if err := visitRecords(ctx, tx, observedUses, (*protectedRecord).use, func(record UseRecord) {
			result.Uses = append(result.Uses, record)
		}, string(uses), string(related), installation, release); err != nil {
			return err
		}
		if len(matched) == 0 {
			return nil
		}
		owners, err := json.Marshal(matched)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT attempt_id,scope,proof_id FROM frame_exit_proofs
			WHERE attempt_id IN (SELECT value FROM json_each(?)) ORDER BY attempt_id,scope`, string(owners))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var proof RecordedExitProof
			if err := rows.Scan(&proof.AttemptID, &proof.Scope, &proof.ProofID); err != nil {
				return err
			}
			result.Proofs = append(result.Proofs, proof)
		}
		return rows.Err()
	})
	if err != nil {
		return ProtectionObservation{}, err
	}
	return result, nil
}

// ExecutionDependencies is deliberately separate from business Held queries.
// A Ready idle instance may be retired first; its protection remains here until
// actual exit is confirmed, including attempts with an unknown creation result.
func (s *storeAuthority) ExecutionDependencies(ctx context.Context) ([]frame.ReleaseRef, error) {
	var dependencies []frame.ReleaseRef
	err := s.Read(ctx, func(tx Reader) error {
		if err := visitRecords(ctx, tx, attemptRecords+` WHERE proof IS NULL`, (*protectedRecord).attempt, func(record framehost.AttemptRecord) {
			dependencies = append(dependencies, record.Attempt.Binding().Dependencies()...)
		}); err != nil {
			return err
		}
		return visitRecords(ctx, tx, useRecords+` WHERE proof IS NULL`, (*protectedRecord).use, func(record UseRecord) {
			dependencies = append(dependencies, record.Approval.Binding.Dependencies()...)
		})
	})
	if err != nil {
		return nil, err
	}
	return frame.CompactReleases(dependencies), nil
}

// Opening validates the settled evidence of earlier epochs along with what is
// still open. Later queries read only open rows; this authority wrote the rest.
func requiresProtectionRecovery(ctx context.Context, tx Reader) (bool, error) {
	var required bool
	if err := visitRecords(ctx, tx, orderedAttempts, (*protectedRecord).attempt, func(record framehost.AttemptRecord) {
		required = required || record.State().Pending()
	}); err != nil {
		return false, err
	}
	err := visitRecords(ctx, tx, orderedUses, (*protectedRecord).use, func(record UseRecord) {
		required = required || !record.Released()
	})
	return required, err
}
