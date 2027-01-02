// Package reader implements the optional read-only adapter for existing GitHub watches.
package reader

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/integrations"
	"github.com/thtpark/fdn/internal/integrations/githubwatch"
	"github.com/thtpark/fdn/internal/process"
)

// Only fetch metadata. Omitting titles, bodies, logs and comments keeps untrusted
// prose and code out of the recurring observation. The actual reviewer must
// independently inspect the PR, its current head and all required checks.
const responsibilityQuery = `query($owner:String!, $repo:String!) {
 repository(owner:$owner, name:$repo) {
   pullRequests(first:50, states:OPEN, orderBy:{field:CREATED_AT,direction:ASC}) {
     totalCount
     nodes {
       number isDraft baseRefName headRefOid reviewDecision mergeable mergeStateStatus
       reviews(last:1, states:[APPROVED,CHANGES_REQUESTED,DISMISSED]) { nodes { state commit { oid } } }
       commits(last:1) { nodes { commit { statusCheckRollup { state } } } }
     }
   }
 }
}`

var (
	objectID   = regexp.MustCompile(`^([a-f0-9]{40}|[a-f0-9]{64})$`)
	enum       = regexp.MustCompile(`^[A-Z][A-Z_]{0,63}$`)
	unsafeBase = regexp.MustCompile(`[[:cntrl:] ]`)
)

// Observe reports only bounded metadata and item identities. It never decides
// whether a change is actionable or how it should be prioritized.
func Observe(ctx context.Context, repository string) (integrations.Observation, error) {
	result, err := readResponsibilityPRs(ctx, process.Native{}, repository)
	if err != nil {
		return integrations.Observation{}, fmt.Errorf("GitHub observation failed. %w", err)
	}
	return result, nil
}

func readResponsibilityPRs(ctx context.Context, runner process.Runner, repository string) (integrations.Observation, error) {
	if !githubwatch.ValidRepository(repository) {
		return integrations.Observation{}, errors.New("expected a GitHub owner/repository")
	}
	owner, repo, _ := strings.Cut(repository, "/")
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out := process.NewBuffer(128 << 10)
	env := process.Environment("GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_PAGER=cat")
	for _, key := range []string{"GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN"} {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	err := runner.Run(ctx, process.Spec{
		Path: "gh", Dir: "/", Env: env, Stdout: out,
		Args: []string{"api", "graphql", "--hostname", "github.com", "-f", "query=" + responsibilityQuery, "-f", "owner=" + owner, "-f", "repo=" + repo},
	})
	if err != nil {
		// Never pass process errors, credentials or stderr to the model or the task board.
		if ctx.Err() != nil {
			return integrations.Observation{}, ctx.Err()
		}
		return integrations.Observation{}, errors.New("cannot read pull requests with gh on this computer; check installation, sign-in and repository access")
	}
	data, err := out.Bytes()
	if err != nil {
		return integrations.Observation{}, errors.New("GitHub response exceeded the observation limit")
	}
	return summarizeResponsibilityPRs(repository, data)
}

type responsibilityPR struct {
	Number           int32
	IsDraft          *bool
	BaseRefName      string
	HeadRefOID       string
	ReviewDecision   string
	Mergeable        string
	MergeStateStatus string
	Reviews          struct {
		Nodes []struct {
			State  string
			Commit struct{ OID string }
		}
	}
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct{ State string }
			}
		}
	}
}

func summarizeResponsibilityPRs(repository string, data []byte) (integrations.Observation, error) {
	var response struct {
		Errors []json.RawMessage
		Data   struct {
			Repository struct {
				PullRequests struct {
					TotalCount *int
					Nodes      []responsibilityPR
				}
			}
		}
	}
	invalid := errors.New("GitHub returned incomplete pull request metadata")
	if json.Unmarshal(data, &response) != nil || len(response.Errors) > 0 {
		return integrations.Observation{}, invalid
	}
	list := response.Data.Repository.PullRequests
	if list.TotalCount == nil || list.Nodes == nil {
		return integrations.Observation{}, invalid
	}
	if *list.TotalCount > domain.MaxObservationItems {
		return integrations.Observation{}, fmt.Errorf("more than %d open pull requests; review this repository manually", domain.MaxObservationItems)
	}
	if *list.TotalCount != len(list.Nodes) {
		return integrations.Observation{}, invalid
	}
	// Keep historical text and fingerprints in lexicographic order. Build
	// subjects from the typed fields in numeric order, without parsing that
	// display text or weighting review, check, or merge state.
	slices.SortFunc(list.Nodes, func(a, b responsibilityPR) int { return cmp.Compare(a.Number, b.Number) })
	var rows []string
	var result integrations.Observation
	var prior int32
	for _, pr := range list.Nodes {
		if pr.IsDraft == nil || pr.Number <= prior {
			return integrations.Observation{}, invalid
		}
		prior = pr.Number
		if *pr.IsDraft {
			continue
		}
		if !objectID.MatchString(pr.HeadRefOID) || domain.CheckText(pr.BaseRefName, "base", 1024, true) != nil ||
			unsafeBase.MatchString(pr.BaseRefName) || !enum.MatchString(pr.Mergeable) || !enum.MatchString(pr.MergeStateStatus) ||
			len(pr.Commits.Nodes) != 1 || len(pr.Reviews.Nodes) > 1 {
			return integrations.Observation{}, invalid
		}
		state := "UNREPORTED"
		if rollup := pr.Commits.Nodes[0].Commit.StatusCheckRollup; rollup != nil {
			if !enum.MatchString(rollup.State) {
				return integrations.Observation{}, invalid
			}
			state = rollup.State
		}
		review := pr.ReviewDecision
		if review == "" {
			review = "UNREPORTED"
		} else if !enum.MatchString(review) {
			return integrations.Observation{}, invalid
		}
		// Some repositories report a null reviewDecision even with reviews.
		lastReview := "NONE"
		if len(pr.Reviews.Nodes) > 0 {
			last := pr.Reviews.Nodes[0]
			if !enum.MatchString(last.State) || !objectID.MatchString(last.Commit.OID) {
				return integrations.Observation{}, invalid
			}
			lastReview = last.State + "@" + last.Commit.OID
		}
		row := fmt.Sprintf("%s#%d base=%q head=%s review=%s latestReview=%s checks=%s mergeable=%s status=%s",
			repository, pr.Number, pr.BaseRefName, pr.HeadRefOID, review, lastReview, state, pr.Mergeable, pr.MergeStateStatus)
		rows = append(rows, row)
		result.Subjects = append(result.Subjects, fmt.Sprintf("%d.%s.%s", pr.Number, pr.HeadRefOID, domain.Hash(row)))
	}
	slices.Sort(rows)
	result.Text = strings.Join(rows, "\n")
	result.Fingerprint = domain.Hash(repository + "\n" + result.Text)
	if len(rows) == 0 {
		result.EmptySummary = "No open non-draft pull requests in " + repository + "."
	}
	return result, nil
}
