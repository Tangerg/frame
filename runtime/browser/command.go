package browser

import (
	"context"
	"fmt"
	"sync"

	"github.com/Tangerg/frame/internal/operation"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type creation interface {
	withdraw(context.Context) error
}

type commands struct {
	mu    sync.Mutex
	slots map[uint16]*command
}

func (c *commands) at(id CommandID) *command {
	c.mu.Lock()
	defer c.mu.Unlock()
	latest := c.slots[id.Slot]
	if latest == nil || latest.turn < id.Turn {
		if c.slots == nil {
			c.slots = make(map[uint16]*command)
		}
		latest = newCommand(id.Turn)
		c.slots[id.Slot] = latest
	}
	if latest.turn != id.Turn {
		return nil
	}
	return latest
}

type command struct {
	turn uint32
	open context.Context
	end  context.CancelFunc

	mu      sync.Mutex
	request framevalue.Digest
	attempt *operation.Completion[creation]
}

func newCommand(turn uint32) *command {
	open, end := context.WithCancel(context.Background())
	return &command{turn: turn, open: open, end: end}
}

var (
	errCommandOver        = tell(framehost.ErrStaleBinding, "the command was withdrawn, or a later one has replaced it")
	errCommandInterrupted = fmt.Errorf("%w: the command was interrupted", framehost.ErrUnavailable)
)

func (c *command) perform(ctx context.Context, request framevalue.Digest, create func(context.Context) (creation, error)) (creation, error) {
	for {
		attempt, begun, err := c.claim(request)
		if err != nil {
			return nil, err
		}
		if begun {
			return c.run(ctx, attempt, create)
		}
		created, err := attempt.Wait(ctx)
		if decides(err) || ctx.Err() != nil {
			return created, err
		}
	}
}

func (c *command) claim(request framevalue.Digest) (attempt *operation.Completion[creation], begun bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.open.Err() != nil:
		return nil, false, errCommandOver
	case c.request.IsZero():
		c.request = request
	case c.request != request:
		return nil, false, tell(frame.ErrConflict, "the command was already used for another request")
	}
	if c.attempt != nil {
		return c.attempt, false, nil
	}
	c.attempt = operation.NewCompletion[creation]()
	return c.attempt, true, nil
}

func (c *command) run(ctx context.Context, attempt *operation.Completion[creation], create func(context.Context) (creation, error)) (created creation, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(c.open, func() { cancel(errCommandOver) })()
	err = errCommandInterrupted
	defer func() {
		if !decides(err) {
			c.forget()
		}
		attempt.Complete(created, err)
	}()
	return create(ctx)
}

func (c *command) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attempt = nil
}

func decides(err error) bool { return err == nil || problemOf(err).refuses }

func (c *command) withdraw(ctx context.Context) error {
	attempt := c.revoke()
	if attempt == nil {
		return nil
	}
	if _, err := operation.Await(ctx, attempt.Done()); err != nil {
		return err
	}
	created, err := attempt.Wait(ctx)
	if err != nil {
		return nil
	}
	return created.withdraw(ctx)
}

func (c *command) revoke() *operation.Completion[creation] {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.end()
	return c.attempt
}

func (b *Bridge) perform(ctx context.Context, token string, id CommandID, request any, create func(context.Context, *realmSession) (creation, error)) (creation, error) {
	session, err := b.anySession(token)
	if err != nil {
		return nil, err
	}
	if id.Turn == 0 {
		return nil, tell(frame.ErrInvalid, "the turn of a command starts at 1")
	}
	digest, err := requestDigest(request)
	if err != nil {
		return nil, err
	}
	command := session.commands.at(id)
	if command == nil {
		return nil, errCommandOver
	}
	return command.perform(ctx, digest, func(ctx context.Context) (creation, error) { return create(ctx, session) })
}

// Withdraw ends a command and what it created. It may arrive before the request
// that it ends, which then creates nothing. It does nothing once the slot holds
// a later command.
func (b *Bridge) Withdraw(ctx context.Context, token string, id CommandID) error {
	session, err := b.anySession(token)
	if err != nil {
		return err
	}
	command := session.commands.at(id)
	if command == nil {
		return nil
	}
	return command.withdraw(ctx)
}
