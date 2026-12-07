package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/value"
)

func interruptJournal(t *testing.T, server *Server) func() {
	t.Helper()
	server.mu.Lock()
	defer server.mu.Unlock()
	path := filepath.Join(server.config.Directory, "attempts.json")
	original := path + ".original"
	testcheck.NoError(t, os.Rename(path, original))
	if err := os.Mkdir(path, 0700); err != nil {
		_ = os.Rename(original, path)
		t.Fatal(err)
	}
	restore := sync.OnceFunc(func() {
		server.mu.Lock()
		defer server.mu.Unlock()
		if err := os.Remove(path); err != nil {
			t.Error(err)
			return
		}
		testcheck.Check(t, os.Rename(original, path))
	})
	t.Cleanup(restore)
	return restore
}

func TestUnconfirmedFenceRetriesTheSameEpoch(t *testing.T) {
	server, client, ctx := serveFixture(t)
	const previousEpoch, nextEpoch = 1, 2
	testcheck.NoError(t, client.Fence(ctx, previousEpoch))
	identity, err := client.Identity(ctx)
	testcheck.NoError(t, err)
	missing := AttemptRef{AttemptID: "never-dispatched", Epoch: previousEpoch, RunnerID: identity.ID}
	restore := interruptJournal(t, server)
	if err := client.Fence(ctx, nextEpoch); err == nil {
		t.Fatal("unconfirmed journal write advanced the creation fence")
	}
	testcheck.ErrorIs(t, client.Fence(ctx, previousEpoch), ErrFenced, "unconfirmed fence reopened the previous epoch")
	_, err = client.ProveAbsent(ctx, missing)
	testcheck.ErrorIs(t, err, ErrUnknown, "unconfirmed fence proved absence")
	restore()
	if err := client.Fence(ctx, nextEpoch); err != nil {
		t.Fatalf("original fence did not resume after storage recovered: %v", err)
	}
	proof, err := client.ProveAbsent(ctx, missing)
	if err != nil || proof.FenceEpoch != nextEpoch || proof.Validate(missing) != nil {
		t.Fatalf("resumed fence did not prove absence: %+v %v", proof, err)
	}
	committed, err := loadJournal(server.directory, server.config.MaxAttempts)
	if err != nil || committed.Epoch != nextEpoch {
		t.Fatalf("resumed fence did not persist its epoch: %d %v", committed.Epoch, err)
	}
}

func TestWaitEvidenceSurvivesJournalFailureAndCompletesHandoff(t *testing.T) {
	server, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "recover-original-wait", 1, t.TempDir())
	_, err := client.Launch(ctx, request)
	testcheck.NoError(t, err)
	stream, err := client.Attach(ctx, request.AttemptRef)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = stream.Close() })
	_, err = io.WriteString(stream, "ready\n")
	testcheck.NoError(t, err)
	if ready, err := bufio.NewReader(stream).ReadString('\n'); err != nil || ready != "ready\n" {
		t.Fatalf("original child readiness: %q %v", ready, err)
	}
	server.mu.Lock()
	live := server.processes[request.AttemptID]
	server.mu.Unlock()
	restore := interruptJournal(t, server)
	first, err := server.CloseAttempt(ctx, request.AttemptRef)
	if !errors.Is(err, ErrUnknown) || first.State != Unknown || first.ProofID != "" || first.ExitCode != nil {
		t.Fatalf("uncommitted exit exposed proof: %+v %v", first, err)
	}
	<-live.done
	if live.command.ProcessState == nil {
		t.Fatal("original Wait has not observed exit")
	}
	server.mu.Lock()
	original := server.journal.Attempts[request.AttemptID].Observation.clone()
	server.mu.Unlock()
	if original.State != Exited || original.ProofID == "" || original.ExitCode == nil {
		t.Fatalf("original Wait fact was lost: %+v", original)
	}
	uncommitted, err := original.ExitReceipt()
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, client.AcknowledgeExit(ctx, uncommitted), ErrUnknown, "acknowledgement released an uncommitted exit")
	if observed, err := client.Inspect(ctx, request.AttemptRef); !errors.Is(err, ErrUnknown) || observed.ProofID != "" || observed.ExitCode != nil {
		t.Fatalf("inspection exposed uncommitted evidence: %+v %v", observed, err)
	}
	restore()
	settled, err := client.CloseAttempt(ctx, request.AttemptRef)
	if err != nil || settled.State != Exited || settled.ProofID != original.ProofID || settled.ExitCode == nil || *settled.ExitCode != *original.ExitCode {
		t.Fatalf("storage recovery changed original Wait: %+v %v", settled, err)
	}
	identity, err := client.Identity(ctx)
	if err != nil || !identity.Fenced || identity.Epoch != request.Epoch {
		t.Fatalf("evidence recovery changed creation authority: %+v %v", identity, err)
	}
	receipt := ExitReceipt{AttemptRef: AttemptRef{AttemptID: settled.AttemptID, Epoch: settled.Epoch, RunnerID: settled.RunnerID}, ProofID: settled.ProofID, State: settled.State}
	if err := client.AcknowledgeExit(ctx, receipt); err != nil {
		t.Fatalf("creation fence prevented original exit handoff: %v", err)
	}
	if replayed, err := client.Launch(ctx, request); err != nil || replayed.ProofID != original.ProofID {
		t.Fatalf("replay did not retain original evidence: %+v %v", replayed, err)
	}
	count, err := os.ReadFile(filepath.Join(request.Directory, "created"))
	if err != nil || string(count) != request.Command+"\n" {
		t.Fatalf("evidence recovery recreated the child: %q %v", count, err)
	}
	testcheck.NoError(t, server.Close())
	replacement, err := Open(server.config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = replacement.Close() })
	if persisted, err := replacement.Inspect(ctx, request.AttemptRef); err != nil || persisted.ProofID != original.ProofID {
		t.Fatalf("restart lost original receipt: %+v %v", persisted, err)
	}
}

