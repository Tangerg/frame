package frame

import (
	"context"
	"fmt"
)

type ReleaseState string

const (
	ResourceReleased    ReleaseState = "released"
	ResourceUnconfirmed ReleaseState = "unconfirmed"
)

func (ReleaseState) JSONSchemaEnum() []string {
	return []string{string(ResourceReleased), string(ResourceUnconfirmed)}
}

// Resource is owned work. Cancel only requests cancellation. The state Close
// returns decides whether the resource is released: an error alone never
// does.
type Resource struct {
	Name   string
	Cancel func(error)
	Close  func(context.Context) (ReleaseState, error)
}

type cleanupState uint8

const (
	cleanupPending cleanupState = iota
	cleanupRunning
	cleanupFinished
)

type resourceEntry struct {
	resource     Resource
	dependencies []*resourceEntry
	consumers    int
	index        int
	cleanup      cleanupState
	released     bool
}

func (e *resourceEntry) takeCancellation() func(error) {
	notify := e.resource.Cancel
	e.resource.Cancel = nil
	return notify
}

// ResourceHandle refers to one owned resource. The zero handle refers to none.
type ResourceHandle struct {
	lifetime *lifetimeRecord
	entry    *resourceEntry
}

func (h ResourceHandle) OwnerID() LifetimeID { return LifetimeID{h.lifetime} }

func (h ResourceHandle) Valid() bool { return h.entry != nil }

// Own closes resource after all work has finished and before its dependencies.
// Resources that do not depend on each other close at the same time.
func (l *lifetimeRecord) Own(resource Resource, dependencies ...ResourceHandle) (ResourceHandle, error) {
	if l == nil {
		return ResourceHandle{}, errNoLifetime
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closingLocked() {
		return ResourceHandle{}, errLifetimeClosed
	}
	return l.ownLocked(resource, dependencies)
}

func (l *lifetimeRecord) ownLocked(resource Resource, dependencies []ResourceHandle) (ResourceHandle, error) {
	if resource.Name == "" || resource.Close == nil {
		return ResourceHandle{}, fmt.Errorf("%w: a resource needs a name and a function to close it", ErrInvalid)
	}
	if len(l.resources) >= l.limits.MaxResources {
		return ResourceHandle{}, fmt.Errorf("%w: the lifetime can own %d resources", ErrCapacity, l.limits.MaxResources)
	}
	resource.Name = boundedDiagnostic(resource.Name)
	entry := &resourceEntry{resource: resource, index: len(l.resources)}
	seen := make(map[*resourceEntry]bool)
	for _, dependency := range dependencies {
		if !dependency.Valid() || dependency.lifetime != l || dependency.entry.released {
			return ResourceHandle{}, fmt.Errorf("%w: a dependency of resource %s is released or belongs to another lifetime", ErrInvalid, resource.Name)
		}
		if seen[dependency.entry] {
			continue
		}
		seen[dependency.entry] = true
		entry.dependencies = append(entry.dependencies, dependency.entry)
	}
	for _, dependency := range entry.dependencies {
		dependency.consumers++
	}
	l.resources = append(l.resources, entry)
	return ResourceHandle{lifetime: l, entry: entry}, nil
}

func cleanupResource(name string, closeResource func() error) Resource {
	resource := Resource{Name: name}
	if closeResource != nil {
		resource.Close = func(context.Context) (ReleaseState, error) {
			if err := closeResource(); err != nil {
				return ResourceUnconfirmed, err
			}
			return ResourceReleased, nil
		}
	}
	return resource
}

func (l *lifetimeRecord) Cleanup(name string, closeResource func() error, dependencies ...ResourceHandle) (ResourceHandle, error) {
	return l.Own(cleanupResource(name, closeResource), dependencies...)
}

func (h ResourceHandle) ConfirmReleased(diagnostic error) error {
	if !h.Valid() {
		return fmt.Errorf("%w: the ResourceHandle is empty", ErrInvalid)
	}
	failure := captureCloseFailure(diagnostic)
	l := h.lifetime
	l.mu.Lock()
	defer l.mu.Unlock()
	if h.entry.released {
		return nil
	}
	h.entry.released = true
	l.recordFailureLocked(h.entry.resource.Name, failure)
	if h.entry.cleanup != cleanupRunning {
		l.forgetResourceLocked(h.entry)
		l.settleCleanupLocked()
	}
	return nil
}
