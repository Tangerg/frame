package frame

import (
	"context"
)

// LifetimeDomain marks the lifetimes that one owner created. The byte gives
// every domain an address of its own, by which Owns tells them apart.
type LifetimeDomain struct{ _ byte }

func (d *LifetimeDomain) NewLifetime(parent context.Context) Lifetime {
	if d == nil {
		panic(ErrInvalid)
	}
	l := NewLifetime(parent)
	l.domain = d
	return l
}

func (d *LifetimeDomain) Owns(l Lifetime) bool { return d != nil && l.Valid() && l.domain == d }

func (l *lifetimeRecord) HasDomain() bool { return l != nil && l.domain != nil }
