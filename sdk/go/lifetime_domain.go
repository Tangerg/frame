package frame

import (
	"context"
)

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
func (l *lifetimeRecord) HasDomain() bool      { return l != nil && l.domain != nil }
