package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

// Exercise the pre-lease checks directly with signed server history. The native
// receiver itself requires a provisioned Linux root account. No live service,
// GitHub request or service shutdown is needed here.
type serverInstallerFixture struct {
	catalog                          map[string]domain.UpgradeRelease
	n                                *Native
	permit                           domain.UpgradePermit
	current, previous, older, oldest string
}

func serverInstallers(t *testing.T, keep bool) serverInstallerFixture {
	return serverInstallerHistory(t, keep, nil)
}

func serverInstallerHistory(t *testing.T, keep bool, extra []string) serverInstallerFixture {
	t.Helper()
	n, recorder, signer, key := nativeFixtureForUser(t)
	n.Policy.Role, n.Policy.TargetID = "foundation", n.Policy.InstanceID
	n.Policy.KeepServerInstallerZIPs = keep
	now := n.Now().Unix()
	version, commit, err := n.installed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c := domain.UpgradeChallenge{ID: domain.NewID("upgrade") + ".0", Nonce: domain.NewToken(), Role: n.Policy.Role,
		TargetID: n.Policy.TargetID, InstanceID: n.Policy.InstanceID, Generation: 1, PolicySHA256: n.policyHash(),
		CurrentVersion: version, CurrentCommit: commit, ExpiresAt: now + 900}
	permit := domain.UpgradePermit{Proposal: domain.UpgradeProposal{Challenge: c, Release: recorder.release,
		BackupRecipient: key.Recipient().String(), Reason: "Server upgrade"}, ActorID: "agent_founder", ActorGeneration: 1, IssuedAt: now, ExpiresAt: now + 900}
	sign := func(p *domain.UpgradePermit) {
		t.Helper()
		p.Signature, err = SignPermit(*p, signer)
		if err != nil {
			t.Fatal(err)
		}
		if err := config.Write(filepath.Join(n.Policy.StateDir, p.Proposal.Challenge.ID, "challenge.json"), p.Proposal.Challenge); err != nil {
			t.Fatal(err)
		}
	}
	sign(&permit)
	catalog := map[string]domain.UpgradeRelease{}
	n.Catalog.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rel, ok := catalog[r.URL.Path]
		if !ok {
			t.Fatalf("unexpected release lookup %s", r.URL.Path)
		}
		data, err := json.Marshal(map[string]any{
			"tag_name": "v" + rel.Version, "target_commitish": rel.Commit,
			"assets": []map[string]any{{"name": filepath.Base(rel.BundleURL), "browser_download_url": rel.BundleURL, "state": "uploaded",
				"digest": "sha256:" + rel.BundleSHA256, "size": rel.BundleBytes}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data)), Header: make(http.Header)}, nil
	})
	prior := permit
	install := func(from string) string {
		t.Helper()
		ch := &prior.Proposal.Challenge
		release, data := fixtureVersionedBundle(t, ch.CurrentVersion, ch.CurrentCommit, recorder.release.Platform, nil)
		catalog["/repos/"+Repository+"/releases/tags/v"+release.Version] = release
		prior.Proposal.Release = release
		ch.ID, ch.Nonce = domain.NewID("upgrade")+".0", domain.NewToken()
		ch.CurrentVersion, ch.CurrentCommit = from, domain.Hash(from)[:40]
		ch.ExpiresAt -= 1800
		prior.IssuedAt -= 1800
		prior.ExpiresAt -= 1800
		sign(&prior)
		dir := filepath.Join(n.Policy.StateDir, ch.ID)
		job := nativeJob{State: "verified", Permit: prior, Backup: domain.Hash("rollback")}
		if err := config.Write(filepath.Join(dir, "job.json"), job); err != nil {
			t.Fatal(err)
		}
		if err := config.Write(filepath.Join(dir, "backup-result.json"), backupStreamResult{State: "complete"}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, coldBackupArchive), []byte("rollback"), 0600); err != nil {
			t.Fatal(err)
		}
		zip := filepath.Join(dir, "release.zip")
		if err := os.WriteFile(zip, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ExtractBundle(zip, filepath.Join(dir, "bundle"), release); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	// The running 0.3.2 skipped 0.3.1, so 0.3.0 is the real predecessor.
	f := serverInstallerFixture{n: n, permit: permit, catalog: catalog}
	f.current = install("0.3.0")
	f.previous = install("0.2.99")
	f.older = install("0.2.98")
	f.oldest = install("0.2.97")
	for _, version := range extra {
		f.oldest = install(version)
	}
	return f
}

