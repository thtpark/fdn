package cli

import (
	"context"
	"flag"
	"net/url"
	"strconv"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

func (a *app) responsibilityCommand(ctx context.Context, r *resources, args []string) (any, error) {
	if len(args) == 0 {
		return nil, domain.Fail(domain.Invalid, "responsibility requires list, show or set")
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("responsibility list", flag.ContinueOnError)
		project := fs.String("project", "", "project ID")
		owner := fs.String("owner", "", "owner agent ID")
		cursor := fs.String("cursor", "", "pagination cursor")
		limit := fs.Int("limit", 50, "page size (1-100)")
		if err := parse(fs, args[1:]); err != nil {
			return nil, err
		}
		if *limit < 1 || *limit > 100 {
			return nil, domain.Fail(domain.Invalid, "responsibility limit must be 1-100")
		}
		query := url.Values{"project": {*project}, "owner": {*owner}, "cursor": {*cursor}, "limit": {strconv.Itoa(*limit)}}
		return api.Call[domain.Page[domain.Responsibility]](ctx, r.client, "GET", "/v1/responsibilities?"+query.Encode(), nil)
	case "show":
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		if !domain.ValidOperation(args[1]) {
			return nil, domain.Fail(domain.Invalid, "invalid responsibility ID")
		}
		return api.Call[domain.Responsibility](ctx, r.client, "GET", api.Path("responsibilities", args[1]), nil)
	case "set":
		var req domain.ResponsibilityRequest
		if err := a.input(args[1:], &req); err != nil {
			return nil, err
		}
		if err := a.metadata(&req.Command); err != nil {
			return nil, err
		}
		// Preserve the Founder's reviewed revision across retries. Never substitute a fresh revision.
		return a.write(ctx, r, "/v1/responsibilities", req, "")
	default:
		return nil, domain.Fail(domain.Invalid, "unknown responsibility command")
	}
}
