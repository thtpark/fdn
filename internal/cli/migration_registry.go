package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/migration"
)

// Team-readable proposals live in the existing versioned project publication
// store. Reuse always means a new rehearsal. A proposal can never install,
// approve or register itself with the native updater.
const migrationTitle = "Foundation metadata converter v1 "

type converterReference struct {
	VersionID string `json:"version_id"`
	Author    string `json:"author"`
	Source    int    `json:"source"`
	Target    int    `json:"target"`
	SHA256    string `json:"sha256"`
}

func converterPublication(c migration.Candidate) (domain.PublicationRequest, error) {
	result, err := migration.Evaluate(c)
	if err != nil {
		return domain.PublicationRequest{}, err
	}
	artifact := result.Artifact
	data, err := json.Marshal(artifact)
	if err != nil || len(data) > domain.MaxPublicationBody {
		return domain.PublicationRequest{}, domain.Fail(domain.Invalid, "converter program exceeds publication budget")
	}
	return domain.PublicationRequest{Kind: "idea", Scope: domain.ProjectNotes, TargetID: domain.FoundationProjectID,
		Title: fmt.Sprintf("%s%d to %d %s", migrationTitle, artifact.Source, artifact.Target, artifact.SHA256), Body: string(data)}, nil
}

func converterArtifact(p domain.Publication) (migration.Artifact, error) {
	invalid := domain.Fail(domain.Invalid, "expected a canonical Foundation metadata converter proposal")
	var a migration.Artifact
	if p.Kind != "idea" || p.Scope != domain.ProjectNotes || p.TargetID != domain.FoundationProjectID || p.Archived || len(p.Body) > domain.MaxPublicationBody || !strings.HasPrefix(p.Title, migrationTitle) {
		return a, invalid
	}
	if err := json.Unmarshal([]byte(p.Body), &a); err != nil {
		return a, invalid
	}
	verified, err := migration.ValidateArtifact(a)
	if err != nil {
		return a, err
	}
	canonical, err := json.Marshal(verified)
	if err != nil || string(canonical) != p.Body || p.Title != fmt.Sprintf("%s%d to %d %s", migrationTitle, a.Source, a.Target, a.SHA256) {
		return a, invalid
	}
	return verified, nil
}

func (a *app) migrationRegistry(ctx context.Context, r *resources, args []string) (any, error) {
	if len(args) == 0 {
		return nil, domain.Fail(domain.Invalid, "expected migration test, publish, list or reuse")
	}
	switch args[0] {
	case "publish":
		var c migration.Candidate
		if err := a.input(args[1:], &c); err != nil {
			return nil, err
		}
		req, err := converterPublication(c)
		if err != nil {
			return nil, err
		}
		if err = a.metadata(&req.Command); err != nil {
			return nil, err
		}
		return a.write(ctx, r, "/v1/publications", req, "")
	case "list":
		fs := flag.NewFlagSet("migration list", flag.ContinueOnError)
		cursor := fs.String("cursor", "", "server cursor")
		limit := fs.Int("limit", 50, "maximum project publication records to inspect")
		if err := parse(fs, args[1:]); err != nil {
			return nil, err
		}
		if *limit < 1 || *limit > 200 {
			return nil, domain.Fail(domain.Invalid, "limit must be between 1 and 200")
		}
		q := url.Values{"kind": {"idea"}, "scope": {domain.ProjectNotes}, "target": {domain.FoundationProjectID}, "cursor": {*cursor}, "limit": {strconv.Itoa(*limit)}}
		page, err := api.Call[domain.Page[domain.Publication]](ctx, r.client, "GET", "/v1/publications?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		refs := domain.Page[converterReference]{Items: []converterReference{}, NextCursor: page.NextCursor}
		for _, p := range page.Items {
			if item, err := converterArtifact(p); err == nil {
				refs.Items = append(refs.Items, converterReference{p.VersionID, p.CreatedBy, item.Source, item.Target, item.SHA256})
			}
		}
		return refs, nil
	case "reuse":
		id, tail, err := idArgs(args[1:])
		if err != nil {
			return nil, err
		}
		var sample migration.Candidate
		if err = a.input(tail, &sample); err != nil {
			return nil, err
		}
		if sample.Programs != nil {
			return nil, domain.Fail(domain.Invalid, "supply only the format numbers and independent test records for reuse")
		}
		v, err := api.Call[domain.PublicationVersion](ctx, r.client, "GET", api.Path("publication-versions", id), nil)
		if err != nil {
			return nil, err
		}
		artifact, err := converterArtifact(v.Publication)
		if err != nil {
			return nil, err
		}
		if v.ID != id || v.Publication.VersionID != id || sample.Source != artifact.Source || sample.Target != artifact.Target {
			return nil, domain.Fail(domain.Conflict, "converter version or format mismatch")
		}
		sample.Programs = artifact.Programs
		return migration.Evaluate(sample)
	default:
		return nil, domain.Fail(domain.Invalid, "unknown migration command")
	}
}
