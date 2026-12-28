// Package transport runs the protocol between a Host and a unit in another
// process.
package transport

import (
	"context"
	"io"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Protocol runs units of one profile on the streams of their processes. Prepare
// checks the declaration before the process starts. It must not acquire
// resources, because a Connection is closed only after Connect was called.
type Protocol interface {
	Profile() frame.Profile
	Prepare(setup framehost.Setup, metadata ExportMetadata, maxFrameBytes int) (Connection, error)
}

// Connection serves one execution. Connect is called at most once, with a
// context that ends with the preparation. Close follows every Connect, even a
// failed one, and returns once the host-side work has ended. The driver closes
// the stream after Close, or under it when the close deadline passes.
type Connection interface {
	Connect(context.Context, io.ReadWriteCloser) ([]frame.ExportValue, error)
	Close(context.Context) error
}

type ExportMetadata map[string]framevalue.JSON

func (m ExportMetadata) Export(decl frame.ExportDeclaration, service frame.Service) frame.ExportValue {
	v := frame.ExportValue{ExportDeclaration: decl, Value: service}
	if metadata, exists := m[decl.Name]; exists {
		v.Metadata = metadata
	}
	return v
}
