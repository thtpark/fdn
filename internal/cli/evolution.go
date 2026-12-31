package cli

import (
	"context"
	"errors"
	"flag"
	"net/url"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/history"
	"github.com/thtpark/fdn/internal/migration"
)

func versionHistory(ctx context.Context, client *api.Client, from, to string) (domain.VersionHistory, error) {
	if client != nil {
		q := url.Values{}
		if from != "" {
			q.Set("from", from)
		}
		if to != "" {
			q.Set("to", to)
		}
		return api.Call[domain.VersionHistory](ctx, client, "GET", "/v1/history?"+q.Encode(), nil)
	}
	report, err := history.Between(from, to)
	if err != nil {
		return report, domain.Fail(domain.Invalid, err.Error())
	}
	return report, nil
}

func (a *app) history(ctx context.Context, role string, args []string) (out any, err error) {
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	from := fs.String("from", "", "exclusive starting version")
	to := fs.String("to", "", "inclusive final version")
	server := fs.Bool("server", false, "use the authenticated server's history")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	if !*server {
		return versionHistory(ctx, nil, *from, *to)
	}
	if role != "agent" {
		return nil, domain.Fail(domain.Invalid, "use agent-cli history --server for the connected server")
	}
	r, err := a.loadTransport(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, r.close()) }()
	return versionHistory(ctx, r.client, *from, *to)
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
