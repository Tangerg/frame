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
type Durable interface {
	Authority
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

// Durable lets an adapter that writes to the same store refuse a Setup issued
// by a Host composed with a different one.
func (h *hostState) Durable() Durable { return h.durable }

func (s Setup) Durable() Durable {
	if s.setupCall == nil {
		return nil
	}
	return s.host.durable
}
