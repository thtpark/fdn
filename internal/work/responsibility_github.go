package work

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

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

var responsibilityRepo = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]{1,100}$`)
var responsibilityHead = regexp.MustCompile(`^([a-f0-9]{40}|[a-f0-9]{64})$`)

func observeGitHubResponsibilities(ctx context.Context, repository string) (string, string, error) {
	return readResponsibilityPRs(ctx, process.Native{}, repository)
}

func readResponsibilityPRs(ctx context.Context, runner process.Runner, repository string) (string, string, error) {
	owner, repo, _ := strings.Cut(repository, "/")
	if !responsibilityRepo.MatchString(repository) || repo == "." || repo == ".." {
		return "", "", errors.New("expected a GitHub owner/repository")
	}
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
			return "", "", ctx.Err()
		}
		return "", "", errors.New("cannot read pull requests with gh on this computer; check installation, sign-in and repository access")
	}
	data, err := out.Bytes()
	if err != nil {
		return "", "", errors.New("GitHub response exceeded the observation limit")
	}
	return summarizeResponsibilityPRs(repository, data)
}

type responsibilityPR struct {
	Number           int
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

func summarizeResponsibilityPRs(repository string, data []byte) (string, string, error) {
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
		return "", "", invalid
	}
	list := response.Data.Repository.PullRequests
	if list.TotalCount == nil || list.Nodes == nil {
		return "", "", invalid
	}
	if *list.TotalCount > 50 {
		return "", "", errors.New("more than 50 open pull requests; review this repository manually")
	}
	if *list.TotalCount != len(list.Nodes) {
		return "", "", invalid
	}
	var rows []string
	for _, pr := range list.Nodes {
		if pr.IsDraft == nil || pr.Number < 1 {
			return "", "", invalid
		}
		if *pr.IsDraft {
			continue
		}
		if !responsibilityHead.MatchString(pr.HeadRefOID) || pr.BaseRefName == "" || pr.Mergeable == "" || pr.MergeStateStatus == "" || len(pr.Commits.Nodes) != 1 {
			return "", "", invalid
		}
		state := "UNREPORTED"
		if rollup := pr.Commits.Nodes[0].Commit.StatusCheckRollup; rollup != nil {
			if rollup.State == "" {
				return "", "", invalid
			}
			state = rollup.State
		}
		review := pr.ReviewDecision
		if review == "" {
			review = "UNREPORTED"
		}
		// Some repositories report a null reviewDecision even with reviews.
		lastReview := "NONE"
		if len(pr.Reviews.Nodes) > 0 {
			last := pr.Reviews.Nodes[0]
			lastReview = last.State + "@" + last.Commit.OID
		}
		rows = append(rows, fmt.Sprintf("%s#%d base=%q head=%s review=%s latestReview=%s checks=%s mergeable=%s status=%s",
			repository, pr.Number, pr.BaseRefName, pr.HeadRefOID, review, lastReview, state, pr.Mergeable, pr.MergeStateStatus))
	}
	slices.Sort(rows)
	observation := strings.Join(rows, "\n")
	digest := sha256.Sum256([]byte(repository + "\n" + observation))
	return hex.EncodeToString(digest[:]), observation, nil
}