func TestServerInstallerLookupBudget(t *testing.T) {
	f := serverInstallerHistory(t, false, []string{"0.2.96", "0.2.95"})
	transport := f.n.Catalog.HTTP.Transport
	var lookups []string
	f.n.Catalog.HTTP.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		tag := filepath.Base(req.URL.Path)
		lookups = append(lookups, tag)
		if tag != "v0.2.99" {
			return nil, errors.New("asset unavailable")
		}
		return transport.RoundTrip(req)
	})
	if err := f.n.pruneServerInstallers(t.Context(), f.permit, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Join(lookups, ",") != "v0.2.96,v0.2.97,v0.2.99" {
		t.Fatal("unexpected catalog lookups", lookups)
	}
	requireBackupEntry(t, f.oldest, installerZIP, true)
	requireBackupEntry(t, f.older, installerZIP, false)
	requireBackupEntry(t, f.previous, installerZIP, true)
}

func TestServerInstallerFinalChecks(t *testing.T) {
	f := serverInstallers(t, false)
	dir, err := os.OpenRoot(f.oldest)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	file, id, err := openPrivateArtifact(dir, installerZIP)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	release := f.catalog["/repos/"+Repository+"/releases/tags/v0.2.98"]
	guard := func() (bool, error) { return true, nil }
	if removed, err := removeServerInstaller(t.Context(), dir, id.Device+1, f.n.Catalog, release, guard, func() bool { return true }); err != nil || removed {
		t.Fatal("cleanup crossed filesystems", err)
	}
	if removed, err := removeServerInstaller(t.Context(), dir, id.Device, f.n.Catalog, release, guard, func() bool { return false }); err == nil || removed {
		t.Fatal("cleanup continued after authorization expired", err)
	}
	requireBackupEntry(t, f.oldest, installerZIP, true)
}

