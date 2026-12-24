package browser

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
)

func TestControlIdentityFollowsThePublishedOperations(t *testing.T) {
	methods := slices.Clone(controlMethods)
	slices.Reverse(methods)
	if reordered, err := protocolIdentity(methods); err != nil || reordered != Protocol {
		t.Fatalf("dispatch order changed the protocol: %s", reordered)
	}
	for i, method := range methods {
		if method.name != "ready" {
			continue
		}
		methods[i].effect = observes
		if changed, err := protocolIdentity(methods); err != nil || changed == Protocol {
			t.Fatal("changing retry semantics preserved the protocol")
		}
		methods[i] = method
		methods[i].input = payload[ExitScope]()
		if changed, err := protocolIdentity(methods); err != nil || changed == Protocol {
			t.Fatal("changing the Ready input preserved the protocol")
		}
		return
	}
	t.Fatal("missing Ready operation")
}

func TestAnUnknownOutcomeHidesTheCauseThatAPageMayRead(t *testing.T) {
	problem, explained := answer(errors.Join(tell(frame.ErrInvalid, "the input is not valid"), sqlite.ErrIndeterminate))
	if explained || problem.code != uncertainProblem.code || problem.message != uncertainProblem.message {
		t.Fatalf("answer: explained=%t, %+v", explained, problem)
	}
}

func TestOnlyAnUnknownOutcomeIsLoggedAfterThePageHasLeft(t *testing.T) {
	var log bytes.Buffer
	host, err := framehost.New(t.Context(), framehost.Config{Log: slog.New(slog.NewTextHandler(&log, nil))})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _, _ = host.Close(context.Background()) })
	bridge := &Bridge{config: BridgeConfig{Host: host}}
	left, leave := context.WithCancel(t.Context())
	leave()
	bridge.logFailure(left, "realm", "acquire", problemOf(left.Err()), left.Err())
	bridge.logFailure(left, "realm", "acquire", problemOf(sqlite.ErrIndeterminate), sqlite.ErrIndeterminate)
	if entries := log.String(); strings.Count(entries, "\n") != 1 || !strings.Contains(entries, sqlite.ErrIndeterminate.Error()) {
		t.Fatalf("log: %s", entries)
	}
}

func FuzzRealmCredentialIdentity(f *testing.F) {
	for _, id := range []string{"realm", "realm:epoch", "realm.with.dots", "窗口.原始", ""} {
		f.Add(id)
	}
	key := realmSigner{1}
	f.Fuzz(func(t *testing.T, id string) {
		realm := framehost.RealmID(id)
		valid := realm.Validate() == nil
		decoded, admitted := key.authenticate(key.token(realm))
		if admitted != valid {
			t.Fatalf("credential admission changed the name contract: valid=%t, admitted=%t", valid, admitted)
		}
		if !admitted {
			return
		}
		testcheck.Equal(t, decoded, realm, "credential changed the original Realm")
	})
}
