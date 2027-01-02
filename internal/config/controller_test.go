package config

import (
	"github.com/thtpark/fdn/internal/domain"
	"testing"
)

func TestControllerLimitsPerClass(t *testing.T) {
	var defaults *ControllerLimits
	p := &ControllerLimits{Deterministic: 1, Transient: 2, Prerequisite: 4, Infrastructure: 6}
	for _, tc := range []struct {
		code           domain.Code
		normal, custom int
	}{
		{domain.Provider, 3, 1}, {domain.Invalid, 3, 1}, {domain.Conflict, 3, 1}, {domain.Unavailable, 5, 2}, {domain.Prerequisite, 3, 4}, {domain.Denied, 3, 4}, {domain.Internal, 2, 6},
	} {
		class := ClassifyControllerFailure(tc.code)
		if defaults.Limit(class) != tc.normal || p.Limit(class) != tc.custom {
			t.Fatal(tc)
		}
	}
	if defaults.Validate() != nil || p.Validate() != nil || p.Limit(Uncertain) != 1 {
		t.Fatal("default or uncertainty policy changed")
	}
	for _, unsafe := range []int{-1, 33} {
		if (&ControllerLimits{Transient: unsafe}).Validate() == nil {
			t.Fatal("unbounded retry value accepted")
		}
	}
}