func TestServerInstallerCleanup(t *testing.T) {
	for _, stage := range []string{"proactive", "staging", "backup", "sufficient", "opt-out"} {
		t.Run(stage, func(t *testing.T) {
			f := serverInstallers(t, stage == "opt-out")
			if stage == "proactive" || stage == "opt-out" {
				if err := f.n.pruneServerInstallers(t.Context(), f.permit, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				dir := filepath.Join(f.n.Policy.StateDir, f.permit.Proposal.Challenge.ID)
				f.n.freeBytes = func(string) (int64, error) {
					_, err := os.Stat(filepath.Join(f.oldest, "release.zip"))
					if stage == "sufficient" || errors.Is(err, os.ErrNotExist) {
						return 5200 * spaceMiB, nil
					}
					return 4400 * spaceMiB, nil
				}
				check := func() error { return f.n.requireSpace(dir, stage, 4714*spaceMiB) }
				if err := f.n.ensureUpgradeSpace(t.Context(), f.permit, check); err != nil {
					t.Fatal(err)
				}
			}
			for _, dir := range []string{f.current, f.previous, f.older, f.oldest} {
				requireBackupEntry(t, dir, "release.zip", dir != f.oldest || stage == "sufficient" || stage == "opt-out")
				for _, file := range []string{"job.json", "challenge.json", "backup-result.json", "bundle/release.json"} {
					requireBackupEntry(t, dir, file, true)
				}
				if data, err := os.ReadFile(filepath.Join(dir, coldBackupArchive)); err != nil || string(data) != "rollback" {
					t.Fatal("rollback changed", err)
				}
			}
		})
	}
}

func TestServerInstallerCleanupInsufficientSpace(t *testing.T) {
	f := serverInstallers(t, false)
	f.n.freeBytes = func(string) (int64, error) { return 4400 * spaceMiB, nil }
	check := func() error { return f.n.requireSpace(f.n.Policy.StateDir, "backup", 4714*spaceMiB) }
	err := f.n.ensureUpgradeSpace(t.Context(), f.permit, check)
	var short *spaceShortfall
	if !errors.As(err, &short) || short.available != 4400*spaceMiB || short.needed != 4714*spaceMiB {
		t.Fatal("unlink credited as free space", err)
	}
	requireBackupEntry(t, f.oldest, "release.zip", false)
	requireBackupEntry(t, f.older, "release.zip", false)
	requireBackupEntry(t, f.previous, "release.zip", true)
	requireBackupEntry(t, f.current, "release.zip", true)
}

func TestServerInstallerPreservesUncertainFiles(t *testing.T) {
	for _, reason := range []string{
		"cancelled", "expired", "wrong-role", "invalid-permit", "missing-current",
		"unverified", "bad-signature", "wrong-published-digest", "offline",
		"hardlink", "symlink", "corrupt-zip", "corrupt-payload", "changed-during-lookup", "changed-history",
	} {
		t.Run(reason, func(t *testing.T) {
			f := serverInstallers(t, false)
			ctx := t.Context()
			zip := filepath.Join(f.oldest, "release.zip")
			lookup := "/repos/" + Repository + "/releases/tags/v0.2.98"
			fail := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			switch reason {
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "expired":
				f.n.Now = func() time.Time { return time.Unix(f.permit.ExpiresAt+1, 0) }
			case "wrong-role":
				f.n.Policy.Role = "agent"
			case "invalid-permit":
				f.permit.Signature = "invalid"
			case "missing-current":
				fail(os.Remove(filepath.Join(f.current, "job.json")))
			case "unverified", "bad-signature":
				path := filepath.Join(f.oldest, "job.json")
				var job nativeJob
				fail(config.Read(path, &job))
				if reason == "unverified" {
					job.State = "installing"
				} else {
					job.Permit.Signature = "changed"
				}
				fail(config.Write(path, job))
			case "wrong-published-digest":
				rel := f.catalog[lookup]
				rel.BundleSHA256 = domain.Hash("replacement")
				f.catalog[lookup] = rel
			case "offline":
				f.n.Catalog.HTTP.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, errors.New("offline")
				})
			case "hardlink":
				fail(os.Link(zip, zip+".copy"))
			case "symlink":
				fail(os.Rename(zip, zip+".saved"))
				fail(os.Symlink("release.zip.saved", zip))
			case "corrupt-zip":
				data, err := os.ReadFile(zip)
				fail(err)
				data[0] ^= 1
				fail(os.WriteFile(zip, data, 0600))
			case "corrupt-payload":
				fail(os.WriteFile(filepath.Join(f.oldest, "bundle", "release.json"), []byte("{}"), 0600))
			case "changed-during-lookup", "changed-history":
				transport := f.n.Catalog.HTTP.Transport
				f.n.Catalog.HTTP.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.URL.Path == lookup {
						if reason == "changed-history" {
							fail(os.Remove(filepath.Join(f.current, "job.json")))
						} else {
							// The opened file and its digest remain valid, but the name
							// now refers to a different file that must not be removed.
							fail(os.Rename(zip, zip+".saved"))
							fail(os.WriteFile(zip, []byte("replacement"), 0600))
						}
					}
					return transport.RoundTrip(req)
				})
			}
			// A rejected candidate can be skipped or end the sweep. Neither case
			// permits deleting this file, even under continued disk pressure.
			_ = f.n.pruneServerInstallers(ctx, f.permit, func() bool { return false })
			requireBackupEntry(t, f.oldest, "release.zip", true)
			requireBackupEntry(t, f.oldest, coldBackupArchive, true)
			if reason == "changed-during-lookup" {
				b, err := os.ReadFile(zip)
				if err != nil || string(b) != "replacement" {
					t.Fatal("missing replacement after lookup", err)
				}
			}
		})
	}
}

func TestServerInstallerRetentionPolicy(t *testing.T) {
	n, _, _, _ := nativeFixture(t)
	path := filepath.Join(filepath.Dir(n.Policy.StateDir), "policy.json")
	for _, v := range []string{"null", `"true"`} {
		if err := os.WriteFile(path, []byte(`{"keep_server_installer_zips":`+v+`}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadPolicy(path); err == nil || !strings.Contains(err.Error(), "must be true or false") {
			t.Fatal("invalid retention flag treated as absent", err)
		}
	}
	n.Policy.KeepServerInstallerZIPs = true
	if err := config.Write(path, n.Policy); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPolicy(path); err == nil {
		t.Fatal("agent accepted a server-only retention policy")
	}
}
