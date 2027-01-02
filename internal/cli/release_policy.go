package cli

import (
	"flag"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/releasepolicy"
)

func releasePolicyCommand(action string, args []string) (any, error) {
	fs := flag.NewFlagSet("release "+action, flag.ContinueOnError)
	root := fs.String("root", ".", "target checkout")
	product := fs.String("product", "", "policy product ID")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	policy, err := releasepolicy.Load(*root)
	if err != nil {
		return nil, domain.Fail(domain.Invalid, err.Error())
	}
	if policy == nil {
		return nil, domain.Fail(domain.Prerequisite, "no release-policy.json in this checkout")
	}
	if action == "policy" && *product == "" {
		return policy, nil
	}
	selected, err := policy.Select(*product)
	if err != nil {
		return nil, domain.Fail(domain.Invalid, err.Error())
	}
	if action == "policy" {
		return selected, nil
	}
	r, err := selected.Check(releasepolicy.Directory(*root), "")
	if err != nil {
		return nil, domain.Fail(domain.Prerequisite, err.Error())
	}
	review := false
	for _, requirement := range selected.Requirements {
		review = review || requirement.Role == "reviewer"
	}
	result := map[string]any{"product": selected.ID, "version": r.Version, "history": r, "requirements": selected.Requirements, "automated_checks": "passed", "review_required": review}
	if r.ClientCompatibility != nil {
		result["client_compatibility"] = r.ClientCompatibility
	}
	if r.Reliability != nil {
		result["reliability"] = r.Reliability
	}
	return result, nil
}
