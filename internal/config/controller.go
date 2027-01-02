package config

import "github.com/thtpark/fdn/internal/domain"

// ControllerLimits are per unchanged operation, independent of task retries.
// Zero selects the class default. The server only observes these limits.
type ControllerLimits struct {
	Deterministic  int `json:"deterministic,omitempty"`
	Transient      int `json:"transient,omitempty"`
	Prerequisite   int `json:"prerequisite,omitempty"`
	Infrastructure int `json:"infrastructure,omitempty"`
}

func (p *ControllerLimits) Validate() error {
	if p == nil {
		return nil
	}
	for _, n := range []int{p.Deterministic, p.Transient, p.Prerequisite, p.Infrastructure} {
		if n < 0 || n > 32 {
			return domain.Fail(domain.Invalid, "controller_limits must be between 0 and 32")
		}
	}
	return nil
}

type ControllerClass string

const (
	Deterministic  ControllerClass = "deterministic"
	Transient      ControllerClass = "transient"
	Waiting        ControllerClass = "prerequisite"
	Infrastructure ControllerClass = "infrastructure"
	Uncertain      ControllerClass = "uncertain"
)

func ClassifyControllerFailure(code domain.Code) ControllerClass {
	switch code {
	case domain.Unavailable, domain.Cancelled:
		return Transient
	case domain.Prerequisite, domain.Denied, domain.NotFound:
		return Waiting
	case domain.Invalid, domain.Provider, domain.Conflict:
		return Deterministic
	default:
		return Infrastructure
	}
}

func (p *ControllerLimits) Limit(class ControllerClass) int {
	if p == nil {
		p = &ControllerLimits{}
	}
	var value, fallback int
	switch class {
	case Deterministic:
		value, fallback = p.Deterministic, 3
	case Transient:
		value, fallback = p.Transient, 5
	case Waiting:
		value, fallback = p.Prerequisite, 3
	case Infrastructure:
		value, fallback = p.Infrastructure, 2
	default:
		return 1
	}
	if value == 0 {
		return fallback
	}
	return value
}
