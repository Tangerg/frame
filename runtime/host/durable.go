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

// Authority supplies a Host's admission and storage. The Host calls BindHost
// once. Without a Durable the Host forgets everything when it closes.
type Authority interface {
	BindHost() (Admission, Durable)
}

// Durable persists installations and execution protection for one epoch. When
// it is opened again with installations, admission requires recovery until
// the application has restored the Host and its other owners.
type Durable interface {
	Epoch() uint64
	InstallationStore
	ExecutionProtection
}

func (a Admission) BindHost() (Admission, Durable) { return a, nil }

const volatileEpoch = 1

func (h *hostState) Epoch() uint64 {
	if h.durable == nil {
		return volatileEpoch
	}
	return h.durable.Epoch()
}

func (h *hostState) Durable() Durable { return h.durable }
