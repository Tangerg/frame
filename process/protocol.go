package process

import (
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

// Protocol binds a Frame execution profile to a conversation on an attached
// child. Prepare must validate the frozen declaration and its own frame limit
// before launch and must not acquire resources. The driver alone owns launch,
// attach and exit proof.
type Protocol interface {
	Profile() framehost.Profile
	Prepare(setup framehost.Setup, metadata ExportMetadata, maxFrameBytes int) (Connection, error)
}

// Connection is private to one execution. Connect must honor cancellation so
// retirement can join preparation before attempting protocol shutdown on the
// original stream. Close follows every Connect, including failed handshakes, and
// must join its host-side work before returning. The driver owns final stream
// closure and process exit proof.
type Connection interface {
	Connect(context.Context, io.ReadWriteCloser) ([]framehost.ExportValue, error)
	Close(context.Context) error
}

func ValidateFrameLimit(maxFrameBytes int) error {
	if maxFrameBytes <= 0 || maxFrameBytes > wire.MaxFrameBytes {
		return fmt.Errorf("%w: process frame limit must be between 1 and %d bytes", frame.ErrInvalid, wire.MaxFrameBytes)
	}
	return nil
}

type ExportMetadata map[string]value.JSON

func (m ExportMetadata) Export(decl framehost.ExportDeclaration, service frame.Service) framehost.ExportValue {
	v := framehost.ExportValue{Name: decl.Name, Contract: decl.Contract, Value: service}
	if metadata, exists := m[decl.Name]; exists {
		v.Metadata = metadata
	}
	return v
}

type attachment struct {
	io.ReadWriteCloser
	once sync.Once
	err  error
}

func (a *attachment) Close() error {
	a.once.Do(func() { a.err = a.ReadWriteCloser.Close() })
	return a.err
}
