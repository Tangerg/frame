package browser

import (
	"slices"
	"testing"
)

func TestControlIdentityFollowsThePublishedOperations(t *testing.T) {
	methods := slices.Clone(controlMethods)
	slices.Reverse(methods)
	if reordered, err := protocolIdentity(methods); err != nil || reordered != Protocol {
		t.Fatalf("dispatch order changed the protocol: %s", reordered)
	}
	for i, method := range methods {
		if method.name != readyMethod {
			continue
		}
		methods[i].effect = observes
		if changed, err := protocolIdentity(methods); err != nil || changed == Protocol {
			t.Fatal("changing retry semantics preserved the protocol")
		}
		methods[i] = method
		methods[i].input = payload[Execution]()
		if changed, err := protocolIdentity(methods); err != nil || changed == Protocol {
			t.Fatal("changing the Ready input preserved the protocol")
		}
		return
	}
	t.Fatal("missing Ready operation")
}