func TestCloseRetainsAuthorityUntilOriginalWaitIsDurable(t *testing.T) {
	server, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "close-with-pending-evidence", 1, t.TempDir())
	_, err := client.Launch(ctx, request)
	testcheck.NoError(t, err)
	restore := interruptJournal(t, server)
	testcheck.ErrorIs(t, server.Close(), ErrUnknown, "uncommitted Wait completed shutdown")
	if replacement, err := Open(server.config); err == nil {
		_ = replacement.Close()
		t.Fatal("uncommitted Wait abandoned its original authority")
	}
	server.mu.Lock()
	original := server.journal.Attempts[request.AttemptID].Observation.clone()
	server.mu.Unlock()
	if original.State != Exited || original.ProofID == "" {
		t.Fatalf("shutdown lost original Wait: %+v", original)
	}
	restore()
	if err := server.Close(); err != nil {
		t.Fatalf("shutdown could not commit the original Wait: %v", err)
	}
	replacement, err := Open(server.config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = replacement.Close() })
	if observation, err := replacement.Inspect(ctx, request.AttemptRef); err != nil || observation.State != Exited || observation.ProofID != original.ProofID {
		t.Fatalf("replacement changed the original proof: %+v %v", observation, err)
	}
}

func TestReservationFailureRetainsOriginalNonCreationEvidence(t *testing.T) {
	server, err := Open(Config{Directory: t.TempDir()})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	ctx := t.Context()
	testcheck.NoError(t, server.Fence(ctx, 1))
	request := launchFixture(t, server, "failed-reservation", 1, t.TempDir())
	restore := interruptJournal(t, server)
	initial, err := server.Launch(ctx, request)
	if !errors.Is(err, ErrUnknown) || initial.State != Unknown || initial.ProofID != "" {
		t.Fatalf("uncommitted non-creation exposed proof: %+v %v", initial, err)
	}
	server.mu.Lock()
	original := server.journal.Attempts[request.AttemptID].Observation.clone()
	live := len(server.processes)
	server.mu.Unlock()
	if original.State != NotCreated || original.ProofID == "" || original.ExitCode != nil || live != 0 {
		t.Fatalf("reservation failure lost its non-creation fact: %+v, live=%d", original, live)
	}
	testcheck.ErrorIs(t, server.Close(), ErrUnknown, "uncommitted non-creation completed shutdown")
	if replacement, err := Open(server.config); err == nil {
		_ = replacement.Close()
		t.Fatal("uncommitted non-creation abandoned its original authority")
	}
	restore()
	settled, err := server.CloseAttempt(ctx, request.AttemptRef)
	if err != nil || settled.State != NotCreated || settled.ProofID != original.ProofID || settled.ExitCode != nil {
		t.Fatalf("storage recovery changed original non-creation evidence: %+v %v", settled, err)
	}
	if replayed, err := server.Launch(ctx, request); err != nil || replayed.ProofID != original.ProofID {
		t.Fatalf("replay changed the refused start: %+v %v", replayed, err)
	}
	if len(executableSnapshots(t, server)) != 0 {
		t.Fatal("failed reservation reached executable preparation")
	}
	_, err = os.Stat(filepath.Join(request.Directory, "created"))
	testcheck.ErrorIs(t, err, os.ErrNotExist, "failed reservation created a child")
	testcheck.NoError(t, server.Close())
	replacement, err := Open(server.config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = replacement.Close() })
	if recovered, err := replacement.Inspect(ctx, request.AttemptRef); err != nil || recovered.State != NotCreated || recovered.ProofID != original.ProofID {
		t.Fatalf("authority transfer lost original non-creation evidence: %+v %v", recovered, err)
	}
	receipt := ExitReceipt{AttemptRef: AttemptRef{AttemptID: settled.AttemptID, Epoch: settled.Epoch, RunnerID: settled.RunnerID}, ProofID: settled.ProofID, State: settled.State}
	if err := replacement.AcknowledgeExit(ctx, receipt); err != nil {
		t.Fatalf("original non-creation handoff: %v", err)
	}
}

