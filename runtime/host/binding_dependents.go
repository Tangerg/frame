package host

import "github.com/Tangerg/frame/sdk/go"

// Both runtime owners index their original immutable binding under the Host
// lock. A binding carries at most one release per installation.
type bindingDependents[Member comparable] map[frame.InstallationID]map[Member]*UnitBinding

func (d bindingDependents[Member]) add(member Member, binding BindingSnapshot) {
	for i := range binding.Units {
		unit := &binding.Units[i]
		id := unit.Source.InstallationID
		if d[id] == nil {
			d[id] = make(map[Member]*UnitBinding)
		}
		d[id][member] = unit
	}
}

func (d bindingDependents[Member]) remove(member Member, binding BindingSnapshot) {
	for _, unit := range binding.Units {
		id := unit.Source.InstallationID
		delete(d[id], member)
		if len(d[id]) == 0 {
			delete(d, id)
		}
	}
}
