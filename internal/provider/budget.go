package provider

import "context"

// InvocationBound reports whether a provider can enforce a hard upper bound on
// credits spent by an invocation before launching it.
type InvocationBound struct {
	Bounded         bool
	MaxMicroCredits int64
	Reason          string
}

// CostBounder is optionally implemented by providers that can supply an
// enforceable per-invocation credit ceiling before starting a billable call.
type CostBounder interface {
	BoundInvocation(context.Context, Invocation) InvocationBound
}

// BoundInvocation reports whether this manager can bound the invocation's cost.
// Local execution is always zero-credit; billable CLI providers default to
// unbounded unless an explicit hard-capped bounder is configured.
func (m *Manager) BoundInvocation(ctx context.Context, inv Invocation) InvocationBound {
	if inv.Provider == "local" {
		return InvocationBound{
			Bounded:         true,
			MaxMicroCredits: 0,
			Reason:          "local provider consumes zero credits",
		}
	}
	if m != nil && m.InvocationBounder != nil {
		return m.InvocationBounder(ctx, inv)
	}
	return InvocationBound{
		Bounded: false,
		Reason:  inv.Provider + " provider CLI does not enforce a hard per-invocation credit ceiling",
	}
}