func TestOpenRejectsIncompleteJournalWithoutRewriting(t *testing.T) {
	valid, err := json.Marshal(journal{Attempts: map[string]storedAttempt{}})
	testcheck.NoError(t, err)
	for _, test := range []struct {
		name string
		data string
	}{
		{name: "empty object", data: `{}`},
		{name: "null", data: `null`},
		{name: "missing epoch", data: `{"attempts":{}}`},
		{name: "null epoch", data: `{"epoch":null,"attempts":{}}`},
		{name: "missing attempts", data: `{"epoch":7}`},
		{name: "null attempts", data: `{"epoch":7,"attempts":null}`},
		{name: "former version member", data: `{"version":3,"epoch":7,"attempts":{}}`},
		{name: "negative epoch", data: `{"epoch":-1,"attempts":{}}`},
		{name: "unknown field", data: `{"epoch":0,"attempts":{},"extra":true}`},
		{name: "duplicate field", data: `{"epoch":0,"epoch":7,"attempts":{}}`},
		{name: "missing observation", data: fmt.Sprintf(`{"epoch":7,"attempts":{"original":{"requestDigest":%q}}}`, value.Hash(nil).String())},
		{name: "trailing object", data: string(valid) + `{}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := Config{Directory: t.TempDir()}
			path := filepath.Join(config.Directory, journalFilename)
			original := []byte(test.data)
			testcheck.NoError(t, os.WriteFile(path, original, 0600))
			server, err := Open(config)
			if server != nil {
				_ = server.Close()
			}
			if err == nil {
				t.Fatal("malformed persisted journal was accepted")
			}
			if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, original) {
				t.Fatalf("refused journal was rewritten: %q %v", current, err)
			}
			testcheck.NoError(t, os.WriteFile(path, valid, 0600))
			server, err = Open(config)
			if err != nil {
				t.Fatalf("failed admission retained authority or rejected complete epoch zero: %v", err)
			}
			testcheck.NoError(t, server.Close())
		})
	}
}

func TestOpenCreatesAndRestoresExplicitInitialJournal(t *testing.T) {
	config := Config{Directory: t.TempDir()}
	for range 2 {
		server, err := Open(config)
		testcheck.NoError(t, err)
		identity, err := server.Identity(t.Context())
		if err != nil || identity.Epoch != 0 || !identity.Fenced {
			t.Fatalf("initial identity=%+v err=%v", identity, err)
		}
		testcheck.NoError(t, server.Close())
	}
}

func TestOpenValidatesAttemptEpochBeforeRestoringWait(t *testing.T) {
	for _, epoch := range []uint64{1, 2} {
		t.Run(fmt.Sprint(epoch), func(t *testing.T) {
			config := Config{Directory: t.TempDir()}
			observation := Observation{AttemptRef: AttemptRef{AttemptID: "original", Epoch: epoch, RunnerID: "prior-runner"}, State: Running, PID: 123}
			original, err := json.Marshal(journal{Epoch: 1, Attempts: map[string]storedAttempt{
				observation.AttemptID: {Observation: observation, RequestDigest: value.Hash(nil)},
			}})
			testcheck.NoError(t, err)
			path := filepath.Join(config.Directory, journalFilename)
			testcheck.NoError(t, os.WriteFile(path, original, 0600))
			server, err := Open(config)
			if epoch > 1 {
				if server != nil {
					_ = server.Close()
				}
				if err == nil {
					t.Fatal("journal accepted an attempt beyond its creation epoch")
				}
				if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, original) {
					t.Fatalf("refused attempt was rewritten: %q %v", current, err)
				}
				return
			}
			testcheck.NoError(t, err)
			defer server.Close()
			restored, err := server.Inspect(t.Context(), observation.AttemptRef)
			if err != nil || restored.AttemptRef != observation.AttemptRef || restored.State != Unknown || restored.PID != 0 || restored.ProofID != "" {
				t.Fatalf("restored observation invented an exit or changed identity: %+v %v", restored, err)
			}
		})
	}
}
