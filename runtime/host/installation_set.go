package host

import (
	"maps"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
)

// Records own membership. replace is also the write boundary for the export
// index.
type installationSet struct {
	records map[frame.InstallationID]*installed
	exports groupedIndex[frame.ContractRef, frame.ExportRef, struct{}]
	// ordered keeps the sorted exports of a contract until they change. Plans
	// retain these slices, so a change drops one instead of editing it.
	ordered map[frame.ContractRef][]frame.ExportRef
}

func newInstallationSet(size int) installationSet {
	return installationSet{
		records: make(map[frame.InstallationID]*installed, size),
		exports: make(groupedIndex[frame.ContractRef, frame.ExportRef, struct{}]),
		ordered: make(map[frame.ContractRef][]frame.ExportRef),
	}
}

func (s *installationSet) replace(id frame.InstallationID, next *installed) {
	previous := s.records[id]
	if next == nil {
		delete(s.records, id)
	} else {
		s.records[id] = next
	}
	if previous != nil && next != nil && previous.record.Enabled == next.record.Enabled && previous.record.Release == next.record.Release {
		return
	}
	for ref := range previous.declaredExports {
		s.exports.remove(ref.Contract, ref)
		delete(s.ordered, ref.Contract)
	}
	for ref := range next.declaredExports {
		s.exports.put(ref.Contract, ref, struct{}{})
		delete(s.ordered, ref.Contract)
	}
}

func (i *installed) declaredExports(yield func(frame.ExportRef) bool) {
	if i == nil || !i.record.Enabled {
		return
	}
	for _, unit := range i.units {
		ref := i.record.Unit(unit.Declaration.ID)
		for _, export := range unit.Declaration.Exports {
			if !yield(ref.Export(export.Name, export.Contract)) {
				return
			}
		}
	}
}

func (s *installationSet) candidates(contract frame.ContractRef) []frame.ExportRef {
	ordered := s.ordered[contract]
	if exports := s.exports[contract]; ordered == nil && exports != nil {
		ordered = slices.SortedFunc(maps.Keys(exports), frame.ExportRef.Compare)
		s.ordered[contract] = ordered
	}
	return ordered
}
