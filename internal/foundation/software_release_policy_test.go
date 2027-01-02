package foundation

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/software"
)

func TestHostedReleasePolicyChecksPinnedSourceBeforeSigning(t *testing.T) {
	const policy = `{"schema":1,"products":[{"id":"desktop","version_file":"VERSION","history_file":"changes.jsonl","recipes":["build.json","other.json"],"requirements":[{"role":"author","text":"Explain changes."}]},{"id":"mobile","version_file":"VERSION","history_file":"changes.jsonl","recipes":["mobile.json"],"requirements":[{"role":"reviewer","text":"Check notes."}]}]}`
	const prepared = `{"version":"1.0.0","status":"prepared","summary":"Improves the fixture workflow."}`
	const pending = `{"version":"1.0.0","status":"unreleased","summary":"Improves the fixture workflow."}`
	dir, _, _ := deliverySource(t)
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(status string) string {
		t.Helper()
		put("changes.jsonl", status)
		deliveryGit(t, dir, "add", ".")
		deliveryGit(t, dir, "commit", "--quiet", "-m", "Update release notes")
		return deliveryGit(t, dir, "rev-parse", "HEAD")
	}
	put("release-policy.json", policy)
	put("VERSION", "1.0.0")
	invalid := commit(pending)
	valid := commit(prepared)
	clientPolicy := strings.Replace(policy, `"id":"desktop"`, `"id":"desktop","client_compatibility":{"directory":"coverage","clients":["scanner"]}`, 1)
	put("release-policy.json", clientPolicy)
	missing := commit(prepared)
	if err := os.Mkdir(filepath.Join(dir, "coverage"), 0700); err != nil {
		t.Fatal(err)
	}
	put("coverage/1.0.0.json", `{"product":"desktop","version":"1.0.0","changes":[{"id":"index","summary":"Index scanned items.","clients":[{"client":"scanner","status":"supported","evidence":"Scanner index test passed."}]}]}`)
	assessed := commit(prepared)
	put("release-policy.json", strings.Replace(clientPolicy, `"id":"desktop"`, `"id":"desktop","reliability":{"schema":1,"directory":"contracts"}`, 1))
	if err := os.Mkdir(filepath.Join(dir, "contracts"), 0700); err != nil {
		t.Fatal(err)
	}
	put("contracts/1.0.0.json", `{"schema":1,"product":"desktop","version":"1.0.0","changes":[{"id":"index",
		"interruption":"The index can commit before the receipt arrives.","replay":"Reuse the item key.",
		"recovery":"Check the saved scan.","scope_release":"Only the interrupted scan remains locked.",
		"upgrade":"Retain support for legacy scans.",
		"failure_tests":[{"source":"index.spec","case":"lost_receipt","fault":"Drop the receipt.","expected":"Read the original scan."}]}]}`)
	missingTest := commit(prepared)
	put("index.spec", "case lost_receipt")
	withTest := commit(prepared)
	// The newer branch tip is deliberately a different version. Neither
	// decision about the earlier builds can be inferred from current HEAD.
	put("VERSION", "2.0.0")
	commit(`{"version":"2.0.0","status":"prepared","summary":"Changes the next release."}`)
	bundlePath := filepath.Join(t.TempDir(), "source.bundle")
	deliveryGit(t, dir, "bundle", "create", "--version=2", bundlePath, "refs/heads/main")
	source, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, revision string
		valid          bool
	}{{"pending", invalid, false}, {"prepared", valid, true}, {"missing assessment", missing, false}, {"assessed", assessed, true}, {"missing fault test", missingTest, false}, {"matched fault test", withTest, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			task := f.ready(t)
			file := readyFile(t, f, f.founder.ID, source, "", false)
			repo, err := f.s.CreateRepository(ctx, f.founder.ID, domain.RepositoryRequest{Command: op(), ProjectID: task.ProjectID, Name: "Policy fixture", BundleFileID: file.ID})
			if err != nil {
				t.Fatal(err)
			}
			platform := runtime.GOOS + "-" + runtime.GOARCH
			product, err := f.s.CreateSoftwareProduct(ctx, f.founder.ID, domain.SoftwareProductRequest{Command: op(), ProjectID: task.ProjectID, RepositoryID: repo.ID, Name: "Product name is not the policy ID", Kind: "cli", Provenance: "internal", RecipePaths: map[string]string{platform: "build.json"}, License: "Fixture", Reason: "Register fixture source"})
			if err != nil {
				t.Fatal(err)
			}
			task = f.change(t, f.founder.ID, task.ID, "source", func(q *domain.TaskChange) {
				q.Source = &domain.TaskSource{RepositoryID: repo.ID, Commit: tc.revision, ProductID: product.ID}
			})
			build, err := f.s.CreateSoftwareBuild(ctx, f.founder.ID, domain.SoftwareBuildRequest{Command: op(), ProductID: product.ID, TaskID: task.ID, Platform: platform})
			if err != nil {
				t.Fatal(err)
			}
			task, err = f.s.Task(ctx, f.worker.ID, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			task = f.change(t, f.worker.ID, task.ID, "clarity", func(q *domain.TaskChange) { q.SpecGeneration = task.SpecGeneration })
			task = f.change(t, f.founder.ID, task.ID, "approve", func(q *domain.TaskChange) { q.SpecGeneration = task.SpecGeneration })
			token := domain.NewToken()
			claim := domain.ClaimRequest{Command: op(), SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex"}
			claim.ExpectedRevision = task.Revision
			run, err := f.s.Claim(ctx, f.worker.ID, task.ID, claim)
			if err != nil {
				t.Fatal(err)
			}
			out, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Mkdir(filepath.Join(out, "bin"), 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(out, "bin", "tool"), []byte("checked tool\n"), 0755); err != nil {
				t.Fatal(err)
			}
			var payload bytes.Buffer
			if _, err = software.CreateBundle(&payload, out, build.Recipe.Outputs, f.now.Unix()); err != nil {
				t.Fatal(err)
			}
			output := readyFile(t, f, f.worker.ID, payload.Bytes(), "", false)
			_, err = f.s.SubmitSoftwareBuild(ctx, f.worker.ID, build.ID, domain.SoftwareBuildResult{Command: op(), RunID: run.ID, BundleFileID: output.ID, Toolchain: "Fixture", Summary: "Verified build output"})
			if err != nil {
				t.Fatal(err)
			}
			result, err := f.s.Report(ctx, f.worker.ID, task.ID, domain.ReportRequest{Command: op(), RunID: run.ID, Token: token, SpecGeneration: task.SpecGeneration, Outcome: "completed", Summary: "Submitted verified bytes", Evidence: []string{build.ID}})
			if err != nil {
				t.Fatal(err)
			}
			task = result.Task
			f.change(t, f.founder.ID, task.ID, "verify", func(q *domain.TaskChange) {
				q.SpecGeneration, q.ResultGeneration, q.Decision = task.SpecGeneration, task.ResultGeneration, "accept"
			})
			req := domain.SoftwareReleaseRequest{Command: op(), ProductID: product.ID, BuildIDs: []string{build.ID}, Reason: "Publish reviewed build"}
			key, _ := deliveryKey(t)
			calls := 0
			sign := func(m domain.SoftwareManifest) (string, string, error) {
				calls++
				return software.SignRelease(m, key)
			}
			release, err := f.s.CreateSoftwareRelease(ctx, f.founder.ID, req, sign)
			if !tc.valid {
				assertCode(t, err, domain.Prerequisite)
				if calls != 0 {
					t.Fatal("signed a release with incomplete evidence")
				}
				return
			}
			if err != nil || calls != 1 || release.Manifest.Source.Commit != tc.revision {
				t.Fatal("prepared history did not admit the reviewed source", err, calls)
			}
			if replay, err := f.s.CreateSoftwareRelease(ctx, f.founder.ID, req, sign); err != nil || calls != 1 || replay.ID != release.ID {
				t.Fatal("replay ran signer again", err, calls)
			}
			manifest := release.Manifest
			manifest.Platforms = append(manifest.Platforms, domain.SoftwarePlatform{Platform: "second"})
			for _, path := range []string{"other.json", "mobile.json", "unknown.json", ""} {
				product.RecipePaths["second"] = path
				err = f.s.checkSoftwareReleasePolicy(ctx, f.s.db, product, manifest)
				if path == "other.json" {
					if err != nil {
						t.Fatal(err)
					}
				} else {
					assertCode(t, err, domain.Prerequisite)
				}
			}
		})
	}
}
