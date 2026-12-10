package call

import "context"

type invocationKey struct{}

// WithInvocation attaches the calling owner's evidence to ctx. Frame transports
// relay it with each call made under the returned context, so work a receiver
// does for that call carries the same evidence into its own calls.
func WithInvocation(ctx context.Context, invocation Invocation) (context.Context, error) {
	if err := invocation.Validate(); err != nil {
		return nil, err
	}
	return context.WithValue(ctx, invocationKey{}, invocation), nil
}

// InvocationFrom returns the evidence attached to ctx. It is the caller's claim;
// the receiving business owner decides what it authorizes.
func InvocationFrom(ctx context.Context) (Invocation, bool) {
	invocation, found := ctx.Value(invocationKey{}).(Invocation)
	return invocation, found
}
