package host

import (
	"maps"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
)

// Records own membership. replace is also the write boundary for the export
// index, and plans may retain its sorted slices across later transitions.
type installationSet struct {
	records map[frame.InstallationID]*installed
	exports map[frame.ContractRef]*contractExports
}

type contractExports struct {
	members map[frame.ExportRef]struct{}
	sorted  []frame.ExportRef
}

func newInstallationSet(size int) installationSet {
	return installationSet{records: make(map[frame.InstallationID]*installed, size), exports: make(map[frame.ContractRef]*contractExports)}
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
		exports := s.exports[ref.Contract]
		delete(exports.members, ref)
		if len(exports.members) == 0 {
			delete(s.exports, ref.Contract)
		} else {
			exports.sorted = nil
		}
	}
	for ref := range next.declaredExports {
		exports := s.exports[ref.Contract]
		if exports == nil {
			exports = &contractExports{members: make(map[frame.ExportRef]struct{})}
			s.exports[ref.Contract] = exports
		}
		exports.members[ref] = struct{}{}
		exports.sorted = nil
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
	exports := s.exports[contract]
	if exports == nil {
		return nil
	}
	if exports.sorted == nil {
		refs := slices.AppendSeq(make([]frame.ExportRef, 0, len(exports.members)), maps.Keys(exports.members))
		slices.SortFunc(refs, frame.ExportRef.Compare)
		exports.sorted = refs
	}
	return exports.sorted
}
