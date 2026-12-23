package browser_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/browser"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// command names a creation that this Realm's Runtime has not asked for before.
func (e *bridgeEnvironment) command() browser.CommandID {
	id := browser.CommandID{Slot: e.slots, Turn: 1}
	e.slots++
	return id
}

// following names the command that takes the next turn in the slot of another.
func following(id browser.CommandID) browser.CommandID {
	id.Turn++
	return id
}

// unreleased names the Uses whose durable approval is still open.
func (e *bridgeEnvironment) unreleased() []string {
	e.t.Helper()
	records, err := e.store.Uses(e.ctx)
	testcheck.NoError(e.t, err)
	open := []string{}
	for _, record := range records {
		if !record.Released() {
			open = append(open, record.Approval.ID)
		}
	}
	return open
}

func TestLatePublicationCannotRestoreAWithdrawnObject(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("publisher")
	token, original := e.credentials.Token, e.dynamicMember(plan)
	testcheck.NoError(t, e.bridge.Publish(e.ctx, token, original))
	testcheck.NoError(t, e.bridge.Withdraw(e.ctx, token, original.Command))
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, token, original), framehost.ErrStaleBinding, "late publication")
	testcheck.Equal(t, e.published(e.first.Ref(), original.Export.Name), false, "a late publication restored the object")

	replacement := original
	replacement.Command, replacement.ObjectID = following(original.Command), "replacement-object"
	testcheck.NoError(t, e.bridge.Publish(e.ctx, token, replacement))
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, token, original), framehost.ErrStaleBinding, "late publication next to its replacement")
	testcheck.NoError(t, e.bridge.Withdraw(e.ctx, token, original.Command))
	_, acquired := e.acquire(plan)
	if !slices.Contains(acquired.Objects, replacement.ObjectID) || slices.Contains(acquired.Objects, original.ObjectID) {
		t.Fatalf("late requests about the withdrawn object changed its replacement: %+v", acquired.Objects)
	}
}

func TestLateAcquisitionCannotReopenASettledUse(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	request, settled := e.acquire(e.start("consumer"))
	token := e.credentials.Token
	testcheck.NoError(t, e.bridge.Prove(e.ctx, token, settled.Scope()))
	late, err := e.bridge.Acquire(e.ctx, token, request)
	testcheck.NoError(t, err)
	testcheck.Equal(t, late.ID, settled.ID, "answer to a late acquisition")

	next := request
	next.Command = following(request.Command)
	current, err := e.bridge.Acquire(e.ctx, token, next)
	testcheck.NoError(t, err)
	_, err = e.bridge.Acquire(e.ctx, token, request)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "late acquisition next to a current one")
	testcheck.NoError(t, e.bridge.Withdraw(e.ctx, token, request.Command))
	if open := e.unreleased(); !slices.Equal(open, []string{current.ID}) {
		t.Fatalf("late requests about a settled Use changed the open approvals: %v", open)
	}
}

func TestWithdrawalThatArrivesFirstPreventsItsRequest(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("view")
	publication, acquisition := e.dynamicMember(plan), e.selectionRequest(plan)
	for _, command := range []browser.CommandID{publication.Command, acquisition.Command} {
		for range 2 {
			testcheck.NoError(t, e.bridge.Withdraw(e.ctx, e.credentials.Token, command))
		}
	}
	reconnected, err := e.bridge.ResumeRealm(e.ctx, e.credentials.Realm, e.credentials.ResumeToken)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, reconnected.Token, publication), framehost.ErrStaleBinding, "publication after its withdrawal")
	_, err = e.bridge.Acquire(e.ctx, reconnected.Token, acquisition)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "acquisition after its withdrawal")
	testcheck.Equal(t, e.published(e.first.Ref(), publication.Export.Name), false, "a withdrawn publication appeared later")
	testcheck.Equal(t, len(e.unreleased()), 0, "approvals of a withdrawn acquisition")
}

func TestWithdrawalSettlesAnAcquisitionWhoseReplyWasLost(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("view")
	request := e.selectionRequest(plan)
	lost, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
	testcheck.NoError(t, err)
	_, other := e.acquire(plan)
	for range 2 {
		testcheck.NoError(t, e.bridge.Withdraw(e.ctx, e.credentials.Token, request.Command))
		if open := e.unreleased(); !slices.Equal(open, []string{other.ID}) {
			t.Fatalf("approvals after the acknowledged withdrawal of %s: %v", lost.ID, open)
		}
	}
	testcheck.ErrorIs(t, e.serves(lost.Scope()), framehost.ErrStaleBinding, "a withdrawn Use was admitted")
	testcheck.NoError(t, e.serves(other.Scope()))
}

