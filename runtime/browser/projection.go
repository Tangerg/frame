package browser

import (
	"context"
	"math"
	"strconv"
	"time"

	"github.com/Tangerg/frame/sdk/go"
)

const pollWaitLimit = 15 * time.Second

// Poll reads a complete pending projection. A waiting reader holds no bridge
// lock while idle. Returning the unchanged projection periodically bounds an
// HTTP observation even if the Realm gains no work.
func (b *Bridge) Poll(ctx context.Context, token string, request PollRequest) (Poll, error) {
	session, err := b.anySession(token)
	if err != nil {
		return Poll{}, err
	}
	var timeout <-chan time.Time
	if request.After != "" {
		timer := time.NewTimer(pollWaitLimit)
		defer timer.Stop()
		timeout = timer.C
	}
	for {
		if err := frame.ContextError(ctx); err != nil {
			return Poll{}, err
		}
		b.mu.Lock()
		result := session.pendingLocked()
		if result.Revision != request.After {
			b.mu.Unlock()
			return result, nil
		}
		if session.changes == nil {
			session.changes = make(chan struct{})
		}
		changes := session.changes
		b.mu.Unlock()
		select {
		case <-changes:
		case <-timeout:
			request.After = ""
		case <-ctx.Done():
			return Poll{}, frame.ContextError(ctx)
		}
	}
}

func (s *realmSession) pendingLocked() Poll {
	result := Poll{Realm: s.realm, Revision: strconv.FormatUint(s.revision, 10), Sealed: s.sealed, Plans: []LocalPlan{}, Fences: []ExitScope{}}
	for id, entry := range s.executions {
		if entry.offered && entry.ready.IsZero() && !entry.fenced {
			result.Plans = append(result.Plans, entry.plan)
		}
		if entry.draining() {
			result.Fences = append(result.Fences, ExitScope{ExecutionID: id})
		}
		for _, use := range entry.uses {
			if use.draining() {
				result.Fences = append(result.Fences, use.acquired.Scope())
			}
		}
	}
	return result
}

// Only work the Runtime has yet to see advances the projection. Settling a plan
// or fence removes it without waking a reader that would find nothing to do.
func (s *realmSession) advanceProjection() {
	s.revision++
	if s.changes != nil {
		close(s.changes)
		s.changes = nil
	}
}

func encodedSize(value any) (int64, error) {
	encoded, err := marshalControl(value)
	return int64(len(encoded)), err
}

func (b *Bridge) checkResponse(output any) error {
	size, err := encodedSize(output)
	if err != nil {
		return err
	}
	if size > b.config.MaxMessageBytes {
		return frame.ErrCapacity
	}
	return nil
}

// reserveProjectionLocked keeps the complete projection transportable. A plan
// outweighs its execution's fence and every request that execution has to be
// able to send, so its bytes cover them too.
func (b *Bridge) reserveProjectionLocked(session *realmSession, member any) (int64, error) {
	header, err := encodedSize(Poll{Realm: session.realm, Revision: strconv.FormatUint(math.MaxUint64, 10), Plans: []LocalPlan{}, Fences: []ExitScope{}})
	if err != nil {
		return 0, err
	}
	size, err := encodedSize(member)
	if err != nil {
		return 0, err
	}
	size += int64(len(","))
	if size > b.config.MaxMessageBytes-header-session.projectionBytes {
		return 0, frame.ErrCapacity
	}
	session.projectionBytes += size
	return size, nil
}
