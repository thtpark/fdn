package upgrade

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

func reclaimPredecessor(t *testing.T, next domain.UpgradePermit, signer []byte, name, version string) domain.UpgradePermit {
	t.Helper()
	permit := previousOfficialPermit(t, next, signer, name)
	permit.Proposal.Challenge.CurrentVersion = version
	permit.Proposal.Challenge.CurrentCommit = strings.Repeat("d", 40)
	var err error
	permit.Signature, err = SignPermit(permit, signer)
	if err != nil {
		t.Fatal(err)
	}
	return permit
}

func TestRollbackReclaimStopsAfterRecoveringSpace(t *testing.T) {
	n, rec, signer, key := nativeFixture(t)
	permit := preparePermit(t, n, rec, signer, key)
	keeper, current := verifiedOfficialBackup(t, n, previousOfficialPermit(t, permit, signer, "keeper"))
	newer, prior := verifiedOfficialBackup(t, n, reclaimPredecessor(t, current.Permit, signer, "a-newer", "0.3.0"))
	oldest, old := verifiedOfficialBackup(t, n, reclaimPredecessor(t, prior.Permit, signer, "z-oldest", "0.2.99"))
	guards := 0
	guard := func() error {
		guards++
		requireBackupEntry(t, oldest, backupRetirementFile, guards == 2)
		return nil
	}
	recovered := false
	enough := func() bool {
		_, err := os.Lstat(filepath.Join(oldest, coldBackupArchive))
		recovered = os.IsNotExist(err)
		return recovered
	}
	if err := n.reclaimOldRollbacks(context.Background(), permit, guard, enough); err != nil {
		t.Fatal(err)
	}
	if !recovered || guards != 2 {
		t.Fatal("did not check authority around retirement or remeasure afterwards", recovered, guards)
	}
	requireBackupEntry(t, oldest, coldBackupArchive, false)
	requireBackupEntry(t, newer, coldBackupArchive, true)
	requireBackupEntry(t, keeper, coldBackupArchive, true)
	if err := n.verifyColdBackup(keeper, current.Backup); err != nil {
		t.Fatal(err)
	}
	var receipt backupRetirementReceipt
	if err := config.Read(filepath.Join(oldest, backupRetirementFile), &receipt); err != nil ||
		receipt.Backup.ArchiveSHA256 != old.Backup || receipt.TriggerPermitID != permit.Proposal.Challenge.ID ||
		receipt.TriggerPermitSHA != domain.Hash(permit.Signature) {
		t.Fatal("retirement was not bound to the pending request", err)
	}
	for _, name := range []string{"challenge.json", "backup-result.json", "job.json"} {
		requireBackupEntry(t, oldest, name, true)
	}
}

func TestRollbackReclaimPreservesUncertainOrOnlyRecoveryPoint(t *testing.T) {
	for _, scenario := range []string{
		"already-enough", "opt-out", "server", "missing", "duplicate", "different-issuer", "different-policy",
		"partial", "paired", "bad-keeper", "bad-old", "stale-trigger", "bad-trigger", "different-source",
		"generation", "guard", "late-damage", "late-duplicate", "space-returned", "expired-after-intent",
	} {
		t.Run(scenario, func(t *testing.T) {
			n, rec, signer, key := nativeFixture(t)
			if scenario == "opt-out" {
				n.Policy.PruneOfficialWorkerBackups = new(false)
			}
			permit := preparePermit(t, n, rec, signer, key)
			current := previousOfficialPermit(t, permit, signer, "keeper")
			old := reclaimPredecessor(t, current, signer, "older", "0.3.0")
			if scenario == "paired" {
				old = reclaimPredecessor(t, current, signer, "internal-older", "0.3.0")
			}
			older, job := verifiedOfficialBackup(t, n, old)
			if scenario == "different-issuer" || scenario == "different-policy" {
				if scenario == "different-issuer" {
					current.ActorGeneration++
				} else {
					current.Proposal.Challenge.PolicySHA256 = domain.Hash("other policy")
				}
				var err error
				current.Signature, err = SignPermit(current, signer)
				if err != nil {
					t.Fatal(err)
				}
			}
			var keeper string
			if scenario != "missing" {
				keeper, _ = verifiedOfficialBackup(t, n, current)
			}
			damage := func(dir string) {
				t.Helper()
				path := filepath.Join(dir, coldBackupArchive)
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				data[len(data)-1] ^= 1
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			duplicate := func() {
				verifiedOfficialBackup(t, n, previousOfficialPermit(t, permit, signer, "another"))
			}
			now := n.Now()
			expire := func() { n.Now = func() time.Time { return now.Add(time.Hour) } }
			switch scenario {
			case "server":
				n.Policy.Role = "foundation"
			case "duplicate":
				duplicate()
			case "partial":
				job.State = "stopping"
				if err := config.Write(filepath.Join(older, "job.json"), job); err != nil {
					t.Fatal(err)
				}
			case "bad-keeper":
				damage(keeper)
			case "bad-old":
				damage(older)
			case "stale-trigger":
				expire()
			case "bad-trigger":
				permit.Signature = current.Signature
			case "different-source":
				rec.newSource = true
			case "generation":
				rec.generation++
			}
			var afterIntent bool
			guard := func() error {
				if _, err := os.Stat(filepath.Join(older, backupRetirementFile)); err == nil {
					afterIntent = true
					switch scenario {
					case "guard":
						return errors.New("worker became busy")
					case "late-damage":
						damage(keeper)
					case "late-duplicate":
						duplicate()
					case "expired-after-intent":
						expire()
					}
				}
				return nil
			}
			enough := func() bool { return scenario == "already-enough" || scenario == "space-returned" && afterIntent }
			err := n.reclaimOldRollbacks(context.Background(), permit, guard, enough)
			switch scenario {
			case "guard", "late-damage", "late-duplicate", "expired-after-intent":
				if !afterIntent || err == nil {
					t.Fatal("did not stop on lost authority or changed evidence", afterIntent, err)
				}
			case "bad-keeper", "bad-trigger", "stale-trigger", "different-source", "generation":
				if err == nil {
					t.Fatal("unsafe cleanup accepted")
				}
			default:
				if err != nil || afterIntent != (scenario == "space-returned") {
					t.Fatal("expected non-destructive skip", err, afterIntent)
				}
			}
			requireBackupEntry(t, older, coldBackupArchive, true)
			requireBackupEntry(t, older, backupRetirementFile, afterIntent)
			if keeper != "" {
				requireBackupEntry(t, keeper, coldBackupArchive, true)
				requireBackupEntry(t, keeper, backupRetirementFile, false)
			}
		})
	}
}
