package main

import (
	"cmp"
	"context"
	"slices"
	"time"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/retirement"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

type statusView struct {
	retirement.View
	Realms []realmView `json:"realms,omitempty"`
}

type realmView struct {
	ID       framehost.RealmID `json:"id"`
	PID      int               `json:"pid"`
	Requests []realmRequest    `json:"requests,omitempty"`
	Wait     *childWaitView    `json:"wait,omitempty"`
}

type childWaitView struct {
	ObservedAt time.Time `json:"observedAt"`
	ExitCode   *int      `json:"exitCode,omitempty"`
	Error      string    `json:"error,omitempty"`
}

func (d *development) status(ctx context.Context) event {
	observedAt := time.Now().UTC()
	d.mu.Lock()
	operation, current := d.operation, d.realm
	d.mu.Unlock()
	if operation == nil {
		return event{Kind: errorEvent, Error: "no development operation"}
	}
	view, refusal := operation.snapshot()
	subject := retirement.Subject{
		Expected:          frame.ReleaseRef{InstallationID: installationID, Release: operation.expected.Release},
		OriginalInstances: view.OriginalInstances,
		Refusal:           refusal,
	}
	var diagnostics statusView
	for _, realm := range []*realmProcess{operation.original, current} {
		if realm == nil {
			continue
		}
		id := realm.credentials.Realm
		if !slices.Contains(subject.Realms, id) {
			subject.Realms = append(subject.Realms, id)
			diagnostics.Realms = append(diagnostics.Realms, realm.observation())
		}
	}
	diagnostics.View = retirement.Observe(ctx, d.host, subject)
	return event{Kind: statusEvent, Operation: &view, ObservedAt: observedAt, Diagnostics: &diagnostics}
}

func (p *realmProcess) observation() realmView {
	observed := realmView{ID: p.credentials.Realm, PID: p.pid}
	p.mu.Lock()
	observed.Requests = lo.MapToSlice(p.pending, func(id uint32, request pendingRequest) realmRequest {
		return realmRequest{ID: id, Method: request.method}
	})
	p.mu.Unlock()
	slices.SortFunc(observed.Requests, func(a, b realmRequest) int { return cmp.Compare(a.ID, b.ID) })
	if p.exited.Completed() {
		exit, err := p.exited.Wait(context.Background())
		observed.Wait = &childWaitView{ObservedAt: exit.observedAt, Error: frame.Diagnostic(err)}
		if exit.process != nil {
			observed.Wait.ExitCode = new(exit.process.ExitCode())
		}
	}
	return observed
}
