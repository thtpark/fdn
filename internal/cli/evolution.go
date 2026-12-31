package cli

import (
	"context"
	"errors"
	"flag"
	"net/url"
	"strconv"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/history"
	"github.com/thtpark/fdn/internal/migration"
)

func versionHistory(ctx context.Context, client *api.Client, q history.Query) (domain.HistoryPage, error) {
	if q.Limit < 1 || q.Limit > history.MaxLimit {
		return domain.HistoryPage{}, domain.Fail(domain.Invalid, "history accepts 1 to 100 entries per page")
	}
	if client != nil {
		params := url.Values{"limit": {strconv.Itoa(q.Limit)}}
		for k, v := range map[string]string{"from": q.From, "to": q.To, "cursor": q.Cursor, "view": q.View, "search": q.Search} {
			if v != "" {
				params.Set(k, v)
			}
		}
		return api.Call[domain.HistoryPage](ctx, client, "GET", "/v1/version-history?"+params.Encode(), nil)
	}
	idx, err := history.Open()
	if err != nil {
		return domain.HistoryPage{}, domain.Fail(domain.Internal, "release archive unavailable")
	}
	page, err := idx.Page(q)
	if err != nil {
		return page, domain.Fail(domain.Invalid, err.Error())
	}
	return page, nil
}

func (a *app) history(ctx context.Context, role string, args []string) (out any, err error) {
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	var q history.Query
	fs.StringVar(&q.From, "from", "", "exclusive starting version")
	fs.IntVar(&q.Limit, "limit", history.DefaultLimit, "page size (1 to 100)")
	fs.StringVar(&q.Cursor, "cursor", "", "next page cursor")
	fs.StringVar(&q.Search, "search", "", "version prefix")
	fs.StringVar(&q.View, "view", "releases", "releases, overview or impact")
	fs.StringVar(&q.To, "to", "", "inclusive final version")
	server := fs.Bool("server", false, "use the authenticated server's history")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	if !*server {
		return versionHistory(ctx, nil, q)
	}
	if role != "agent" {
		return nil, domain.Fail(domain.Invalid, "use agent-cli history --server for the connected server")
	}
	r, err := a.loadTransport(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, r.close()) }()
	return versionHistory(ctx, r.client, q)
}

func (a *app) protocol(ctx context.Context, args []string) (out any, err error) {
	fs := flag.NewFlagSet("protocol", flag.ContinueOnError)
	profile := fs.String("profile", evolution.Profile, "client profile or versioned operation list")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	r, err := a.loadTransport(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, r.close()) }()
	m, err := api.Call[domain.ProtocolManifest](ctx, r.client, "GET", "/v1/protocol?profile="+url.QueryEscape(*profile), nil)
	if err != nil {
		return nil, err
	}
	if err = evolution.Validate(m, *profile); err != nil {
		return nil, err
	}
	for _, n := range m.Notices {
		retirement := "Removal is scheduled for the next release."
		if n.Status == "removed" {
			retirement = "Removed in " + n.RemovedIn + "."
		}
		a.warnings = append(a.warnings, n.Operation+" is "+n.Status+". "+retirement+" "+n.Migration)
	}
	return m, nil
}

func (a *app) migration(args []string) (any, error) {
	if len(args) < 1 || args[0] != "test" {
		return nil, domain.Fail(domain.Invalid, "use migration test --input FILE or -")
	}
	var candidate migration.Candidate
	if err := a.input(args[1:], &candidate); err != nil {
		return nil, err
	}
	return migration.Evaluate(candidate)
}
