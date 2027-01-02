package evolution

import (
	"strings"
	"testing"
)

func TestAlertGroupingOfferNegotiationAndBaseProfileIsolation(t *testing.T) {
	if len(AlertGroupingOffer) > 512 {
		t.Fatalf("AlertGroupingOffer exceeds 512-byte discovery query bound: %d", len(AlertGroupingOffer))
	}
	if SupportsAlertGroupingV2("command.messages") {
		t.Fatal("command.messages must stay on the zero-discovery frozen v1 hot path")
	}

	m, err := Negotiate(AlertGroupingOffer, "0.4.0", map[string]string{})
	if err != nil {
		t.Fatalf("Negotiate(AlertGroupingOffer) failed: %v", err)
	}
	if err := Validate(m, AlertGroupingOffer); err != nil {
		t.Fatalf("Validate(AlertGroupingOffer) failed: %v", err)
	}
	expected := strings.Split(AlertGroupingOffer, ",")
	if len(m.Selected) != len(expected) || len(m.Unsupported) != 0 {
		t.Fatalf("unexpected alert grouping selection: selected=%v unsupported=%v", m.Selected, m.Unsupported)
	}
	for _, op := range expected {
		base := strings.TrimSuffix(op, ".v2")
		if m.Selected[base] != op {
			t.Fatalf("expected %s -> %s, got %q", base, op, m.Selected[base])
		}
	}

	// Base foundation-1 profile must remain unchanged and not advertise alert grouping v2.
	baseManifest, err := Negotiate(Profile, "0.4.0", map[string]string{})
	if err != nil {
		t.Fatalf("Negotiate(Profile) failed: %v", err)
	}
	if _, exists := baseManifest.Selected["query.messages"]; exists {
		t.Fatalf("base profile unexpectedly mutated to include query.messages: %v", baseManifest.Selected)
	}
}