func TestWithdrawalEndsAnAcquisitionThatWaitsForItsProvider(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	e.start("other")
	installed, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: "provider", Plugin: e.plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := installed.Unit("view").Export("preview", e.first.Ref())
	binding, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: e.credentials.Realm, Roots: []frame.ExportRef{root}})
	testcheck.NoError(t, err)
	command := e.command()
	acquire := func() error {
		_, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, command, binding, browser.ExitScope{})
		return err
	}
	wait, acquiring := e.startActivation(acquire)
	provider, err := e.waitForPlan(wait, "provider")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.bridge.Withdraw(e.ctx, e.credentials.Token, command))
	testcheck.ErrorIs(t, testcheck.Await(t, e.ctx, acquiring, "withdrawn acquisition"), framehost.ErrStaleBinding, "withdrawn acquisition")

	// The provider serves whoever else needs it, but no longer this command.
	e.admit(provider)
	testcheck.NoError(t, e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(provider)))
	testcheck.ErrorIs(t, acquire(), framehost.ErrStaleBinding, "late copy of a withdrawn acquisition")
	testcheck.Equal(t, len(e.unreleased()), 0, "approvals of a withdrawn acquisition")
}

// Each order is pinned by a test of its own. This run lets the race detector see
// a request and its withdrawal contend for one command.
func TestNothingRemainsOfAWithdrawnCommand(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan, token := e.start("view"), e.credentials.Token
	contend := func(command browser.CommandID, request func()) {
		t.Helper()
		var requested sync.WaitGroup
		requested.Go(request)
		testcheck.NoError(t, e.bridge.Withdraw(e.ctx, token, command))
		requested.Wait()
	}
	for range 16 {
		publication := e.dynamicMember(plan)
		contend(publication.Command, func() { _ = e.bridge.Publish(e.ctx, token, publication) })
		testcheck.Equal(t, e.published(e.first.Ref(), publication.Export.Name), false, "a withdrawn publication remained")
		acquisition := e.selectionRequest(plan)
		contend(acquisition.Command, func() { _, _ = e.bridge.Acquire(e.ctx, token, acquisition) })
		testcheck.Equal(t, len(e.unreleased()), 0, "approvals of a withdrawn acquisition")
	}
}

func TestWithdrawalFinishesWhatAnInterruptedOneLeft(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	request := e.dynamicMember(e.start("publisher"))
	testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, request))
	other, err := e.bridge.OpenRealm(e.ctx, "other", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.bridge.Withdraw(e.ctx, other.Token, request.Command))
	testcheck.Equal(t, e.published(e.first.Ref(), request.Export.Name), true, "a command of another Realm withdrew the publication")
	cancelled, cancel := context.WithCancel(e.ctx)
	cancel()
	testcheck.ErrorIs(t, e.bridge.Withdraw(cancelled, e.credentials.Token, request.Command), context.Canceled, "interrupted withdrawal")
	for range 2 {
		testcheck.NoError(t, e.bridge.Withdraw(e.ctx, e.credentials.Token, request.Command))
		testcheck.Equal(t, e.published(e.first.Ref(), request.Export.Name), false, "an acknowledged withdrawal left the publication visible")
	}
}

func TestRefusalStaysTheAnswerToItsCommand(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	original := e.dynamicMember(e.start("publisher"))
	refused := original
	refused.Command, refused.ObjectID = e.command(), "second-object"
	token := e.credentials.Token
	testcheck.NoError(t, e.bridge.Publish(e.ctx, token, original))
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, token, refused), frame.ErrInvalid, "two members of one name")
	testcheck.NoError(t, e.bridge.Withdraw(e.ctx, token, original.Command))
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, token, refused), frame.ErrInvalid, "refused publication once its name was free")
	testcheck.Equal(t, e.published(e.first.Ref(), refused.Export.Name), false, "a refused publication took effect later")
	refused.Command = following(refused.Command)
	testcheck.NoError(t, e.bridge.Publish(e.ctx, token, refused))
}

func TestTemporaryFailureLeavesItsCommandOpen(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	request := e.dynamicMember(e.start("publisher"))
	e.host.Admission().RequireRecovery(errors.New("interrupted storage acknowledgement"))
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, e.credentials.Token, request), framehost.ErrRecoveryRequired, "recovering Host published")
	testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
	testcheck.Equal(t, e.published(e.first.Ref(), request.Export.Name), false, "failed publication changed the catalog")
	for range 2 {
		testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, request))
		testcheck.Equal(t, e.published(e.first.Ref(), request.Export.Name), true, "acknowledged publication is not visible")
	}
}

