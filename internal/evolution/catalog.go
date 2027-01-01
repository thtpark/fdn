// Package evolution defines immutable named client profiles. A profile describes
// syntax; selection never implies authority to perform an operation.
package evolution

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

const LegacyProfile = "foundation-1"
const Profile = "foundation-2"
const Claim = "command.tasks.by_id.claim"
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
    query.history query.version-history
`)

// Recovery operations are optional. Never add them to an existing named profile.
const RecoveryOffer = "query.agents.by_id.recovery.v1,command.agents.by_id.recovery.v1,command.agents.by_id.recheck.v1"

var recoveryOps = strings.Split(RecoveryOffer, ",")

func Supports(base string) bool {
	return slices.Contains(profileV1, base) || slices.Contains(recoveryOps, base+".v1")
}

// Use an explicit offer so a server that only knows foundation-1 can
// decline the extension without guessing the contents of a new profile.
const ResponsibilityOffer = "query.responsibilities.v2,query.responsibilities.by_id.v2,command.responsibilities.v2,command.responsibilities.by_id.report.v2"

var responsibilityV2 = strings.Split(ResponsibilityOffer, ",")

func SupportsResponsibilityV2(base string) bool {
	return slices.Contains(responsibilityV2, base+".v2")
}

func supportedOperation(base, name string) bool {
	return name == base+".v1" && Supports(base) ||
		name == base+".v2" && (SupportsCompletion(base) || SupportsResponsibilityV2(base))
}

// Life cycles remain in the catalog after retirement so clients that slept
// through an announcement still get its migration instructions. Only the
// full-object reporting capability is retired from negotiated selection.
// Pre-negotiation replay adapters have a separate durability obligation.
var lifecycle = map[string]domain.ProtocolNotice{
	RichReport + ".v1": {
		DeprecatedIn: "0.3.99", RemovedIn: "next",
		Replacement: Settlement + ".v1",
		Migration:   "Use the settlement receipt for pending work. Preserve the original operation ID, run, generation, token and report. Query task details separately.",
	},
}

// Deprecations gives the release generator the only versions for which
// negotiation needs a successor. Never copy the entire archive into clients.
func Deprecations() []string {
	versions := make([]string, 0, len(lifecycle))
	for _, notice := range lifecycle {
		versions = append(versions, notice.DeprecatedIn)
	}
	slices.Sort(versions)
	return slices.Compact(versions)
}

func Digest(m domain.ProtocolManifest) string {
	m.Digest = ""
	b, _ := json.Marshal(m)
	return domain.Hash(string(b))
}

// Only these operations carry new task, routing, or settlement data.
func SupportsCompletion(base string) bool {
	switch base {
	case "query.projects", "query.projects.by_id", "command.projects", "command.projects.by_id.change",
		"command.project-creation-grants", "command.projects.by_id.delegates", "query.ownership",
		"query.tasks", "query.tasks.by_id", "command.tasks", "command.tasks.by_id.change", Settlement, Claim:
		return true
	}
	return false
}

func offers(profile string) ([]string, error) {
	if profile == LegacyProfile || profile == Profile {
		out := make([]string, 0, len(profileV1)+1)
		for _, name := range profileV1 {
			if profile == Profile && SupportsCompletion(name) {
				out = append(out, name+".v2")
			} else {
				out = append(out, name+".v1")
			}
		}
		if profile == Profile {
			out = append(out, Claim+".v2")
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

// Negotiate consults only the offered operations and their retirement dates.
// Each successor is the first release after a warning, even if numbers skip.
// An empty value is the warning release. An absent key predates the notice.
func Negotiate(profile, release string, successors map[string]string) (domain.ProtocolManifest, error) {
	var out domain.ProtocolManifest
	advertised, err := offers(profile)
	if err != nil {
		return out, err
	}
	if release == "" {
		return out, domain.Fail(domain.Internal, "missing Foundation release")
	}
	out = domain.ProtocolManifest{Bootstrap: 1, Release: release, Profile: profile, Selected: map[string]string{}}
	for _, offer := range advertised {
		notice, known := lifecycle[offer]
		if successor, announced := successors[notice.DeprecatedIn]; known && announced {
			notice.Operation = offer
			notice.Status = "deprecated"
			if successor != "" {
				notice.RemovedIn = successor
				notice.Status = "removed"
			} else if notice.DeprecatedIn != release {
				return domain.ProtocolManifest{}, domain.Fail(domain.Internal, "incomplete retirement index")
			}
			out.Notices = append(out.Notices, notice)
			if notice.Status == "removed" {
				out.Unsupported = append(out.Unsupported, offer)
				continue
			}
		}
		base := offer[:strings.LastIndex(offer, ".v")]
		if !supportedOperation(base, offer) {
			out.Unsupported = append(out.Unsupported, offer)
		} else {
			// A caller may offer both revisions. Select the newest supported
			// one in either order and account for every unselected offer.
			if prior := out.Selected[base]; prior != "" {
				if strings.HasSuffix(prior, ".v2") {
					out.Unsupported = append(out.Unsupported, offer)
					continue
				}
				out.Unsupported = append(out.Unsupported, prior)
			}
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
		if !remaining[name] || !supportedOperation(base, name) {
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
