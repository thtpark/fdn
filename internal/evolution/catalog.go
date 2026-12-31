// Package evolution defines immutable named client profiles. A profile describes
// syntax; selection never implies authority to perform an operation.
package evolution

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

const Profile = "foundation-1"
const Settlement = "command.tasks.by_id.settle"
const RichReport = "command.tasks.by_id.report"

// Append a separate profile when readers acquire new capabilities. Never let
// an existing profile opt its callers into a new required field or side effect.
var profileV1 = strings.Fields(`
    query.projects query.projects.by_id command.projects command.projects.by_id.change
    command.project-creation-grants command.projects.by_id.delegates query.ownership
    query.tasks query.tasks.by_id command.tasks command.tasks.by_id.change
    command.tasks.by_id.report command.tasks.by_id.settle
    query.agents.by_id.model-options command.agents.by_id.model-options command.agents.by_id.preferences
    query.responsibilities query.responsibilities.by_id command.responsibilities command.responsibilities.by_id.report
    command.upgrades.rollouts query.upgrades.rollouts.by_id command.upgrades.rollouts.by_id.recover
    query.history
`)

func Supports(base string) bool { return slices.Contains(profileV1, base) }

// Life cycles remain in the catalog after retirement so clients that slept
// through an announcement still get its migration instructions. Only the
// full-object reporting capability is retired from negotiated selection.
// Pre-negotiation replay adapters have a separate durability obligation.
var lifecycle = []domain.ProtocolNotice{{
	Operation: RichReport + ".v1", DeprecatedIn: "0.3.99", RemovedIn: "next",
	Replacement: Settlement + ".v1",
	Migration:   "Use the settlement receipt for pending work. Preserve the original operation ID, run, generation, token and report. Query task details separately.",
}}

func Digest(m domain.ProtocolManifest) string {
	m.Digest = ""
	b, _ := json.Marshal(m)
	return domain.Hash(string(b))
}

func offers(profile string) ([]string, error) {
	if profile == Profile {
		out := make([]string, 0, len(profileV1))
		for _, name := range profileV1 {
			out = append(out, name+".v1")
		}
		return out, nil
	}
	if profile == "" || len(profile) > 512 {
		return nil, domain.Fail(domain.Invalid, "offer a supported capability profile or a list of versioned operations")
	}
	names := strings.Split(profile, ",")
	for position, name := range names {
		i := strings.LastIndex(name, ".v")
		if i < 1 {
			return nil, domain.Fail(domain.Invalid, "expected an operation with a version suffix")
		}
		prefix, ver := name[:i], name[i+2:]
		if len(ver) == 0 || len(ver) > 5 || ver[0] == '0' || len(prefix) == 0 || len(name) > 128 || slices.Contains(names[:position], name) {
			return nil, domain.Fail(domain.Invalid, "invalid or duplicate versioned operation")
		}
		for _, ch := range prefix {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || strings.ContainsRune("._-", ch)) {
				return nil, domain.Fail(domain.Invalid, "invalid operation name")
			}
		}
		for _, ch := range ver {
			if ch < '0' || ch > '9' {
				return nil, domain.Fail(domain.Invalid, "invalid operation version")
			}
		}
	}
	return names, nil
}

// Timeline is the ordered release ledger. 'next' is resolved to the actual
// successor even when patch numbers jump or a client misses multiple releases.
func Negotiate(profile string, timeline []string) (domain.ProtocolManifest, error) {
	var out domain.ProtocolManifest
	advertised, err := offers(profile)
	if err != nil {
		return out, err
	}
	if len(timeline) == 0 {
		return out, domain.Fail(domain.Internal, "empty Foundation timeline")
	}
	out = domain.ProtocolManifest{Bootstrap: 1, Release: timeline[len(timeline)-1], Profile: profile, Selected: map[string]string{}}
	retired := map[string]bool{}
	for _, notice := range lifecycle {
		idx := slices.Index(timeline, notice.DeprecatedIn)
		if idx < 0 || !slices.Contains(advertised, notice.Operation) {
			continue
		}
		notice.Status = "deprecated"
		if idx+1 < len(timeline) {
			notice.RemovedIn = timeline[idx+1]
			notice.Status = "removed"
			retired[notice.Operation] = true
		}
		out.Notices = append(out.Notices, notice)
	}
	for _, offer := range advertised {
		base, ok := strings.CutSuffix(offer, ".v1")
		if !ok || !Supports(base) || retired[offer] {
			out.Unsupported = append(out.Unsupported, offer)
		} else {
			out.Selected[base] = offer
		}
	}
	slices.Sort(out.Unsupported)
	out.Digest = Digest(out)
	return out, nil
}

// Validate binds every selected name to the exact operation the client offered.
// No peer-provided string is ever used as an arbitrary dispatch selector.
func Validate(m domain.ProtocolManifest, profile string) error {
	invalid := domain.Fail(domain.Invalid, "invalid protocol discovery response")
	if m.Bootstrap != 1 || m.Profile != profile || m.Release == "" || len(m.Release) > 64 || m.Digest != Digest(m) {
		return invalid
	}
	offered, err := offers(profile)
	if err != nil {
		return err
	}
	remaining := map[string]bool{}
	for _, o := range offered {
		remaining[o] = true
	}
	for base, name := range m.Selected {
		if !remaining[name] || name != base+".v1" {
			return invalid
		}
		delete(remaining, name)
	}
	for _, name := range m.Unsupported {
		if !remaining[name] {
			return invalid
		}
		delete(remaining, name)
	}
	if len(remaining) != 0 || len(m.Notices) > len(offered) {
		return invalid
	}
	for _, n := range m.Notices {
		if !slices.Contains(offered, n.Operation) || (n.Status != "deprecated" && n.Status != "removed") || n.Replacement == "" || n.DeprecatedIn == "" || n.RemovedIn == "" || n.Migration == "" || len(n.Migration) > 2048 || len(n.Replacement) > 128 || len(n.RemovedIn) > 64 || len(n.DeprecatedIn) > 64 {
			return invalid
		}
		if n.Status == "removed" && !slices.Contains(m.Unsupported, n.Operation) {
			return invalid
		}
	}
	return nil
}