func TestCommandNamesOneRequest(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	request := e.dynamicMember(e.start("publisher"))
	unnumbered := request
	unnumbered.Command.Turn = 0
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, e.credentials.Token, unnumbered), frame.ErrInvalid, "command without a turn")
	testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, request))
	request.MetadataJSON = `{"label":"changed"}`
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, e.credentials.Token, request), frame.ErrConflict, "one command named two publications")
}

// interruptibleMetadata has a decoder that a test can interrupt once. A
// publication runs it, like any foreign codec, within its request.
type interruptibleMetadata testMetadata

var decoderInterruption atomic.Pointer[func()]

func interruptDecoder(interrupt func()) { decoderInterruption.Store(&interrupt) }

func (interruptibleMetadata) JSONSchemaModel() any { return testMetadata{} }

func (m interruptibleMetadata) MarshalJSON() ([]byte, error) { return json.Marshal(testMetadata(m)) }

func (m *interruptibleMetadata) UnmarshalJSON(raw []byte) error {
	if interrupt := decoderInterruption.Swap(nil); interrupt != nil {
		(*interrupt)()
	}
	return json.Unmarshal(raw, (*testMetadata)(m))
}

func openInterruptiblePublication(t *testing.T) (*bridgeEnvironment, browser.PublicationRequest) {
	t.Helper()
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	point, err := frame.NewPoint[interruptibleMetadata, browser.Object]("test.interruptible", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(point))
	e.plugin, err = frame.Define(frame.Definition{Revision: value.Hash([]byte("interruptible-publication")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{
		ID: "view", Profile: frame.BrowserJS,
		Exports: []frame.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}, {Name: "interruptible", Contract: point.Ref()}},
	}}}})
	testcheck.NoError(t, err)
	request := e.dynamicMember(e.start("publisher"))
	request.Export.Contract = point.Ref()
	return e, request
}

func TestInterruptedPublicationLeavesItsCommandOpen(t *testing.T) {
	e, request := openInterruptiblePublication(t)
	defect := errors.New("metadata decoder failed")
	interruptDecoder(func() { panic(defect) })
	recovered := func() (recovered any) {
		defer func() { recovered = recover() }()
		return e.bridge.Publish(e.ctx, e.credentials.Token, request)
	}()
	testcheck.Equal(t, recovered, any(defect), "panic of the metadata decoder")
	testcheck.Equal(t, e.published(request.Export.Contract, request.Export.Name), false, "interrupted publication reached the catalog")
	testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, request))
	testcheck.Equal(t, e.published(request.Export.Contract, request.Export.Name), true, "acknowledged publication is not visible")
}

func TestWithdrawalJoinsTheRequestItEnds(t *testing.T) {
	e, request := openInterruptiblePublication(t)
	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		interruptDecoder(func() { <-resume })
		published, withdrawn := make(chan error, 1), make(chan error, 1)
		go func() { published <- e.bridge.Publish(t.Context(), e.credentials.Token, request) }()
		synctest.Wait()
		go func() { withdrawn <- e.bridge.Withdraw(t.Context(), e.credentials.Token, request.Command) }()
		synctest.Wait()
		if len(withdrawn) != 0 {
			t.Error("withdrawal was acknowledged while its request was still running")
		}
		close(resume)
		testcheck.ErrorIs(t, <-published, framehost.ErrStaleBinding, "withdrawn publication")
		testcheck.NoError(t, <-withdrawn)
	})
	testcheck.Equal(t, e.published(request.Export.Contract, request.Export.Name), false, "a withdrawn publication remained")
}

func TestRepeatedRequestOutlivesTheOneItJoined(t *testing.T) {
	e, request := openInterruptiblePublication(t)
	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		interruptDecoder(func() { <-resume })
		publish := func(ctx context.Context) <-chan error {
			published := make(chan error, 1)
			go func() { published <- e.bridge.Publish(ctx, e.credentials.Token, request) }()
			synctest.Wait()
			return published
		}
		leaving, leave := context.WithCancel(t.Context())
		original, repeated := publish(leaving), publish(t.Context())
		leave()
		close(resume)
		testcheck.ErrorIs(t, <-original, context.Canceled, "request whose caller left")
		testcheck.NoError(t, <-repeated)
	})
	testcheck.Equal(t, e.published(request.Export.Contract, request.Export.Name), true, "acknowledged publication is not visible")
}
