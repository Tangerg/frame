package host

type CommitState string

const (
	Committed           CommitState = "committed"
	NotCommitted        CommitState = "notCommitted"
	CommitIndeterminate CommitState = "indeterminate"
)

func (CommitState) JSONSchemaEnum() []string {
	return []string{string(Committed), string(NotCommitted), string(CommitIndeterminate)}
}

// Authority binds a Host to its original admission gate and storage. The Host
// calls BindHost once. Return a stable storage handle, or nil for a volatile Host.
type Authority interface {
	BindHost() (Admission, Durable)
}

// Durable persists installation and execution protection in its creation epoch.
// An authority reopened with retained installations fences admission until the
// composition root has restored the catalog alongside its other owners.
type Durable interface {
	Epoch() uint64
	InstallationStore
	ExecutionProtection
}

func (a Admission) BindHost() (Admission, Durable) { return a, nil }

// volatileEpoch numbers the single creation generation of a Host without a
// Durable authority: no older epoch can hold work that must be fenced.
const volatileEpoch = 1

func (h *hostState) Epoch() uint64 {
	if h.durable == nil {
		return volatileEpoch
	}
	return h.durable.Epoch()
}

// Durable returns the storage captured when the Host bound its authority.
func (h *hostState) Durable() Durable { return h.durable }
