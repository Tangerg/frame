package duplex

import (
	"context"
	"encoding/json/jsontext"
	"sync/atomic"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/wire"
)

type Callbacks struct {
	Peer     *Peer
	Enabled  atomic.Bool
	Lifetime frame.Lifetime
	Services map[string]frame.Service
	Chunks   Deliveries
}

func (s *Callbacks) Dispatch(ctx context.Context, method string, raw jsontext.Value) (jsontext.Value, error) {
	if method == spec.Methods.Chunk {
		return s.Chunks.Receive(ctx, raw)
	}
	if method != spec.Methods.Call || !s.Enabled.Load() {
		return nil, &wire.Problem{Code: spec.Errors.Closed, Message: "instance is not active"}
	}
	work, err := s.Lifetime.Enter(ctx)
	if err != nil {
		return nil, AdmissionError(err)
	}
	defer work.Finish()
	return DispatchCall(work.Context(), s.Peer, s.Services, raw)
}
