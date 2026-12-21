// Package transport binds approved host preparations to duplex channels.
package transport

import (
	"context"
	"io"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// Protocol binds a Frame execution profile to a conversation on an attached
// child. Prepare must validate the frozen declaration and its own frame limit
// before launch and return a non-nil Connection on success without acquiring
// resources. The driver alone owns launch, attach and exit proof.
type Protocol interface {
	Profile() frame.Profile
	Prepare(setup framehost.Setup, metadata ExportMetadata, maxFrameBytes int) (Connection, error)
}

// Connection is private to one execution. Attaching a stream consumes the
// connection even when the handshake fails. Connect must honor cancellation so
// retirement can join preparation before attempting protocol shutdown on the
// original stream. Close follows every Connect, including failed handshakes, and
// must join its host-side work before returning. The driver owns final stream
// closure and process exit proof.
type Connection interface {
	Connect(context.Context, io.ReadWriteCloser) ([]frame.ExportValue, error)
	Close(context.Context) error
}

type ExportMetadata map[string]value.JSON

func (m ExportMetadata) Export(decl frame.ExportDeclaration, service frame.Service) frame.ExportValue {
	v := frame.ExportValue{ExportDeclaration: decl, Value: service}
	if metadata, exists := m[decl.Name]; exists {
		v.Metadata = metadata
	}
	return v
}
