package provider

import (
	"context"
	"strings"
	"testing"
)

func TestManagerBoundInvocation(t *testing.T) {
	ctx := context.Background()

	var m Manager
	var _ CostBounder = &m

	localBound := m.BoundInvocation(ctx, Invocation{Provider: "local", Model: "qwen3.8:27b"})
	if !localBound.Bounded || localBound.MaxMicroCredits != 0 {
		t.Fatalf("expected local invocation to be bounded at 0 micro-credits, got %+v", localBound)
	}

	billableBound := m.BoundInvocation(ctx, Invocation{Provider: "codex", Model: "gpt-6.1-sol"})
	if billableBound.Bounded || billableBound.MaxMicroCredits != 0 || !strings.Contains(billableBound.Reason, "codex") {
		t.Fatalf("expected default billable invocation to be unbounded, got %+v", billableBound)
	}

	m.InvocationBounder = func(_ context.Context, inv Invocation) InvocationBound {
		return InvocationBound{
			Bounded:         true,
			MaxMicroCredits: 500_000,
			Reason:          "hard cap for " + inv.Provider,
		}
	}
	customBound := m.BoundInvocation(ctx, Invocation{Provider: "codex", Model: "gpt-6.1-sol"})
	if !customBound.Bounded || customBound.MaxMicroCredits != 500_000 || !strings.Contains(customBound.Reason, "codex") {
		t.Fatalf("expected custom bounder to return 500_000 micro-credits, got %+v", customBound)
	}
	// Local provider always stays bounded at 0 even if InvocationBounder is configured.
	localWithBounder := m.BoundInvocation(ctx, Invocation{Provider: "local", Model: "qwen3.8:27b"})
	if !localWithBounder.Bounded || localWithBounder.MaxMicroCredits != 0 {
		t.Fatalf("expected local invocation to remain bounded at 0, got %+v", localWithBounder)
	}
}
