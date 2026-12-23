package host

import "github.com/Tangerg/frame/sdk/go"

// groupedIndex files members under a shared key, which exists only while it has
// members.
type groupedIndex[Key, Member comparable, Value any] map[Key]map[Member]Value

func (x groupedIndex[Key, Member, Value]) put(key Key, member Member, value Value) {
	group := x[key]
	if group == nil {
		group = make(map[Member]Value)
		x[key] = group
	}
	group[member] = value
}

func (x groupedIndex[Key, Member, Value]) remove(key Key, member Member) {
	group := x[key]
	delete(group, member)
	if len(group) == 0 {
		delete(x, key)
	}
}

// Both runtime owners index their original immutable binding under the Host
// lock. A binding carries at most one release per installation.
type bindingDependents[Member comparable] groupedIndex[frame.InstallationID, Member, *UnitBinding]

func (d bindingDependents[Member]) add(member Member, binding BindingSnapshot) {
	index := groupedIndex[frame.InstallationID, Member, *UnitBinding](d)
	for i := range binding.Units {
		unit := &binding.Units[i]
		index.put(unit.Source.InstallationID, member, unit)
	}
}

func (d bindingDependents[Member]) remove(member Member, binding BindingSnapshot) {
	index := groupedIndex[frame.InstallationID, Member, *UnitBinding](d)
	for _, unit := range binding.Units {
		index.remove(unit.Source.InstallationID, member)
	}
}
