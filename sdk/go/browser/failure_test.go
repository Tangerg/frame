package browser

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

func TestFailureVocabularyPreservesReceiptAndHTTPMeaning(t *testing.T) {
	for _, test := range []struct {
		cause   error
		code    string
		refuses bool
	}{
		{framehost.ErrStaleBinding, "stale_binding", true},
		{frame.ErrContractMismatch, "contract_mismatch", true},
		{frame.ErrUnconfirmedRelease, "close_unconfirmed", false},
	} {
		t.Run(test.code, func(t *testing.T) {
			captured := captureControlFailure(test.cause)
			codes := captureReceiptFailures(captured)
			if !reflect.DeepEqual(codes, []string{test.code}) {
				t.Fatalf("receipt classification = %v", codes)
			}
			restored, err := restoreControlFailure(codes)
			if err != nil || !errors.Is(restored, test.cause) {
				t.Fatalf("receipt lost its original category: %v", err)
			}
			problem := classifyProblem(restored)
			if problem.code != test.code || problem.status != http.StatusConflict || problem.refuses != test.refuses {
				t.Fatalf("HTTP changed the receipt category: %+v", problem)
			}
		})
	}
}

func TestReceiptPreservesCategoriesHiddenByHTTPProjection(t *testing.T) {
	causes := []error{
		frame.ErrInvalid, frame.ErrClosed, framehost.ErrStaleBinding, framehost.ErrUnavailable,
		framehost.ErrInUse, framehost.ErrAmbiguous, framehost.ErrDependencyCycle, frame.ErrContractMismatch,
		framehost.ErrRecoveryRequired, framehost.ErrFenced, frame.ErrCapacity, framehost.ErrResyncRequired,
		frame.ErrUnconfirmedRelease, sqlite.ErrConflict, context.Canceled, context.DeadlineExceeded,
		sqlite.ErrIndeterminate,
	}
	captured := captureControlFailure(errors.Join(causes...))
	codes := captureReceiptFailures(captured)
	if len(codes) != len(causes) || classifyProblem(captured) != uncertainProblem {
		t.Fatalf("HTTP projection discarded the full receipt: %v", codes)
	}
	restored, err := restoreControlFailure(codes)
	testcheck.NoError(t, err)
	for _, cause := range causes {
		if !errors.Is(restored, cause) {
			t.Fatalf("receipt lost %v", cause)
		}
	}
	if classifyProblem(captureControlFailure(errors.Join(frame.ErrInvalid, sqlite.ErrConflict))) != invalidProblem {
		t.Fatal("invalid request and identity conflict lost their shared HTTP projection")
	}
}

func TestJoinedFailureKeepsCapturedCategories(t *testing.T) {
	captured := captureControlFailure(framehost.ErrStaleBinding)
	joined := captureControlFailure(errors.Join(captured, frame.ErrCapacity))
	if codes := captureReceiptFailures(joined); !slices.Contains(codes, staleBindingFailure) || !slices.Contains(codes, capacityFailure) {
		t.Fatalf("secondary failure discarded the original categories: %v", codes)
	}
	if classifyProblem(errors.Join(captured, sqlite.ErrIndeterminate)) != uncertainProblem {
		t.Fatal("uncertain settlement did not dominate the captured refusal")
	}
}

func TestReceiptFailureAdmissionRejectsAliasesAndDuplicateCategories(t *testing.T) {
	for _, codes := range [][]string{
		nil, {}, {"stale"}, {"contract"}, {"unconfirmed"}, {"recovery"}, {"resync"}, {"unknown"},
		{"future_category"}, {staleBindingFailure, staleBindingFailure},
	} {
		if _, err := restoreControlFailure(codes); !errors.Is(err, sqlite.ErrConflict) {
			t.Fatalf("unadmitted receipt categories were accepted: %v", codes)
		}
	}
	codes := []string{contractMismatchFailure, staleBindingFailure}
	restored, err := restoreControlFailure(codes)
	testcheck.NoError(t, err)
	codes[0] = "changed"
	projected := captureReceiptFailures(restored)
	projected[0] = "changed"
	if !errors.Is(restored, frame.ErrContractMismatch) || slices.Contains(captureReceiptFailures(restored), "changed") {
		t.Fatal("caller mutation changed an admitted failure")
	}
	if captureControlFailure(nil) != nil || captureReceiptFailures(nil) != nil {
		t.Fatal("success acquired a failure classification")
	}
}

type opaqueControlFailure []string

func (opaqueControlFailure) Error() string { panic("diagnostic must not be formatted") }

func TestControlFailureDoesNotCompareUncomparableErrors(t *testing.T) {
	cause := opaqueControlFailure{"private diagnostic"}
	if classifyProblem(cause) != uncertainProblem {
		t.Fatal("unclassified opaque cause became a known refusal")
	}
}
