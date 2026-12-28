package duplex

import (
	"context"
	"encoding/json/jsontext"
	"sync/atomic"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
)

type Callbacks struct {
	Peer     *Peer
	Enabled  atomic.Bool
	Lifetime frame.Lifetime
	Services map[string]frame.Service
	Chunks   Deliveries
}

func (s *Callbacks) Dispatch(ctx context.Context, method string, raw jsontext.Value) (framevalue.JSON, error) {
	if method == spec.Methods.Chunk {
		return s.Chunks.Receive(ctx, raw)
	}
	if method != spec.Methods.Call || !s.Enabled.Load() {
		return framevalue.JSON{}, &wire.Problem{Code: spec.Errors.Closed, Message: "a unit can only call its imports, and only while it is active"}
	}
	work, err := s.Lifetime.Enter(ctx)
	if err != nil {
		return framevalue.JSON{}, AdmissionError(err)
	}
	defer work.Finish()
	return DispatchCall(work.Context(), s.Peer, s.Services, raw)
}
