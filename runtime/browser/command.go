package browser

import (
	"context"
	"fmt"
	"sync"

	"github.com/Tangerg/frame/internal/operation"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// creation names what a command made and holds none of it. Its resource may end
// earlier, by the exit that covers it, which leaves nothing to withdraw.
type creation interface {
	withdraw(context.Context) error
}

// commands decides which creations of one Realm can still take effect. A copy of
// a request may arrive long after what it created is gone, so this outlives every
// resource. The latest command of a slot is enough to refuse all earlier ones.
type commands struct {
	mu    sync.Mutex
	slots map[uint16]*command
}

// at finds the command that a message names, which begins with the first message
// about it, or nil once its slot has moved on to a later one.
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

// command is one creation that a Runtime asks for, any number of times. What it
// created or why the Host refused it is its answer from then on. An attempt that
// ended in any other way decided nothing, so whoever still asks makes another.
type command struct {
	turn uint32
	// open ends once the command is withdrawn, along with an attempt in progress.
	open context.Context
	end  context.CancelFunc

	mu      sync.Mutex
	request value.Digest
	// attempt is the one in progress or the one that gave the answer.
	attempt *operation.Completion[creation]
}

func newCommand(turn uint32) *command {
	open, end := context.WithCancel(context.Background())
	return &command{turn: turn, open: open, end: end}
}

var (
	errCommandOver        = fmt.Errorf("%w: command is over", framehost.ErrStaleBinding)
	errCommandInterrupted = fmt.Errorf("%w: command interrupted", framehost.ErrUnavailable)
)

// perform answers a request. An attempt runs in the request that began it and
// ends with that one, which a request that joined it must not suffer from.
func (c *command) perform(ctx context.Context, request value.Digest, create func(context.Context) (creation, error)) (creation, error) {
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

func (c *command) claim(request value.Digest) (attempt *operation.Completion[creation], begun bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.open.Err() != nil:
		return nil, false, errCommandOver
	case c.request.IsZero():
		c.request = request
	case c.request != request:
		return nil, false, frame.ErrConflict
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
	// A metadata decoder may panic or exit this goroutine, so only a creation
	// that returns replaces the interruption it started with.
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

// decides reports whether an attempt that ended with err answers its command.
func decides(err error) bool { return err == nil || problemOf(err).refuses }

// withdraw ends the command, so that no request takes effect any more, and then
// what it created. A repeat takes up what an interrupted call left open.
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

// revoke excludes claim, so every attempt either sees the end or is seen here.
func (c *command) revoke() *operation.Completion[creation] {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.end()
	return c.attempt
}

// perform answers the request that a command makes of the token's Realm. All
// that can refuse it belongs to create, because a refusal has to stand as well.
func (b *Bridge) perform(ctx context.Context, token string, id CommandID, request any, create func(context.Context, *realmSession) (creation, error)) (creation, error) {
	session, err := b.anySession(token)
	if err != nil {
		return nil, err
	}
	if id.Turn == 0 {
		return nil, frame.ErrInvalid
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
// it ends, which then creates nothing. A slot that has moved on is done with the
// command already.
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
