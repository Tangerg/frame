package host_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestRetentionReadKeepsItsOwnersWhileAnotherOwnerRegisters(t *testing.T) {
	admission := framehost.NewAdmission()
	releases := []value.Digest{value.Hash(nil)}
	registerFirst := sync.OnceValue(func() error {
		return admission.RegisterUseOwner(ownerHolding("a-first", releases...))
	})
	original := framehost.UseOwner{ID: "consumer.documents", Held: func(context.Context, framehost.InstallationID) ([]value.Digest, error) {
		return releases, registerFirst()
	}}
	if err := admission.RegisterUseOwner(original); err != nil {
		t.Fatal(err)
	}
	if err := admission.RegisterUseOwner(ownerHolding("z-last", releases...)); err != nil {
		t.Fatal(err)
	}

	for _, want := range [][]string{{original.ID, "z-last"}, {"a-first", original.ID, "z-last"}} {
		rows, err := admission.Retained(t.Context(), "installation")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range rows {
			got = append(got, row.OwnerID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("retained owners = %v, want %v", got, want)
		}
	}
}

func TestUseOwnerRegistrationCapturesIdentityAndReader(t *testing.T) {
	admission := framehost.NewAdmission()
	owners := []framehost.UseOwner{
		ownerHolding("owner-z", value.Hash([]byte("z"))),
		ownerHolding("owner-a", value.Hash([]byte("a"))),
	}
	testHost(t, framehost.Config{Authority: admission, UseOwners: owners})
	clear(owners)
	got, err := admission.Retained(t.Context(), "installation")
	if err != nil {
		t.Fatal(err)
	}
	want := []framehost.RetainedDependency{
		{OwnerID: "owner-a", Dependency: framehost.ReleaseRef{InstallationID: "installation", Release: value.Hash([]byte("a"))}},
		{OwnerID: "owner-z", Dependency: framehost.ReleaseRef{InstallationID: "installation", Release: value.Hash([]byte("z"))}},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("retained = %+v, want %+v", got, want)
	}
}
