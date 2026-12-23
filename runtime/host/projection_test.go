package host

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestContractMembersMatchLivePublicationsAtEveryRevision(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	point, err := frame.NewPoint[string, string]("projection.members", "1")
	testcheck.NoError(t, err)
	catalog := newCatalog(64)
	type read struct{ actual, expected contractMembers }
	var reads []read
	record := func() {
		live := make([]*catalogMember, 0, len(catalog.live))
		for _, value := range catalog.live {
			live = append(live, value.catalogMember)
		}
		slices.SortFunc(live, (*catalogMember).compare)
		reads = append(reads, read{actual: catalog.contracts[point.Ref()], expected: contractMembers{revision: uint64(len(reads) + 1), members: live}})
	}
	var ids []string
	for i := range 32 {
		unit := frame.UnitRef{InstallationID: frame.InstallationID(fmt.Sprintf("plugin%d", i%16)), Release: framevalue.Hash(nil), UnitID: "main"}
		value := newPublication(&preparedExport{source: unit.Export("member", point.Ref()), instance: &unitInstance{}}, true)
		ids = append(ids, value.id)
		catalog.publish(value)
		record()
	}
	random.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	for _, id := range ids {
		if !catalog.withdraw(id) {
			t.Fatalf("live publication %s was not withdrawn", id)
		}
		record()
	}
	for _, read := range reads {
		if read.actual.revision != read.expected.revision || !slices.Equal(read.actual.members, read.expected.members) {
			t.Fatalf("revision %d has %d members; recomputing revision %d finds %d", read.actual.revision, len(read.actual.members), read.expected.revision, len(read.expected.members))
		}
	}
}

func TestCaptureRefusesMembersWhoseUnitsWereSetUpDifferently(t *testing.T) {
	point, err := frame.NewPoint[string, string]("projection.capture", "1")
	testcheck.NoError(t, err)
	shared := UnitBinding{Source: frame.UnitRef{InstallationID: "shared", Release: framevalue.Hash(nil), UnitID: "main"}, Configuration: framevalue.Hash(nil)}
	reconfigured := shared
	reconfigured.Configuration = framevalue.Hash([]byte("other"))
	member := func(id frame.InstallationID, provider UnitBinding) *catalogMember {
		consumer := UnitBinding{Source: frame.UnitRef{InstallationID: id, Release: framevalue.Hash([]byte(id)), UnitID: "main"}, Configuration: framevalue.Hash(nil)}
		return &catalogMember{id: string(id), instanceID: string(id), source: consumer.Source.Export("member", point.Ref()), units: []UnitBinding{provider, consumer}}
	}
	for _, test := range []struct {
		name     string
		provider UnitBinding
		want     error
	}{
		{"same setup", shared, nil},
		{"another setup", reconfigured, frame.ErrInvalid},
	} {
		members := []*catalogMember{member("first", shared), member("second", test.provider)}
		snapshot := Snapshot{&catalogSnapshot{points: map[frame.ContractRef]contractMembers{point.Ref(): {members: members}}}}
		candidates, err := snapshot.Candidates(point.Ref())
		testcheck.NoError(t, err)
		selection, err := SelectRefs(snapshot, point.Ref(), "all", candidates...)
		testcheck.NoError(t, err)
		_, err = Capture(snapshot, selection)
		testcheck.ErrorIs(t, err, test.want, test.name)
	}
}

func TestBindingComparisonMatchesCanonicalIdentity(t *testing.T) {
	contract, err := frame.NewContract[string]("projection.binding", "1")
	testcheck.NoError(t, err)
	unit := func(id frame.InstallationID, imports ...ImportBinding) UnitBinding {
		return UnitBinding{Source: frame.UnitRef{InstallationID: id, Release: framevalue.Hash([]byte(id)), UnitID: "main"}, Configuration: framevalue.Hash(nil), Imports: imports}
	}
	export := func(unit UnitBinding) frame.ExportRef { return unit.Source.Export("value", contract.Ref()) }
	slot := func(name string, providers ...frame.ExportRef) ImportBinding {
		return ImportBinding{ImportRequirement: frame.ImportRequirement{Slot: name, Contract: contract.Ref(), Optional: true}, Providers: providers}
	}
	first, second := unit("first"), unit("second")
	left := unit("left", slot("one", export(first)), slot("two", export(second)))
	right := unit("right", slot("one", export(second)))
	original := BindingSnapshot{Roots: []frame.ExportRef{export(left), export(right)}, UnitRoots: []frame.UnitRef{left.Source, right.Source}, Units: []UnitBinding{first, second, left, right}, Selection: framevalue.Hash([]byte("rule"))}
	for name, change := range map[string]func(*BindingSnapshot){
		"nothing":         func(*BindingSnapshot) {},
		"unit order":      func(b *BindingSnapshot) { slices.Reverse(b.Units) },
		"slot order":      func(b *BindingSnapshot) { slices.Reverse(b.Units[2].Imports) },
		"root order":      func(b *BindingSnapshot) { slices.Reverse(b.Roots) },
		"unit root order": func(b *BindingSnapshot) { slices.Reverse(b.UnitRoots) },
		"selection":       func(b *BindingSnapshot) { b.Selection = framevalue.Digest{} },
		"configuration":   func(b *BindingSnapshot) { b.Units[0].Configuration = framevalue.Hash([]byte("next")) },
		"provider":        func(b *BindingSnapshot) { b.Units[3].Imports[0].Providers[0] = export(first) },
		"requirement":     func(b *BindingSnapshot) { b.Units[3].Imports[0].Optional = false },
		"absence": func(b *BindingSnapshot) {
			b.Units[2].Imports[0].Providers, b.Units[3].Imports[0].Providers = nil, []frame.ExportRef{export(first)}
		},
		"unit count": func(b *BindingSnapshot) {
			b.Roots, b.UnitRoots, b.Units = b.Roots[1:], b.UnitRoots[1:], []UnitBinding{second, right.Clone()}
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := original.Clone()
			change(&changed)
			originalID, err := original.Identity()
			testcheck.NoError(t, err)
			changedID, err := changed.Identity()
			testcheck.NoError(t, err)
			testcheck.Equal(t, original.sameIdentity(changed), originalID == changedID, "structural comparison against the durable identity")
		})
	}
}
