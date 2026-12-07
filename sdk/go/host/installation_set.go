package host

import (
	"maps"
	"slices"
)

// Records own membership. replace is also the write boundary for the export
// index, and plans may retain its sorted slices across later transitions.
type installationSet struct {
	records map[InstallationID]*installed
	exports map[ContractRef]*contractExports
}

type contractExports struct {
	members map[ExportRef]struct{}
	sorted  []ExportRef
}

func newInstallationSet(size int) installationSet {
	return installationSet{records: make(map[InstallationID]*installed, size), exports: make(map[ContractRef]*contractExports)}
}

func (s *installationSet) replace(id InstallationID, next *installed) {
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
			exports = &contractExports{members: make(map[ExportRef]struct{})}
			s.exports[ref.Contract] = exports
		}
		exports.members[ref] = struct{}{}
		exports.sorted = nil
	}
}

func (i *installed) declaredExports(yield func(ExportRef) bool) {
	if i == nil || !i.record.Enabled {
		return
	}
	for _, unit := range i.plugin.units {
		ref := i.record.Unit(unit.Declaration.ID)
		for _, export := range unit.Declaration.Exports {
			if !yield(ref.Export(export.Name, export.Contract)) {
				return
			}
		}
	}
}

func (s *installationSet) candidates(contract ContractRef) []ExportRef {
	exports := s.exports[contract]
	if exports == nil {
		return nil
	}
	if exports.sorted == nil {
		refs := slices.AppendSeq(make([]ExportRef, 0, len(exports.members)), maps.Keys(exports.members))
		slices.SortFunc(refs, ExportRef.compare)
		exports.sorted = refs
	}
	return exports.sorted
}
