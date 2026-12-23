package call

import "context"

type invocationKey struct{}

// WithInvocation makes Frame transports relay invocation with every call made
// under the returned context.
func WithInvocation(ctx context.Context, invocation Invocation) (context.Context, error) {
	if err := invocation.Validate(); err != nil {
		return nil, err
	}
	return context.WithValue(ctx, invocationKey{}, invocation), nil
}

// InvocationFrom returns what the caller claims. The receiving owner decides
// what that authorizes.
func InvocationFrom(ctx context.Context) (Invocation, bool) {
	invocation, found := ctx.Value(invocationKey{}).(Invocation)
	return invocation, found
}
